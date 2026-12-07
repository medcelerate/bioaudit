package report

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/medcelerate/bioaudit/internal/runner"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// A NaN statistic (e.g. a correlation over one row) must not stop
// result.json from being written: lineage, assert and summary read it.
func TestSaveNonFinite(t *testing.T) {
	c := sdk.CheckResult{ID: "corr", Status: sdk.Pass}
	c.AddStat("r", math.NaN())
	c.AddStat("z", math.Inf(1))
	c.AddStat("n", 3)
	r := &Run{RunID: "x", Version: "1.0", Started: time.Now(), Verdict: sdk.Pass,
		Tests: []*runner.TestResult{{Name: "t", Base: "t", Status: sdk.Pass, Checks: []sdk.CheckResult{c},
			Truth: map[string]float64{"bad": math.NaN(), "ok": 2}}}}
	p := filepath.Join(t.TempDir(), "result.json")
	if err := r.Save(p); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	st := got.Tests[0].Checks[0].Stats
	if len(st) != 3 || st[2].Value != 3 || got.Tests[0].Truth["ok"] != 2 || got.Version != "1.0" {
		t.Fatalf("round trip lost data: %+v %+v", st, got.Tests[0].Truth)
	}
	if !got.Started.Equal(r.Started) {
		t.Fatalf("time not preserved: %v vs %v", got.Started, r.Started)
	}
}
