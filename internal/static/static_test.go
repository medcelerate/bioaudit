package static

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pySrc = `import numpy as np

class DeseqStats:
    def run_wald(self):
        counts = np.array(self.dds.X)
        if self.dds.refit_cooks:
            counts[:, idx] = self.dds.counts_to_refit.X
        return counts

    def lfc_shrink(self, coeff=None):
        """Shrink LFCs; docstring mentions replaced counts but is not code."""
        lfcs = fit(
            counts=self.dds.X[:, self.dds.non_zero_idx],
            size=size,
        )
        return lfcs

    def ok(self):
        x = np.std(values, ddof=1)
        y = np.std(values)  # bioaudit:ignore[NUM-003]
        z = np.var(values)
        if x == np.nan:
            pass
`

const rSrc = `lfcShrink <- function(dds, coef,
                      contrast, res,
                      type = c("apeglm", "ashr", "normal"),
                      lfcThreshold = 0,
                      svalue = FALSE) {
  # counts(dds) in a comment should not matter
  Y <- counts(dds)
  fit <- apeglm(Y = Y, x = design)
  for (i in 1:length(fit)) {
    if (fit[i] == NA) next
  }
  fit
}

getContrast <- function(object, contrast) {
  if ("replaceCounts" %in% assayNames(object)) {
    counts <- assays(object)[["replaceCounts"]]
  } else {
    counts <- counts(object)
  }
  m <- x[idx, ]
  m2 <- x[idx, , drop = FALSE]
}
`

const cSrc = `#include <stdio.h>
static int merge_intervals(const char *line) {
    int start = atoi(line);
    int64_t end = 0;
    char buf[10];
    strcpy(buf, line);
    if (start > 0) {
        return 1;
    }
    return 0;
}
`

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func findingsByRule(res *Result) map[string][]Finding {
	m := map[string][]Finding{}
	for _, f := range res.Findings {
		m[f.RuleID] = append(m[f.RuleID], f)
	}
	return m
}

func TestBuiltinRulesLoad(t *testing.T) {
	rules, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) < 25 {
		t.Fatalf("expected a substantial rule pack, got %d", len(rules))
	}
}

func TestAnalyze(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ds.py", pySrc)
	write(t, dir, "lfcShrink.R", rSrc)
	write(t, dir, "merge.c", cSrc)
	os.MkdirAll(filepath.Join(dir, "tests"), 0o755)
	write(t, filepath.Join(dir, "tests"), "test_x.py", "y = np.std(v)\n")
	rules, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	res, err := Analyze(dir, rules, Options{})
	if err != nil {
		t.Fatal(err)
	}
	by := findingsByRule(res)

	// flagship: PyDESeq2-style provenance mismatch in lfc_shrink only
	p := by["BIO-PROV-001"]
	if len(p) != 1 || p[0].Function != "lfc_shrink" || p[0].Line != 13 {
		t.Fatalf("BIO-PROV-001: want one finding in lfc_shrink at line 13, got %+v", p)
	}
	// R variant: lfcShrink flagged, getContrast (uses replaceCounts) not
	r := by["BIO-PROV-002"]
	if len(r) != 1 || r[0].Function != "lfcShrink" || r[0].Line != 7 {
		t.Fatalf("BIO-PROV-002 (multi-line signature): want lfcShrink line 7, got %+v", r)
	}
	if len(by["NUM-003"]) != 1 || by["NUM-003"][0].Line != 21 {
		t.Fatalf("NUM-003 (ddof, with one suppressed): %+v", by["NUM-003"])
	}
	if res.SuppressedCnt < 1 {
		t.Fatal("suppression comment ignored")
	}
	for _, id := range []string{"NUM-001", "NUM-002", "R-001", "R-003", "C-001", "C-002", "C-003"} {
		if len(by[id]) == 0 {
			t.Errorf("expected rule %s to fire", id)
		}
	}
	for _, f := range by["R-003"] {
		if strings.Contains(f.Snippet, "drop = FALSE") {
			t.Errorf("R-003 fired on drop = FALSE: %s", f.Snippet)
		}
	}
	for _, f := range res.Findings {
		if strings.HasPrefix(f.File, "tests/") {
			t.Errorf("tests/ should be excluded by default: %+v", f)
		}
	}
	// SARIF round trip
	out := filepath.Join(dir, "x.sarif")
	if err := WriteSARIF(out, res.Findings, rules); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	back, err := ReadSARIF(data, "roundtrip", "")
	if err != nil || len(back) != len(res.Findings) {
		t.Fatalf("SARIF round trip: %v, %d vs %d", err, len(back), len(res.Findings))
	}
}

func TestFunctionsC(t *testing.T) {
	p := prepare(cSrc, "c")
	fs := functions(p, "c")
	if len(fs) != 1 || fs[0].name != "merge_intervals" || fs[0].start != 2 || fs[0].end != 11 {
		t.Fatalf("C functions: %+v", fs)
	}
	p = prepare("package x\nfunc (s *S) Run(a int) (int, error) {\n\tif a > 0 {\n\t\treturn 1, nil\n\t}\n\treturn 0, nil\n}\n", "go")
	fs = functions(p, "go")
	if len(fs) != 1 || fs[0].name != "Run" || fs[0].end != 7 {
		t.Fatalf("Go functions: %+v", fs)
	}
}

func TestGlob(t *testing.T) {
	cases := []struct {
		g, p string
		ok   bool
	}{
		{"**/tests/**", "a/tests/b.py", true},
		{"**/tests/**", "tests/b.py", true},
		{"**/tests/**", "tests/", true},
		{"src/*.c", "src/a.c", true},
		{"src/*.c", "src/x/a.c", false},
		{"pydeseq2/**/*.py", "pydeseq2/ds.py", true},
	}
	for _, c := range cases {
		if globMatch(c.g, c.p) != c.ok {
			t.Errorf("glob %q on %q: want %v", c.g, c.p, c.ok)
		}
	}
}
