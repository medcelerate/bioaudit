// Package lineage keeps the history of every audited tool version so that a
// regression can be traced to the first version where it appeared.
//
// Layout (inside each tool folder, so history travels with the tool spec):
//
//	tools/<tool>/lineage/runs.jsonl                 one JSON record per run (append-only)
//	tools/<tool>/lineage/snapshots/<version>/<test>/<output>.tsv
//
// Snapshots are the parsed outputs of the latest run of each version; they
// let a new version be compared row by row with an older one.
package lineage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

// Record is one run of one tool version.
type Record struct {
	RunID     string         `json:"run_id"`
	Time      time.Time      `json:"time"`
	Tool      string         `json:"tool"`
	Version   string         `json:"version"`
	Detected  string         `json:"detected_version,omitempty"`
	Framework string         `json:"bioaudit_version"`
	Commit    string         `json:"repo_commit,omitempty"`
	Host      string         `json:"host,omitempty"`
	Verdict   sdk.Status     `json:"verdict"`
	Static    *StaticRec     `json:"static,omitempty"`
	Tests     []TestRec      `json:"tests"`
	Partial   bool           `json:"partial,omitempty"` // only some tests/parts were run
	Notes     []string       `json:"notes,omitempty"`
	Extra     map[string]any `json:"extra,omitempty"`
}

// StaticRec summarizes static findings of a run.
type StaticRec struct {
	Source     string         `json:"source"`
	BySeverity map[string]int `json:"by_severity"`
	Findings   []FindingRec   `json:"findings"`
}

// FindingRec identifies a finding independently of its line number.
type FindingRec struct {
	Fingerprint string `json:"fp"`
	RuleID      string `json:"rule"`
	Severity    string `json:"severity"`
	Title       string `json:"title"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Function    string `json:"function,omitempty"`
}

// TestRec summarizes a test.
type TestRec struct {
	Name    string             `json:"name"`
	Status  sdk.Status         `json:"status"`
	Checks  []CheckRec         `json:"checks"`
	Metrics map[string]float64 `json:"metrics,omitempty"`
	Digests map[string]string  `json:"digests,omitempty"`
}

// CheckRec summarizes a check.
type CheckRec struct {
	ID       string     `json:"id"`
	Status   sdk.Status `json:"status"`
	Observed string     `json:"observed,omitempty"`
}

// Store reads and writes one tool's lineage.
type Store struct{ Dir string }

// Open returns the store for a tool folder (tools/<tool>/lineage).
func Open(dir string) *Store { return &Store{Dir: dir} }

// Append adds a record.
func (s *Store) Append(r Record) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, "runs.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, t := range r.Tests { // JSON has no NaN/Inf: drop undefined metrics
		for k, v := range t.Metrics {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				delete(t.Metrics, k)
			}
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// Records returns all records (oldest first).
func (s *Store) Records() ([]Record, error) {
	f, err := os.Open(filepath.Join(s.Dir, "runs.jsonl"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("%s/runs.jsonl line %d: %v", s.Dir, n, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// file names must also be valid in CI artifact uploads (no ':' etc.)
var unsafe = regexp.MustCompile(`[^A-Za-z0-9._#-]+`)

func clean(s string) string { return unsafe.ReplaceAllString(s, "_") }

// SaveSnapshot stores parsed outputs of a test for a version.
func (s *Store) SaveSnapshot(version, test string, outputs map[string]*sdk.Table) error {
	dir := filepath.Join(s.Dir, "snapshots", clean(version), clean(test))
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, t := range outputs {
		if err := t.WriteTSV(filepath.Join(dir, clean(name)+".tsv")); err != nil {
			return err
		}
	}
	return nil
}

// LoadSnapshot returns the stored outputs of a test for a version.
func (s *Store) LoadSnapshot(version, test string) map[string]*sdk.Table {
	dir := filepath.Join(s.Dir, "snapshots", clean(version), clean(test))
	files, _ := filepath.Glob(filepath.Join(dir, "*.tsv"))
	if len(files) == 0 {
		return nil
	}
	out := map[string]*sdk.Table{}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".tsv")
		if t, err := sdk.ReadDelimited(name, f, sdk.ReadOptions{}); err == nil {
			out[name] = t
		}
	}
	return out
}

