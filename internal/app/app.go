// Package app orchestrates a bioaudit run: provision each version, run
// static analysis, run dynamic tests (mock data and user data), apply known
// issues, record lineage and write reports.
package app

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/internal/lineage"
	"github.com/medcelerate/bioaudit/internal/report"
	"github.com/medcelerate/bioaudit/internal/runner"
	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/internal/static"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// Version of bioaudit (overridden at build time with -ldflags).
var Version = "0.1.0"

// Options controls a run.
type Options struct {
	ToolsDir    string
	WorkDir     string // scratch: envs, caches, test folders
	ReportsDir  string
	Versions    []string
	AllVersions bool
	Only        string          // "", "static" or "dynamic"
	Tests       []string        // test name filters
	UserData    []string        // extra dataset folders
	Datasets    []*spec.Dataset // datasets given on the command line
	OnlyData    bool            // run only user datasets (bioaudit verify)
	NoUserData  bool
	NoPDF       bool
	NoLineage   bool
	LineageDir  string // override (default tools/<tool>/lineage)
	CommandLine string
	Verbose     bool // print every tool command
	Log         io.Writer
}

// Lineage returns the lineage store for a tool.
func (o *Options) Lineage(t *spec.Tool) *lineage.Store {
	if o.LineageDir != "" {
		return lineage.Open(filepath.Join(o.LineageDir, t.Name))
	}
	return lineage.Open(filepath.Join(t.Dir, "lineage"))
}

// RunTool audits every selected version of a tool, returning one result per
// version (oldest first).
func RunTool(t *spec.Tool, opt Options) ([]*report.Run, error) {
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	versions := t.SelectVersions(opt.Versions, opt.AllVersions)
	sorted := append([]string(nil), versions...)
	lineage.SortVersions(sorted)
	var runs []*report.Run
	for _, v := range sorted {
		r := runVersion(t, v, opt)
		runs = append(runs, r)
	}
	return runs, nil
}

func newRunID(tool, version string) string {
	return fmt.Sprintf("%s-%s-%s", time.Now().UTC().Format("20060102T150405Z"), tool, strings.ReplaceAll(version, "/", "_"))
}

func runVersion(t *spec.Tool, version string, opt Options) *report.Run {
	log := opt.Log
	host, _ := os.Hostname()
	r := &report.Run{
		Tool:        report.ToolInfo{Name: t.Name, Title: t.Title, Description: t.Description, Homepage: t.Homepage, Language: t.Language, Tags: t.Tags, Command: t.Command},
		Version:     version,
		Started:     time.Now(),
		Host:        host,
		Framework:   Version,
		Commit:      gitCommit(t.Dir),
		Platform:    runtime.GOOS + "/" + runtime.GOARCH,
		KnownIssues: t.KnownIssues,
		CommandLine: opt.CommandLine,
	}
	label := version
	if label == "" {
		label = "(host)"
	}
	fmt.Fprintf(log, "▶ %s %s\n", t.Name, label)

	// 1. environment
	fmt.Fprintf(log, "  • environment (%s)\n", t.Environment.Kind)
	env, err := runner.Prepare(t, version, opt.WorkDir, log)
	if env != nil {
		r.Env = env
		r.Version = env.Version
	}
	if r.Version == "" {
		r.Version = "unversioned"
	}
	r.RunID = newRunID(t.Name, r.Version)
	runDir, _ := filepath.Abs(filepath.Join(opt.WorkDir, "runs", r.RunID))
	os.MkdirAll(runDir, 0o755)
	reportDir, _ := filepath.Abs(filepath.Join(opt.ReportsDir, t.Name, r.RunID))
	os.MkdirAll(reportDir, 0o755)
	r.Dir = reportDir
	if err != nil {
		r.EnvError = err.Error()
		fmt.Fprintf(log, "    ✗ %v\n", err)
	}

	// 2. static analysis
	if opt.Only != "dynamic" {
		r.Static = runStatic(t, r, env, runDir, reportDir, opt)
	}

	// 3. dynamic tests
	if opt.Only != "static" && env != nil && err == nil {
		store := opt.Lineage(t)
		baselineFor := func(test string) (map[string]*sdk.Table, string) {
			if opt.NoLineage {
				return nil, ""
			}
			prev := lineage.PreviousVersion(r.Version, store.SnapshotVersions(test))
			if prev == "" {
				return nil, ""
			}
			return store.LoadSnapshot(prev, test), prev
		}
		rn := &runner.Runner{Tool: t, Env: env, RunDir: runDir, Log: log, Verbose: opt.Verbose, Baseline: baselineFor}
		var jobs []runner.Job
		if !opt.OnlyData {
			jobs = runner.Expand(t, opt.Tests)
		}
		if !opt.NoUserData {
			jobs = append(jobs, userDataJobs(t, opt)...)
		}
		for _, j := range jobs {
			name := j.Test.Name
			if j.Kind == "userdata" {
				name = "userdata:" + j.Dataset.Name
			}
			fmt.Fprintf(log, "  • test %s\n", name)
			tr := rn.Run(j)
			applyKnownIssues(t, r.Version, tr)
			fmt.Fprintf(log, "    → %s%s\n", tr.Status, errSuffix(tr.Error))
			for _, c := range tr.Checks {
				if c.Status == sdk.Fail || c.Status == sdk.Error || c.Status == sdk.XPass {
					fmt.Fprintf(log, "      ✗ %s %s: %s — %s\n", c.Status, c.ID, c.Observed, c.Message)
					for i, o := range c.Offenders {
						if i == 3 {
							break
						}
						fmt.Fprintf(log, "          %s %s\n", o.Key, o.Detail)
					}
				}
			}
			r.Tests = append(r.Tests, tr)
		}
	}

	// 4. verdict
	r.Verdict, r.VerdictNote = verdict(r)
	r.Finished = time.Now()

	// 5. lineage
	if !opt.NoLineage && r.EnvError == "" {
		store := opt.Lineage(t)
		rec := toRecord(r, len(opt.Tests) > 0 || opt.Only != "")
		if err := store.Append(rec); err != nil {
			r.Notes = append(r.Notes, "could not write lineage: "+err.Error())
		}
		for _, tr := range r.Tests {
			if len(tr.Outputs) > 0 {
				store.SaveSnapshot(r.Version, tr.Name, tr.Outputs)
			}
		}
		if recs, err := store.Records(); err == nil {
			r.Lineage = lineage.Analyze(t.Name, recs)
		}
	}

	// 6. reports
	writeReports(r, opt, log)
	fmt.Fprintf(log, "  ⇒ %s — %s\n    report: %s\n", r.Verdict, r.VerdictNote, filepath.Join(reportDir, "report.html"))
	return r
}

