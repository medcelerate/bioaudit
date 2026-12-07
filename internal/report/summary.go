package report

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/internal/lineage"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

//go:embed summary.html
var summaryTemplate string

// Summary aggregates the latest run of every tool version found under a
// reports folder into one cross-tool impact report.
type Summary struct {
	Generated time.Time
	Commit    string
	Tools     []*ToolSummary
	Findings  []*Finding // failing/warning/known-issue checks, grouped across versions
	Counts    map[sdk.Status]int
	NumRuns   int
	root      string // absolute reports folder
}

// ToolSummary is one tool with its versions, oldest first.
type ToolSummary struct {
	Name, Title, Description, Homepage string
	Tags                               []string
	Versions                           []*VersionCell
	Verdict                            sdk.Status // worst over versions (dynamic tests)
	Static                             int        // static findings in the newest version
	Problems                           int        // distinct non-passing checks
}

// VersionCell is the latest run of one tool version.
type VersionCell struct {
	Version, RunID, Report string
	ReportAbs              string     // absolute path of report.pdf (or .html)
	Verdict                sdk.Status // overall, including static analysis
	Dynamic                sdk.Status // worst test result (what the tool computed)
	Note                   string
	Started                time.Time
	Checks                 map[sdk.Status]int
}

// Finding is one non-passing check of a tool, with the versions it affects.
type Finding struct {
	Tool, Test, Check, TestDescription, CheckDescription string
	Status                                               sdk.Status // worst over versions
	Message, Observed, Expected                          string     // from the newest affected version
	KnownIssue                                           string
	Affected                                             []string // versions where it is not PASS
	Clean                                                []string // versions where the same check passed
	Introduced                                           string   // first affected version after a clean one
	Examples                                             []string
}

var rank = map[sdk.Status]int{sdk.Pass: 0, sdk.Skip: 0, sdk.XFail: 1, sdk.XPass: 2, sdk.Warn: 3, sdk.Fail: 4, sdk.Error: 5}