// SnapshotVersions lists versions that have snapshots for a test.
func (s *Store) SnapshotVersions(test string) []string {
	dirs, _ := filepath.Glob(filepath.Join(s.Dir, "snapshots", "*", clean(test)))
	var out []string
	for _, d := range dirs {
		out = append(out, filepath.Base(filepath.Dir(d)))
	}
	SortVersions(out)
	return out
}

// CompareVersions orders version strings numerically where possible
// ("1.10.0" > "1.9.2"; "0.4.12" > "0.4.9"); non-numeric parts compare as
// text, and pre-release suffixes sort before the release.
func CompareVersions(a, b string) int {
	pa, pb := splitVersion(a), splitVersion(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		if i >= len(pa) { // a ended: a < b unless b continues with a pre-release tag
			if _, err := strconv.Atoi(pb[i]); err != nil {
				return 1
			}
			return -1
		}
		if i >= len(pb) {
			if _, err := strconv.Atoi(pa[i]); err != nil {
				return -1
			}
			return 1
		}
		x, y := pa[i], pb[i]
		xi, xerr := strconv.Atoi(x)
		yi, yerr := strconv.Atoi(y)
		switch {
		case xerr == nil && yerr == nil:
			if xi != yi {
				if xi < yi {
					return -1
				}
				return 1
			}
		case xerr == nil: // number vs text: release > pre-release text
			return 1
		case yerr == nil:
			return -1
		default:
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		}
	}
	return 0
}

var verSplit = regexp.MustCompile(`\d+|[A-Za-z]+`)

func splitVersion(v string) []string {
	return verSplit.FindAllString(strings.TrimPrefix(strings.ToLower(v), "v"), -1)
}

// SortVersions sorts in place, oldest first.
func SortVersions(vs []string) {
	sort.SliceStable(vs, func(i, j int) bool { return CompareVersions(vs[i], vs[j]) < 0 })
}

// --- analysis -------------------------------------------------------------

// Analysis is the lineage view used in reports and `bioaudit lineage`.
type Analysis struct {
	Tool     string           `json:"tool"`
	Versions []VersionRow     `json:"versions"`
	Checks   []CheckHistory   `json:"checks"`
	Findings []FindingHistory `json:"findings"`
	Metrics  []MetricHistory  `json:"metrics"`
	Outputs  []OutputChange   `json:"output_changes"`
	Events   []string         `json:"events"` // human-readable summary
}

// VersionRow is the latest run of a version.
type VersionRow struct {
	Version  string     `json:"version"`
	Verdict  sdk.Status `json:"verdict"`
	Time     time.Time  `json:"time"`
	RunID    string     `json:"run_id"`
	Findings int        `json:"static_findings"`
	Tests    int        `json:"tests"`
}

// CheckHistory is the status of one check across versions.
type CheckHistory struct {
	Key        string                `json:"key"` // test/check
	Statuses   map[string]sdk.Status `json:"statuses"`
	Observed   map[string]string     `json:"observed"`
	Introduced string                `json:"introduced,omitempty"` // first failing version after a pass
	LastGood   string                `json:"last_good,omitempty"`
	Fixed      string                `json:"fixed,omitempty"`
	Since      string                `json:"present_since,omitempty"` // failing in the oldest tested version
}

// FindingHistory tracks a static finding across versions.
type FindingHistory struct {
	FindingRec
	FirstSeen string   `json:"first_seen"`
	LastSeen  string   `json:"last_seen"`
	Versions  []string `json:"versions"`
	Gone      string   `json:"gone_in,omitempty"`
}

// MetricHistory tracks a metric across versions.
type MetricHistory struct {
	Key    string             `json:"key"` // test/metric
	Values map[string]float64 `json:"values"`
	Swings map[string]string  `json:"swings,omitempty"` // version -> reason
}

// OutputChange notes that an output's content changed between versions.
type OutputChange struct {
	Test, Output, From, To string
}