func errSuffix(e string) string {
	if e == "" {
		return ""
	}
	return ": " + e
}

func writeReports(r *report.Run, opt Options, log io.Writer) {
	html := filepath.Join(r.Dir, "report.html")
	if err := r.WriteHTML(html); err != nil {
		r.Notes = append(r.Notes, "HTML report failed: "+err.Error())
		fmt.Fprintf(log, "    ✗ HTML report: %v\n", err)
	}
	if !opt.NoPDF {
		if via, err := report.WritePDF(html, filepath.Join(r.Dir, "report.pdf")); err != nil {
			r.Notes = append(r.Notes, "PDF not generated: "+err.Error())
			fmt.Fprintf(log, "    ! PDF: %v\n", err)
		} else {
			fmt.Fprintf(log, "    pdf: %s (via %s)\n", filepath.Join(r.Dir, "report.pdf"), via)
		}
	}
	if err := r.Save(filepath.Join(r.Dir, "result.json")); err != nil {
		fmt.Fprintf(log, "    ✗ result.json: %v\n", err)
	}
}

// RenderReport regenerates report.html/pdf from a saved result.json.
func RenderReport(resultPath string, noPDF bool) (string, error) {
	r, err := report.Load(resultPath)
	if err != nil {
		return "", err
	}
	html := filepath.Join(r.Dir, "report.html")
	if err := r.WriteHTML(html); err != nil {
		return "", err
	}
	if noPDF {
		return html, nil
	}
	pdf := filepath.Join(r.Dir, "report.pdf")
	_, err = report.WritePDF(html, pdf)
	return pdf, err
}