func worse(a, b sdk.Status) sdk.Status {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// BuildSummary scans root for */*/result.json and keeps the newest run per
// tool and version.
func BuildSummary(root string) (*Summary, error) {
	latest := map[string]*Run{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "result.json" {
			return nil
		}
		r, lerr := Load(p)
		if lerr != nil || r.Tool.Name == "" {
			return nil
		}
		k := r.Tool.Name + "\x00" + r.Version
		if old, ok := latest[k]; !ok || r.Started.After(old.Started) {
			latest[k] = r
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(latest) == 0 {
		return nil, fmt.Errorf("no result.json files under %s (run `bioaudit run` first, or download the CI report artifacts there)", root)
	}
	s := &Summary{Generated: time.Now().UTC(), Counts: map[sdk.Status]int{}}
	s.root, _ = filepath.Abs(root)
	byTool := map[string][]*Run{}
	for _, r := range latest {
		byTool[r.Tool.Name] = append(byTool[r.Tool.Name], r)
		s.NumRuns++
		if s.Commit == "" || r.Commit != "" {
			s.Commit = r.Commit
		}
	}
	names := make([]string, 0, len(byTool))
	for n := range byTool {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		runs := byTool[n]
		sort.Slice(runs, func(i, j int) bool { return lineage.CompareVersions(runs[i].Version, runs[j].Version) < 0 })
		ts := &ToolSummary{Name: n, Title: runs[0].Tool.Title, Description: runs[0].Tool.Description,
			Homepage: runs[0].Tool.Homepage, Tags: runs[0].Tool.Tags, Verdict: sdk.Pass}
		type fkey struct{ test, check string }
		findings := map[fkey]*Finding{}
		passed := map[fkey][]string{}
		var order []fkey
		for _, r := range runs {
			cell := &VersionCell{Version: r.Version, RunID: r.RunID, Verdict: r.Verdict, Note: r.VerdictNote,
				Started: r.Started, Checks: map[sdk.Status]int{}, Dynamic: sdk.Pass}
			if r.EnvError != "" || len(r.Tests) == 0 {
				cell.Dynamic = sdk.Error
			}
			for _, t := range r.Tests {
				cell.Dynamic = worse(cell.Dynamic, t.Status)
			}
			cell.ReportAbs, _ = filepath.Abs(filepath.Join(r.Dir, "report.html"))
			if pdf := filepath.Join(r.Dir, "report.pdf"); fileExists(pdf) {
				cell.ReportAbs, _ = filepath.Abs(pdf)
			}
			cell.Report = cell.ReportAbs
			ts.Versions = append(ts.Versions, cell)
			ts.Verdict = worse(ts.Verdict, cell.Dynamic)
			s.Counts[cell.Dynamic]++
			if r.Static != nil && r.Static.Result != nil {
				ts.Static = len(r.Static.Result.Findings)
			}
			if r.EnvError != "" {
				k := fkey{"environment", "setup"}
				f := findings[k]
				if f == nil {
					f = &Finding{Tool: n, Test: "environment", Check: "setup", Status: sdk.Error, Message: shorten(r.EnvError, 300)}
					findings[k] = f
					order = append(order, k)
				}
				f.Affected = append(f.Affected, r.Version)
			}
			for _, t := range r.Tests {
				for _, c := range t.Checks {
					id := c.ID
					if id == "" {
						id = c.Type
					}
					k := fkey{t.Base, id}
					cell.Checks[c.Status]++
					if c.Status == sdk.Pass || c.Status == sdk.Skip {
						passed[k] = append(passed[k], r.Version)
						continue
					}
					f := findings[k]
					if f == nil {
						f = &Finding{Tool: n, Test: t.Base, Check: id, TestDescription: t.Description, CheckDescription: c.Description, Status: c.Status}
						findings[k] = f
						order = append(order, k)
					}
					f.Status = worse(f.Status, c.Status)
					f.Message, f.Observed, f.Expected = c.Message, c.Observed, c.Expected
					if c.KnownIssue != "" {
						f.KnownIssue = c.KnownIssue
					}
					if !contains(f.Affected, r.Version) {
						f.Affected = append(f.Affected, r.Version)
					}
					f.Examples = f.Examples[:0]
					for i, o := range c.Offenders {
						if i == 3 {
							break
						}
						f.Examples = append(f.Examples, o.Key+": "+o.Detail)
					}
				}
			}
		}
		for _, k := range order {
			f := findings[k]
			f.Clean = passed[k]
			// introduced: the first affected version that follows a clean one
			vs := append(append([]string(nil), f.Affected...), f.Clean...)
			lineage.SortVersions(vs)
			prevClean := false
			for _, v := range vs {
				if contains(f.Clean, v) {
					prevClean = true
					continue
				}
				if prevClean && f.Introduced == "" {
					f.Introduced = v
				}
				prevClean = false
			}
			ts.Problems++
			s.Findings = append(s.Findings, f)
		}
		s.Tools = append(s.Tools, ts)
	}
	sort.SliceStable(s.Findings, func(i, j int) bool {
		a, b := s.Findings[i], s.Findings[j]
		ra, rb := rank[a.Status], rank[b.Status]
		if a.KnownIssue != "" {
			ra = rank[sdk.Fail] // known silent bugs rank with failures
		}
		if b.KnownIssue != "" {
			rb = rank[sdk.Fail]
		}
		if ra != rb {
			return ra > rb
		}
		return a.Tool < b.Tool
	})
	return s, nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// AllVersions returns the union of versions in a tool, for table headers.
func (t *ToolSummary) VersionList() string {
	var vs []string
	for _, v := range t.Versions {
		vs = append(vs, v.Version)
	}
	return strings.Join(vs, ", ")
}

// HTML renders the summary page.
func (s *Summary) HTML() ([]byte, error) {
	tpl, err := template.New("summary").Funcs(template.FuncMap{
		"lower": func(st sdk.Status) string { return strings.ToLower(string(st)) },
		"join":  strings.Join,
		"count": func(m map[sdk.Status]int, st string) int { return m[sdk.Status(st)] },
		"date":  func(t time.Time) string { return t.Format("2006-01-02 15:04 UTC") },
		"short": shorten,
	}).Parse(summaryTemplate)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := tpl.Execute(&b, s); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Markdown renders a compact summary (e.g. for $GITHUB_STEP_SUMMARY).
// Version cells link to their reports: relative to the folder dir when dir
// is set, or under the URL base when base is set; otherwise no links.
func (s *Summary) Markdown(dir, base string) string {
	link := func(v *VersionCell) string {
		label := fmt.Sprintf("%s %s", v.Version, v.Dynamic)
		if v.ReportAbs == "" {
			return label
		}
		target := ""
		switch {
		case dir != "":
			abs, _ := filepath.Abs(dir)
			if rel, err := filepath.Rel(abs, v.ReportAbs); err == nil {
				target = filepath.ToSlash(rel)
			}
		case base != "" && s.root != "":
			if rel, err := filepath.Rel(s.root, v.ReportAbs); err == nil {
				target = strings.TrimSuffix(base, "/") + "/" + filepath.ToSlash(rel)
			}
		}
		if target == "" {
			return label
		}
		return fmt.Sprintf("[%s](%s)", label, target)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## bioaudit cross-tool summary\n\n%d tools, %d tool versions, %d distinct findings. Generated %s",
		len(s.Tools), s.NumRuns, len(s.Findings), s.Generated.Format("2006-01-02 15:04 UTC"))
	if s.Commit != "" {
		fmt.Fprintf(&b, " from commit `%s`", s.Commit)
	}
	b.WriteString(".\n\nEach version cell shows the result of the dynamic tests (mock data with known answers) in its latest run; " +
		"XFAIL = a documented known issue reproduced. Static-analysis leads are in each version's report.\n\n")
	b.WriteString("| Tool | Versions (dynamic-test verdict) | Findings |\n|---|---|---|\n")
	for _, t := range s.Tools {
		var cells []string
		for _, v := range t.Versions {
			cells = append(cells, link(v))
		}
		fmt.Fprintf(&b, "| %s | %s | %d |\n", t.Name, strings.Join(cells, " · "), t.Problems)
	}
	if len(s.Findings) > 0 {
		b.WriteString("\n### Findings\n\n| Tool | Scenario | Status | Versions affected | What happened |\n|---|---|---|---|---|\n")
		esc := func(x string) string { return strings.ReplaceAll(strings.ReplaceAll(x, "|", "/"), "\n", " ") }
		for _, f := range s.Findings {
			st := "**" + string(f.Status) + "**"
			if f.KnownIssue != "" {
				id, _, _ := strings.Cut(f.KnownIssue, ":")
				st += " `" + id + "`"
			}
			sc := "**" + f.Test + "** / `" + f.Check + "`"
			if f.TestDescription != "" {
				sc += "<br>" + esc(shorten(f.TestDescription, 220))
			}
			vs := strings.Join(f.Affected, ", ")
			if f.Introduced != "" {
				vs += "<br>introduced in " + f.Introduced
			}
			if len(f.Clean) > 0 {
				vs += "<br>passes in " + strings.Join(f.Clean, ", ")
			}
			what := f.Message
			if f.Observed != "" {
				what += ": " + f.Observed
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", f.Tool, sc, st, vs, esc(shorten(what, 220)))
		}
	}
	return b.String()
}

// WriteSummary writes summary.html (and summary.pdf unless noPDF) into dir.
func WriteSummary(s *Summary, dir string, noPDF bool) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// link the per-version reports relative to where the summary is written
	abs, _ := filepath.Abs(dir)
	for _, t := range s.Tools {
		for _, v := range t.Versions {
			if v.ReportAbs != "" {
				if rel, err := filepath.Rel(abs, v.ReportAbs); err == nil {
					v.Report = filepath.ToSlash(rel)
				}
			}
		}
	}
	h, err := s.HTML()
	if err != nil {
		return "", err
	}
	hp := filepath.Join(dir, "summary.html")
	if err := os.WriteFile(hp, h, 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(s.Markdown(dir, "")), 0o644); err != nil {
		return "", err
	}
	if noPDF {
		return hp, nil
	}
	pdf := filepath.Join(dir, "summary.pdf")
	if _, err := WritePDF(hp, pdf); err != nil {
		return hp, fmt.Errorf("HTML written to %s; PDF failed: %v", hp, err)
	}
	return pdf, nil
}
