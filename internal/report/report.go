// Package report renders a per-tool run as a self-contained HTML page (inline
// CSS and SVG charts, no external assets) and prints it to PDF with headless
// Chrome/Chromium (or wkhtmltopdf as a fallback).
package report

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/internal/lineage"
	"github.com/medcelerate/bioaudit/internal/runner"
	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/internal/static"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

//go:embed template.html
var pageTemplate string

// ToolInfo is the spec summary shown in a report.
type ToolInfo struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Homepage    string   `json:"homepage"`
	Language    string   `json:"language"`
	Tags        []string `json:"tags"`
	Command     string   `json:"command"`
}

// StaticSection is the static-analysis part of a run.
type StaticSection struct {
	Ran      bool           `json:"ran"`
	Skipped  string         `json:"skipped,omitempty"`
	Source   string         `json:"source,omitempty"`
	Result   *static.Result `json:"result,omitempty"`
	External []string       `json:"external,omitempty"`
	Verdict  sdk.Status     `json:"verdict"`
	FailOn   string         `json:"fail_on,omitempty"`
	SARIF    string         `json:"sarif,omitempty"`
	Error    string         `json:"error,omitempty"`
}

// Run is everything known about one tool version run.
type Run struct {
	RunID       string               `json:"run_id"`
	Tool        ToolInfo             `json:"tool"`
	Version     string               `json:"version"`
	Env         *runner.Env          `json:"environment,omitempty"`
	EnvError    string               `json:"environment_error,omitempty"`
	Started     time.Time            `json:"started"`
	Finished    time.Time            `json:"finished"`
	Host        string               `json:"host"`
	Framework   string               `json:"bioaudit_version"`
	Commit      string               `json:"repo_commit,omitempty"`
	Platform    string               `json:"platform"`
	Verdict     sdk.Status           `json:"verdict"`
	VerdictNote string               `json:"verdict_note"`
	Static      *StaticSection       `json:"static,omitempty"`
	Tests       []*runner.TestResult `json:"tests"`
	KnownIssues []spec.KnownIssue    `json:"known_issues,omitempty"`
	Lineage     *lineage.Analysis    `json:"lineage,omitempty"`
	Notes       []string             `json:"notes,omitempty"`
	CommandLine string               `json:"command_line"`
	Dir         string               `json:"-"`
}

// Save writes result.json. JSON has no NaN or Inf, so non-finite numbers
// (e.g. a correlation over fewer than two rows) are stored as null.
func (r *Run) Save(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		var any interface{}
		raw, merr := marshalLenient(r)
		if merr != nil {
			return fmt.Errorf("saving %s: %v", path, err)
		}
		if err := json.Unmarshal(raw, &any); err != nil {
			return fmt.Errorf("saving %s: %v", path, err)
		}
		if b, err = json.MarshalIndent(any, "", "  "); err != nil {
			return fmt.Errorf("saving %s: %v", path, err)
		}
	}
	return os.WriteFile(path, b, 0o644)
}

// marshalLenient encodes v like encoding/json but writes non-finite floats
// as null: it copies v into generic values first.
func marshalLenient(v any) ([]byte, error) {
	return json.Marshal(finite(reflect.ValueOf(v)))
}

func finite(v reflect.Value) any {
	switch v.Kind() {
	case reflect.Invalid:
		return nil
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		if m, ok := v.Interface().(json.Marshaler); ok && v.Kind() == reflect.Pointer {
			if b, err := m.MarshalJSON(); err == nil {
				return json.RawMessage(b)
			}
		}
		return finite(v.Elem())
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return f
	case reflect.Struct:
		if m, ok := v.Interface().(json.Marshaler); ok {
			if b, err := m.MarshalJSON(); err == nil {
				return json.RawMessage(b)
			}
		}
		out := map[string]any{}
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			fv := v.Field(i)
			if strings.Contains(opts, "omitempty") && fv.IsZero() {
				continue
			}
			if f.Anonymous && name == f.Name && fv.Kind() == reflect.Struct {
				if inner, ok := finite(fv).(map[string]any); ok {
					for k, x := range inner {
						out[k] = x
					}
					continue
				}
			}
			out[name] = finite(fv)
		}
		return out
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return nil
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return v.Interface()
		}
		out := make([]any, v.Len())
		for i := range out {
			out[i] = finite(v.Index(i))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		out := map[string]any{}
		for _, k := range v.MapKeys() {
			out[fmt.Sprint(k.Interface())] = finite(v.MapIndex(k))
		}
		return out
	default:
		if m, ok := v.Interface().(json.Marshaler); ok {
			if b, err := m.MarshalJSON(); err == nil {
				return json.RawMessage(b)
			}
		}
		return v.Interface()
	}
}