func runStatic(t *spec.Tool, r *report.Run, env *runner.Env, runDir, reportDir string, opt Options) *report.StaticSection {
	s := &report.StaticSection{FailOn: t.Static.FailOn, Verdict: sdk.Skip}
	log := opt.Log
	if t.Static.Disabled {
		s.Skipped = "disabled in tool.yaml"
		return s
	}
	if t.Source == nil {
		s.Skipped = "no `source:` declared in tool.yaml"
		return s
	}
	fmt.Fprintf(log, "  • static analysis\n")
	envDir := ""
	if env != nil {
		envDir = env.Dir
	}
	srcDir, desc, err := static.FetchSource(t, r.Version, envDir, filepath.Join(opt.WorkDir, "cache"))
	if err != nil {
		s.Error = err.Error()
		s.Verdict = sdk.Error
		fmt.Fprintf(log, "    ✗ %v\n", err)
		return s
	}
	if cwd, err := os.Getwd(); err == nil {
		desc = strings.ReplaceAll(desc, cwd+string(os.PathSeparator), "")
	}
	s.Source = desc
	var dirs []string
	for _, d := range t.Static.Rules {
		if !filepath.IsAbs(d) {
			d = filepath.Join(t.Dir, d)
		}
		dirs = append(dirs, d)
	}
	if fi, err := os.Stat(filepath.Join(t.Dir, "rules")); err == nil && fi.IsDir() && !contains(dirs, filepath.Join(t.Dir, "rules")) {
		dirs = append(dirs, filepath.Join(t.Dir, "rules"))
	}
	rules, err := static.LoadRules(dirs...)
	if err != nil {
		s.Error = err.Error()
		s.Verdict = sdk.Error
		fmt.Fprintf(log, "    ✗ rules: %v\n", err)
		return s
	}
	res, err := static.Analyze(srcDir, rules, static.Options{Include: t.Source.Include, Exclude: t.Source.Exclude, Languages: t.Static.Languages, Disable: t.Static.Disable})
	if err != nil {
		s.Error = err.Error()
		s.Verdict = sdk.Error
		fmt.Fprintf(log, "    ✗ %v\n", err)
		return s
	}
	for _, ext := range t.Static.External {
		if fs := strings.Fields(ext.Command); len(fs) > 0 {
			if _, err := exec.LookPath(fs[0]); err != nil && ext.Optional {
				s.External = append(s.External, ext.Name+": skipped (not installed)")
				continue
			}
		}
		fs, _, err := static.RunExternal(ext, t, srcDir, runDir)
		if err != nil {
			s.External = append(s.External, fmt.Sprintf("%s: %v", ext.Name, err))
			continue
		}
		s.External = append(s.External, fmt.Sprintf("%s: %d findings", ext.Name, len(fs)))
		res.Findings = append(res.Findings, fs...)
		for _, f := range fs {
			res.BySeverity[f.Severity]++
		}
	}
	sort.SliceStable(res.Findings, func(i, j int) bool {
		return static.SeverityRank(res.Findings[i].Severity) > static.SeverityRank(res.Findings[j].Severity)
	})
	s.Result = res
	s.Ran = true
	sarif := filepath.Join(reportDir, "static.sarif")
	if err := static.WriteSARIF(sarif, res.Findings, rules); err == nil {
		s.SARIF = sarif
	}
	s.Verdict = sdk.Pass
	failOn := static.SeverityRank(t.Static.FailOn)
	for _, f := range res.Findings {
		rank := static.SeverityRank(f.Severity)
		switch {
		case failOn > 0 && rank >= failOn:
			s.Verdict = sdk.Fail
		case rank >= static.SeverityRank("medium"):
			s.Verdict = sdk.Worst(s.Verdict, sdk.Warn)
		}
	}
	fmt.Fprintf(log, "    %d files, %d findings (%v) → %s\n", res.FilesScanned, len(res.Findings), res.BySeverity, s.Verdict)
	return s
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// userDataJobs finds dataset folders in tools/<tool>/userdata/* and --data.
func userDataJobs(t *spec.Tool, opt Options) []runner.Job {
	var dirs []string
	ud := t.UserData.Dir
	if !filepath.IsAbs(ud) {
		ud = filepath.Join(t.Dir, ud)
	}
	entries, _ := os.ReadDir(ud)
	if opt.OnlyData && (len(opt.UserData) > 0 || len(opt.Datasets) > 0) {
		entries = nil // verify: only the datasets that were asked for
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !strings.HasPrefix(e.Name(), "_") {
			dirs = append(dirs, filepath.Join(ud, e.Name()))
		}
	}
	dirs = append(dirs, opt.UserData...)
	var dss []*spec.Dataset
	for _, d := range dirs {
		ds, err := spec.LoadDataset(d)
		if err != nil {
			ds = &spec.Dataset{Name: filepath.Base(d), Dir: d}
		}
		dss = append(dss, ds)
	}
	dss = append(dss, opt.Datasets...)
	var jobs []runner.Job
	for _, ds := range dss {
		ts := spec.Test{Name: "userdata:" + ds.Name, Description: ds.Description, Checks: t.UserData.Checks,
			Variants: t.UserData.Variants, Expect: spec.Expect{Exit: "zero"}}
		jobs = append(jobs, runner.Job{Test: ts, Dataset: ds, Kind: "userdata"})
	}
	return jobs
}

// applyKnownIssues turns failures that match a documented known issue into
// XFAIL and passing checks that were expected to fail into XPASS.
func applyKnownIssues(t *spec.Tool, version string, tr *runner.TestResult) {
	if len(t.KnownIssues) == 0 {
		return
	}
	for i := range tr.Checks {
		c := &tr.Checks[i]
		for _, ki := range t.KnownIssues {
			if len(ki.Versions) > 0 && !contains(ki.Versions, version) {
				continue
			}
			if !matchesAny(ki.Checks, tr.Base+"/"+c.ID) && !matchesAny(ki.Checks, tr.Name+"/"+c.ID) {
				continue
			}
			switch c.Status {
			case sdk.Fail, sdk.Warn:
				c.Status = sdk.XFail
				c.KnownIssue = ki.ID + ": " + ki.Title
				c.Message = strings.TrimSuffix(c.Message, " (downgraded to WARN by on_fail)")
			case sdk.Pass:
				c.Status = sdk.XPass
				c.KnownIssue = ki.ID + " no longer reproduces — fixed? update known_issues"
			}
			break
		}
	}
	tr.Status = sdk.Pass
	if tr.Error != "" {
		tr.Status = sdk.Error
	}
	for _, c := range tr.Checks {
		tr.Status = sdk.Worst(tr.Status, c.Status)
	}
}

func matchesAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if ok, _ := filepath.Match(p, s); ok || p == s {
			return true
		}
	}
	return false
}

