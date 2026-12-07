package lineage

import (
	"strings"
	"testing"
	"time"

	"github.com/medcelerate/bioaudit/pkg/sdk"
)

func TestCompareVersions(t *testing.T) {
	vs := []string{"1.10.0", "0.4.12", "1.9.2", "v0.4.9", "1.10.0rc1", "2"}
	SortVersions(vs)
	want := "v0.4.9 0.4.12 1.9.2 1.10.0rc1 1.10.0 2"
	if strings.Join(vs, " ") != want {
		t.Fatalf("got %v want %s", vs, want)
	}
	if PreviousVersion("1.10.0", vs) != "1.10.0rc1" || PreviousVersion("v0.4.9", vs) != "" {
		t.Fatal("PreviousVersion wrong")
	}
}

func rec(v string, sign sdk.Status, metric float64, findings ...string) Record {
	r := Record{Version: v, Time: time.Now(), Verdict: sign, Tests: []TestRec{{
		Name: "spike", Status: sign,
		Checks:  []CheckRec{{ID: "sign_agreement", Status: sign}, {ID: "range", Status: sdk.Pass}},
		Metrics: map[string]float64{"n_sig": metric},
		Digests: map[string]string{"results": "d" + v},
	}}}
	r.Static = &StaticRec{}
	for _, f := range findings {
		r.Static.Findings = append(r.Static.Findings, FindingRec{Fingerprint: f, RuleID: "R-" + f, Severity: "high", Title: f})
	}
	return r
}

func TestAnalyze(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	for _, r := range []Record{
		rec("1.2.0", sdk.Fail, 150, "a", "b"),
		rec("1.0.0", sdk.Pass, 100, "a"),
		rec("1.1.0", sdk.Pass, 102, "a"),
		rec("1.3.0", sdk.Pass, 101, "a"),
	} {
		if err := s.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := s.Records()
	if err != nil || len(recs) != 4 {
		t.Fatalf("records: %v %d", err, len(recs))
	}
	a := Analyze("x", recs)
	if a.Versions[0].Version != "1.0.0" || a.Versions[3].Version != "1.3.0" {
		t.Fatalf("version order: %+v", a.Versions)
	}
	var h CheckHistory
	for _, c := range a.Checks {
		if c.Key == "spike/sign_agreement" {
			h = c
		}
	}
	if h.Introduced != "1.2.0" || h.LastGood != "1.1.0" || h.Fixed != "1.3.0" {
		t.Fatalf("check history: %+v", h)
	}
	var fb FindingHistory
	for _, f := range a.Findings {
		if f.Fingerprint == "b" {
			fb = f
		}
	}
	if fb.FirstSeen != "1.2.0" || fb.Gone != "1.3.0" {
		t.Fatalf("finding history: %+v", fb)
	}
	if _, ok := a.Metrics[0].Swings["1.2.0"]; !ok {
		t.Fatalf("metric swing not flagged: %+v", a.Metrics[0])
	}
	if len(a.Outputs) != 3 {
		t.Fatalf("output changes: %+v", a.Outputs)
	}
	// snapshots
	tb := sdk.NewTable("results", "gene", "lfc")
	tb.AddRow("g1", "1.5")
	if err := s.SaveSnapshot("1.0.0", "spike", map[string]*sdk.Table{"results": tb}); err != nil {
		t.Fatal(err)
	}
	got := s.LoadSnapshot("1.0.0", "spike")
	if got["results"].Value(0, "lfc") != "1.5" || len(s.SnapshotVersions("spike")) != 1 {
		t.Fatal("snapshot round trip failed")
	}
}