func failing(s sdk.Status) bool {
	return s == sdk.Fail || s == sdk.XFail || s == sdk.Error
}

// Analyze builds the lineage view from records (latest full record per
// version wins; partial runs fill in tests they include).
func Analyze(tool string, recs []Record) *Analysis {
	a := &Analysis{Tool: tool}
	latest := mergeByVersion(recs)
	var versions []string
	for v := range latest {
		versions = append(versions, v)
	}
	SortVersions(versions)
	for _, v := range versions {
		r := latest[v]
		row := VersionRow{Version: v, Verdict: r.Verdict, Time: r.Time, RunID: r.RunID, Tests: len(r.Tests)}
		if r.Static != nil {
			row.Findings = len(r.Static.Findings)
		}
		a.Versions = append(a.Versions, row)
	}

	// checks
	checks := map[string]*CheckHistory{}
	var checkKeys []string
	metrics := map[string]*MetricHistory{}
	var metricKeys []string
	digests := map[string]map[string]string{} // test/output -> version -> digest
	for _, v := range versions {
		for _, t := range latest[v].Tests {
			for _, c := range t.Checks {
				k := t.Name + "/" + c.ID
				h, ok := checks[k]
				if !ok {
					h = &CheckHistory{Key: k, Statuses: map[string]sdk.Status{}, Observed: map[string]string{}}
					checks[k] = h
					checkKeys = append(checkKeys, k)
				}
				h.Statuses[v] = c.Status
				h.Observed[v] = c.Observed
			}
			for m, val := range t.Metrics {
				k := t.Name + "/" + m
				h, ok := metrics[k]
				if !ok {
					h = &MetricHistory{Key: k, Values: map[string]float64{}}
					metrics[k] = h
					metricKeys = append(metricKeys, k)
				}
				h.Values[v] = val
			}
			for o, d := range t.Digests {
				k := t.Name + "/" + o
				if digests[k] == nil {
					digests[k] = map[string]string{}
				}
				digests[k][v] = d
			}
		}
	}
	for _, k := range checkKeys {
		h := checks[k]
		prevV := ""
		var prev sdk.Status
		for _, v := range versions {
			s, ok := h.Statuses[v]
			if !ok {
				continue
			}
			if prevV == "" && failing(s) {
				h.Since = v
			}
			if prevV != "" {
				if !failing(prev) && failing(s) && h.Introduced == "" {
					h.Introduced, h.LastGood = v, prevV
					a.Events = append(a.Events, fmt.Sprintf("REGRESSION %s: passes in %s, fails from %s", k, prevV, v))
				}
				if failing(prev) && !failing(s) && (s == sdk.Pass || s == sdk.XPass) {
					h.Fixed = v
					a.Events = append(a.Events, fmt.Sprintf("FIXED %s: fails in %s, passes in %s", k, prevV, v))
				}
			}
			prevV, prev = v, s
		}
		if h.Since != "" && h.Introduced == "" && len(versions) > 0 {
			a.Events = append(a.Events, fmt.Sprintf("PRESENT SINCE OLDEST TESTED VERSION %s: %s", h.Since, k))
		}
		a.Checks = append(a.Checks, *h)
	}
	// static findings
	fh := map[string]*FindingHistory{}
	var fkeys []string
	for _, v := range versions {
		r := latest[v]
		if r.Static == nil {
			continue
		}
		for _, f := range r.Static.Findings {
			h, ok := fh[f.Fingerprint]
			if !ok {
				h = &FindingHistory{FindingRec: f, FirstSeen: v}
				fh[f.Fingerprint] = h
				fkeys = append(fkeys, f.Fingerprint)
			}
			h.LastSeen = v
			h.Versions = append(h.Versions, v)
		}
	}
	staticVersions := []string{}
	for _, v := range versions {
		if latest[v].Static != nil {
			staticVersions = append(staticVersions, v)
		}
	}
	for _, k := range fkeys {
		h := fh[k]
		for i, v := range staticVersions {
			if v == h.LastSeen && i+1 < len(staticVersions) {
				h.Gone = staticVersions[i+1]
			}
		}
		if len(staticVersions) > 1 && h.FirstSeen != staticVersions[0] && (h.Severity == "high" || h.Severity == "critical") {
			a.Events = append(a.Events, fmt.Sprintf("NEW STATIC FINDING in %s: %s %s (%s:%d)", h.FirstSeen, h.RuleID, h.Title, h.File, h.Line))
		}
		a.Findings = append(a.Findings, *h)
	}
	// metrics: flag wild swings across versions
	for _, k := range metricKeys {
		h := metrics[k]
		var vs []string
		var xs []float64
		for _, v := range versions {
			if x, ok := h.Values[v]; ok && !math.IsNaN(x) {
				vs = append(vs, v)
				xs = append(xs, x)
			}
		}
		h.Swings = map[string]string{}
		if len(xs) >= 4 {
			z := stats.RobustZ(xs)
			for i := range xs {
				if math.Abs(z[i]) > 4 {
					h.Swings[vs[i]] = fmt.Sprintf("robust z = %.1f vs other versions", z[i])
				}
			}
		}
		for i := 1; i < len(xs); i++ {
			prev, cur := xs[i-1], xs[i]
			den := math.Max(math.Abs(prev), 1e-12)
			if rel := math.Abs(cur-prev) / den; rel > 0.25 && math.Abs(cur-prev) > 1e-9 {
				if _, done := h.Swings[vs[i]]; !done {
					h.Swings[vs[i]] = fmt.Sprintf("%+.0f%% vs %s", 100*(cur-prev)/den, vs[i-1])
				}
			}
		}
		for v, why := range h.Swings {
			a.Events = append(a.Events, fmt.Sprintf("METRIC SWING %s in %s: %s", k, v, why))
		}
		a.Metrics = append(a.Metrics, *h)
	}
	// output digests
	dk := make([]string, 0, len(digests))
	for k := range digests {
		dk = append(dk, k)
	}
	sort.Strings(dk)
	for _, k := range dk {
		prevV, prevD := "", ""
		for _, v := range versions {
			d, ok := digests[k][v]
			if !ok {
				continue
			}
			if prevV != "" && d != prevD {
				parts := strings.SplitN(k, "/", 2)
				a.Outputs = append(a.Outputs, OutputChange{Test: parts[0], Output: parts[1], From: prevV, To: v})
			}
			prevV, prevD = v, d
		}
	}
	sort.Strings(a.Events)
	return a
}

