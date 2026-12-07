package app

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/medcelerate/bioaudit/internal/checks"
	"github.com/medcelerate/bioaudit/internal/lineage"
	_ "github.com/medcelerate/bioaudit/internal/mockdata"
	"github.com/medcelerate/bioaudit/internal/runner"
	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// TestEndToEnd runs the whole pipeline on a tiny awk "tool" whose version
// 2.0 introduces a sign-flip regression, and checks that bioaudit detects
// it, attributes it to 2.0 in lineage, and writes the reports.
func TestEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("awk not available")
	}
	work := t.TempDir()
	// copy the fixture so lineage is written to a temp folder
	tools := filepath.Join(work, "tools")
	if err := exec.Command("cp", "-r", "testdata/tools", tools).Run(); err != nil {
		t.Fatal(err)
	}
	tool, err := spec.Find(tools, "naive-lfc")
	if err != nil {
		t.Fatal(err)
	}
	if errs := tool.Validate(); len(errs) > 0 {
		t.Fatalf("fixture invalid: %v", errs)
	}
	runs, err := RunTool(tool, Options{ToolsDir: tools, WorkDir: filepath.Join(work, "w"), ReportsDir: filepath.Join(work, "r"),
		AllVersions: true, NoPDF: true, Log: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].Version != "1.0" || runs[1].Version != "2.0" {
		t.Fatalf("expected runs for 1.0 and 2.0, got %d", len(runs))
	}
	status := func(r int, test, check string) sdk.Status {
		for _, tr := range runs[r].Tests {
			if tr.Name == test {
				for _, c := range tr.Checks {
					if c.ID == check {
						return c.Status
					}
				}
			}
		}
		return ""
	}
	// v1.0 is correct
	for _, c := range []string{"sign-vs-truth", "ids_preserved", "metamorphic:log2fc", "deterministic"} {
		if s := status(0, "effects", c); s != sdk.Pass {
			t.Errorf("1.0 %s = %s, want PASS", c, s)
		}
	}
	// awk silently turns "abc" into 0: the tool accepts bad input (WARN)
	if s := status(0, "bad-input", "exit_status"); s != sdk.Warn {
		t.Errorf("bad-input exit_status = %s, want WARN", s)
	}
	// user dataset ran with its oracle-free check
	if s := status(0, "userdata:demo", "no_missing"); s != sdk.Pass {
		t.Errorf("userdata check = %s, want PASS", s)
	}
	// v2.0 regression is caught by truth, and by the cross-version swing
	if s := status(1, "effects", "sign-vs-truth"); s != sdk.Fail {
		t.Errorf("2.0 sign-vs-truth = %s, want FAIL", s)
	}
	if s := status(1, "effects", "version_swing:results.log2fc"); s != sdk.Fail {
		t.Errorf("2.0 version_swing = %s, want FAIL (sign flips vs 1.0)", s)
	}
	if runs[1].Verdict != sdk.Fail {
		t.Errorf("2.0 verdict = %s", runs[1].Verdict)
	}
	// lineage pins the regression to 2.0
	recs, err := lineage.Open(filepath.Join(tool.Dir, "lineage")).Records()
	if err != nil || len(recs) != 2 {
		t.Fatalf("lineage records: %v %d", err, len(recs))
	}
	a := lineage.Analyze(tool.Name, recs)
	found := false
	for _, h := range a.Checks {
		if h.Key == "effects/sign-vs-truth" {
			found = true
			if h.Introduced != "2.0" || h.LastGood != "1.0" {
				t.Errorf("lineage: introduced=%q last_good=%q", h.Introduced, h.LastGood)
			}
		}
	}
	if !found {
		t.Error("lineage has no history for effects/sign-vs-truth")
	}
	// reports
	for _, f := range []string{"report.html", "result.json"} {
		p := filepath.Join(runs[1].Dir, f)
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			t.Errorf("missing %s", p)
		}
	}
	html, _ := os.ReadFile(filepath.Join(runs[1].Dir, "report.html"))
	for _, want := range []string{"introduced in 2.0", "sign-vs-truth", "<svg"} {
		if !strings.Contains(string(html), want) {
			t.Errorf("report.html lacks %q", want)
		}
	}
	// static analysis ran on the fixture folder
	if runs[0].Static == nil || !runs[0].Static.Ran {
		t.Errorf("static analysis did not run: %+v", runs[0].Static)
	}
}

func TestKnownIssues(t *testing.T) {
	tool := &spec.Tool{KnownIssues: []spec.KnownIssue{{ID: "BUG-1", Title: "x", Checks: []string{"t/sign-*"}, Versions: []string{"2.0"}}}}
	mk := func() []sdk.CheckResult {
		return []sdk.CheckResult{{ID: "sign-vs-truth", Status: sdk.Fail}, {ID: "other", Status: sdk.Pass}}
	}
	tr := &runner.TestResult{Name: "t", Base: "t", Checks: mk()}
	applyKnownIssues(tool, "2.0", tr)
	if tr.Checks[0].Status != sdk.XFail || tr.Checks[1].Status != sdk.Pass {
		t.Fatalf("2.0: %+v", tr.Checks)
	}
	tr = &runner.TestResult{Name: "t", Base: "t", Checks: mk()}
	applyKnownIssues(tool, "1.0", tr)
	if tr.Checks[0].Status != sdk.Fail {
		t.Fatalf("unaffected version changed: %+v", tr.Checks)
	}
	tr = &runner.TestResult{Name: "t", Base: "t", Checks: []sdk.CheckResult{{ID: "sign-vs-truth", Status: sdk.Pass}}}
	applyKnownIssues(tool, "2.0", tr)
	if tr.Checks[0].Status != sdk.XPass {
		t.Fatalf("fixed issue not XPASS: %+v", tr.Checks)
	}
}

// TestPrepareSteps exercises the three ways to prepare inputs: a native
// adapter (FASTA index + dict), a shell command and a CWL document.
func TestPrepareSteps(t *testing.T) {
	if _, err := exec.LookPath("cwltool"); err != nil {
		t.Skip("cwltool not installed")
	}
	work := t.TempDir()
	tools := filepath.Join(work, "tools")
	if err := exec.Command("cp", "-r", "testdata/tools", tools).Run(); err != nil {
		t.Fatal(err)
	}
	tool, err := spec.Find(tools, "prep-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if errs := tool.Validate(); len(errs) > 0 {
		t.Fatalf("fixture invalid: %v", errs)
	}
	runs, err := RunTool(tool, Options{WorkDir: filepath.Join(work, "w"), ReportsDir: filepath.Join(work, "r"), NoPDF: true, NoLineage: true, Log: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range runs[0].Tests {
		for _, c := range tr.Checks {
			if c.Status != sdk.Pass {
				t.Errorf("%s/%s = %s: %s %s (%s)", tr.Name, c.ID, c.Status, c.Observed, c.Message, tr.Error)
			}
		}
	}
}