// Load reads result.json.
func Load(path string) (*Run, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	r.Dir = filepath.Dir(path)
	return &r, nil
}

// counts summarize statuses.
type counts struct{ Pass, Warn, Fail, Error, Skip, XFail, XPass, Total int }

func (c *counts) add(s sdk.Status) {
	c.Total++
	switch s {
	case sdk.Pass:
		c.Pass++
	case sdk.Warn:
		c.Warn++
	case sdk.Fail:
		c.Fail++
	case sdk.Error:
		c.Error++
	case sdk.Skip:
		c.Skip++
	case sdk.XFail:
		c.XFail++
	case sdk.XPass:
		c.XPass++
	}
}

type keyFinding struct {
	Status sdk.Status
	Where  string
	Text   string
}

type view struct {
	*Run
	TestCounts   counts
	CheckCounts  counts
	KeyFindings  []keyFinding
	Generated    string
	Duration     string
	LineageRows  []lineageRow
	LineageVers  []string
	MetricTrends []template.HTML
	MaxFindings  int
}

type lineageRow struct {
	Key   string
	Cells []sdk.Status
	Note  string
}

// HTML renders the report page.
func (r *Run) HTML() ([]byte, error) {
	v := &view{Run: r, Generated: time.Now().UTC().Format("2006-01-02 15:04 MST"), MaxFindings: 150}
	v.Duration = r.Finished.Sub(r.Started).Round(time.Second).String()
	for _, t := range r.Tests {
		v.TestCounts.add(t.Status)
		for _, c := range t.Checks {
			v.CheckCounts.add(c.Status)
			if c.Status == sdk.Fail || c.Status == sdk.Error || c.Status == sdk.XFail || c.Status == sdk.XPass || c.Status == sdk.Warn {
				v.KeyFindings = append(v.KeyFindings, keyFinding{c.Status, t.Name + " › " + c.ID, c.Message})
			}
		}
		if t.Error != "" {
			v.KeyFindings = append(v.KeyFindings, keyFinding{sdk.Error, t.Name, t.Error})
		}
	}
	if r.Static != nil && r.Static.Result != nil {
		for _, f := range r.Static.Result.Findings {
			if static.SeverityRank(f.Severity) >= static.SeverityRank("high") {
				st := sdk.Warn
				if r.Static.Verdict == sdk.Fail {
					st = sdk.Fail
				}
				v.KeyFindings = append(v.KeyFindings, keyFinding{st, fmt.Sprintf("static %s %s:%d", f.RuleID, f.File, f.Line), f.Title})
			}
		}
	}
	sort.SliceStable(v.KeyFindings, func(i, j int) bool { return v.KeyFindings[i].Status.Rank() > v.KeyFindings[j].Status.Rank() })
	if len(v.KeyFindings) > 25 {
		v.KeyFindings = v.KeyFindings[:25]
	}
	if l := r.Lineage; l != nil && len(l.Versions) > 0 {
		for _, vr := range l.Versions {
			v.LineageVers = append(v.LineageVers, vr.Version)
		}
		for _, h := range l.Checks {
			interesting := h.Introduced != "" || h.Fixed != "" || h.Since != ""
			changed := false
			var first sdk.Status
			cells := make([]sdk.Status, len(v.LineageVers))
			for i, ver := range v.LineageVers {
				cells[i] = h.Statuses[ver]
				if cells[i] != "" {
					if first == "" {
						first = cells[i]
					} else if cells[i] != first {
						changed = true
					}
				}
			}
			if !interesting && !changed {
				continue
			}
			note := ""
			switch {
			case h.Introduced != "":
				note = fmt.Sprintf("introduced in %s (last good %s)", h.Introduced, h.LastGood)
			case h.Since != "":
				note = "present since " + h.Since + " (oldest tested)"
			}
			if h.Fixed != "" {
				note = strings.TrimPrefix(note+"; fixed in "+h.Fixed, "; ")
			}
			v.LineageRows = append(v.LineageRows, lineageRow{h.Key, cells, note})
		}
		if len(v.LineageRows) > 60 {
			v.LineageRows = v.LineageRows[:60]
		}
		for _, m := range l.Metrics {
			if len(m.Values) > 1 && len(v.MetricTrends) < 12 {
				v.MetricTrends = append(v.MetricTrends, Trend(m.Key, v.LineageVers, m.Values, m.Swings))
			}
		}
	}
	tpl, err := template.New("report").Funcs(template.FuncMap{
		"lower": func(s sdk.Status) string { return strings.ToLower(string(s)) },
		"num": func(f float64) string {
			if math.Abs(f) >= 1e-3 || f == 0 || math.IsNaN(f) || math.IsInf(f, 0) {
				return sdk.FormatFloat(f)
			}
			return fmt.Sprintf("%.2e", f)
		},
		"plot":   RenderPlot,
		"dur":    func(d time.Duration) string { return d.Round(10 * time.Millisecond).String() },
		"mb":     func(kb int64) string { return fmt.Sprintf("%.0f MB", float64(kb)/1024) },
		"join":   strings.Join,
		"plots":  selectPlots,
		"top":    func(o []sdk.Offender, n int) []sdk.Offender { return o[:min(n, len(o))] },
		"sevcls": func(s string) string { return "sev-" + s },
		"limitF": func(f []static.Finding, n int) []static.Finding { return f[:min(n, len(f))] },
		"params": formatParams,
		"short":  func(s string, n int) string { return shorten(s, n) },
		"inc":    func(i int) int { return i + 1 },
		"isbad":  func(s sdk.Status) bool { return s.Rank() >= sdk.Warn.Rank() || s == sdk.XFail },
		"sortedSev": func(m map[string]int) []string {
			var out []string
			for _, s := range []string{"critical", "high", "medium", "low", "info"} {
				if m[s] > 0 {
					out = append(out, fmt.Sprintf("%d %s", m[s], s))
				}
			}
			return out
		},
	}).Parse(pageTemplate)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// selectPlots keeps the most informative plots of a test: those attached to
// non-passing checks first, up to n.
func selectPlots(checks []sdk.CheckResult, n int) []namedPlot {
	var bad, good []namedPlot
	for _, c := range checks {
		for _, p := range c.Plots {
			np := namedPlot{Check: c.ID, Status: c.Status, Plot: p}
			if c.Status.Rank() >= sdk.Warn.Rank() || c.Status == sdk.XFail {
				bad = append(bad, np)
			} else {
				good = append(good, np)
			}
		}
	}
	out := append(bad, good...)
	if len(out) > n {
		out = out[:n]
	}
	return out
}

type namedPlot struct {
	Check  string
	Status sdk.Status
	Plot   sdk.Plot
}

func formatParams(p map[string]any) string {
	keys := sortedKeys(p)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, p[k]))
	}
	return strings.Join(parts, ", ")
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// WriteHTML renders and writes report.html.
func (r *Run) WriteHTML(path string) error {
	b, err := r.HTML()
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// FindBrowser locates a Chromium-family browser for PDF printing.
func FindBrowser() string {
	if p := os.Getenv("BIOAUDIT_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "msedge",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Chromium.app/Contents/MacOS/Chromium"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// WritePDF prints an HTML file to PDF.
func WritePDF(htmlPath, pdfPath string) (string, error) {
	abs, err := filepath.Abs(htmlPath)
	if err != nil {
		return "", err
	}
	absPDF, _ := filepath.Abs(pdfPath)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if b := FindBrowser(); b != "" {
		tmp, _ := os.MkdirTemp("", "bioaudit-chrome-")
		defer os.RemoveAll(tmp)
		cmd := exec.CommandContext(ctx, b, "--headless=new", "--disable-gpu", "--no-sandbox", "--disable-dev-shm-usage",
			"--no-pdf-header-footer", "--user-data-dir="+tmp, "--virtual-time-budget=5000",
			"--print-to-pdf="+absPDF, "file://"+abs)
		out, err := cmd.CombinedOutput()
		if st, serr := os.Stat(absPDF); serr == nil && st.Size() > 0 {
			return filepath.Base(b), nil
		}
		if err == nil {
			err = fmt.Errorf("no PDF produced")
		}
		return "", fmt.Errorf("%s: %v: %s", b, err, shorten(strings.TrimSpace(string(out)), 400))
	}
	if w, err := exec.LookPath("wkhtmltopdf"); err == nil {
		cmd := exec.CommandContext(ctx, w, "--quiet", "--enable-local-file-access", "--page-size", "A4", abs, absPDF)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("wkhtmltopdf: %v: %s", err, shorten(string(out), 400))
		}
		return "wkhtmltopdf", nil
	}
	return "", fmt.Errorf("no Chrome/Chromium or wkhtmltopdf found (set BIOAUDIT_CHROME); HTML report is still available")
}