// mergeByVersion takes, per version, the latest full run and overlays the
// tests (and static results) of newer partial runs.
func mergeByVersion(recs []Record) map[string]Record {
	sorted := append([]Record(nil), recs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Time.Before(sorted[j].Time) })
	out := map[string]Record{}
	for _, r := range sorted {
		prev, ok := out[r.Version]
		if !ok || !r.Partial {
			out[r.Version] = r
			continue
		}
		merged := prev
		merged.Time, merged.RunID = r.Time, r.RunID
		if r.Static != nil {
			merged.Static = r.Static
		}
		byName := map[string]int{}
		tests := append([]TestRec(nil), prev.Tests...)
		for i, t := range tests {
			byName[t.Name] = i
		}
		for _, t := range r.Tests {
			if i, ok := byName[t.Name]; ok {
				tests[i] = t
			} else {
				tests = append(tests, t)
			}
		}
		merged.Tests = tests
		merged.Verdict = sdk.Pass
		for _, t := range tests {
			merged.Verdict = sdk.Worst(merged.Verdict, t.Status)
		}
		if merged.Static != nil && len(merged.Static.Findings) > 0 && merged.Verdict == sdk.Pass {
			merged.Verdict = r.Verdict
		}
		out[r.Version] = merged
	}
	return out
}

// PreviousVersion returns the newest version in candidates older than v
// (or the newest other version when none is older).
func PreviousVersion(v string, candidates []string) string {
	best := ""
	for _, c := range candidates {
		if c == v {
			continue
		}
		if CompareVersions(c, v) < 0 && (best == "" || CompareVersions(c, best) > 0) {
			best = c
		}
	}
	return best
}