func verdict(r *report.Run) (sdk.Status, string) {
	if r.EnvError != "" {
		return sdk.Error, "the tool environment could not be prepared"
	}
	v := sdk.Pass
	var parts []string
	if r.Static != nil && r.Static.Ran {
		v = sdk.Worst(v, r.Static.Verdict)
		if r.Static.Result != nil {
			parts = append(parts, fmt.Sprintf("%d static finding(s)", len(r.Static.Result.Findings)))
		}
	} else if r.Static != nil && r.Static.Error != "" {
		v = sdk.Worst(v, sdk.Error)
		parts = append(parts, "static analysis error")
	}
	var fail, warn, xfail, xpass, errs int
	for _, t := range r.Tests {
		v = sdk.Worst(v, t.Status)
		for _, c := range t.Checks {
			switch c.Status {
			case sdk.Fail:
				fail++
			case sdk.Warn:
				warn++
			case sdk.XFail:
				xfail++
			case sdk.XPass:
				xpass++
			case sdk.Error:
				errs++
			}
		}
	}
	if len(r.Tests) > 0 {
		parts = append(parts, fmt.Sprintf("%d test(s): %d failing, %d warning, %d error check(s)", len(r.Tests), fail, warn, errs))
	}
	if xfail > 0 {
		parts = append(parts, fmt.Sprintf("%d known-issue failure(s) reproduced", xfail))
	}
	if xpass > 0 {
		parts = append(parts, fmt.Sprintf("%d known issue(s) no longer reproduce", xpass))
	}
	return v, strings.Join(parts, "; ")
}

func toRecord(r *report.Run, partial bool) lineage.Record {
	rec := lineage.Record{RunID: r.RunID, Time: r.Started.UTC(), Tool: r.Tool.Name, Version: r.Version, Framework: r.Framework,
		Commit: r.Commit, Host: r.Host, Verdict: r.Verdict, Partial: partial}
	if r.Env != nil {
		rec.Detected = r.Env.Detected
	}
	if r.Static != nil && r.Static.Result != nil {
		sr := &lineage.StaticRec{Source: r.Static.Source, BySeverity: r.Static.Result.BySeverity}
		for _, f := range r.Static.Result.Findings {
			sr.Findings = append(sr.Findings, lineage.FindingRec{Fingerprint: f.Fingerprint, RuleID: f.RuleID, Severity: f.Severity,
				Title: f.Title, File: f.File, Line: f.Line, Function: f.Function})
		}
		rec.Static = sr
	}
	for _, t := range r.Tests {
		tr := lineage.TestRec{Name: t.Name, Status: t.Status, Digests: t.Digests, Metrics: map[string]float64{}}
		for _, m := range t.Metrics {
			tr.Metrics[m.Name] = m.Value
		}
		for _, c := range t.Checks {
			tr.Checks = append(tr.Checks, lineage.CheckRec{ID: c.ID, Status: c.Status, Observed: c.Observed})
		}
		rec.Tests = append(rec.Tests, tr)
	}
	return rec
}

func gitCommit(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
