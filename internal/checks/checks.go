// Package checks registers bioaudit's built-in checks. Each check takes the
// parsed outputs (joined with ground truth when available) and decides
// PASS/WARN/FAIL using explicit statistics, so a report always shows *why*.
package checks

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

var (
	pOutput   = sdk.ParamDoc{Name: "output", Doc: "output name (default: the only output)"}
	pColumn   = sdk.ParamDoc{Name: "column", Doc: "output column"}
	pTruth    = sdk.ParamDoc{Name: "truth", Doc: "truth column (from the generator) to compare against"}
	pWhere    = sdk.ParamDoc{Name: "where", Doc: "row filter, e.g. `padj < 0.05 and abs(truth.true_log2fc) > 0.5`"}
	pVariant  = sdk.ParamDoc{Name: "variant", Doc: "metamorphic variant name"}
	pMaxFlips = sdk.ParamDoc{Name: "max_flips", Default: "0", Doc: "allowed sign disagreements"}
)

func init() {
	reg := sdk.RegisterCheck
	reg("row_count", "Number of output rows equals/within bounds of an expected value or truth scalar.", rowCount,
		pOutput, pWhere, sdk.ParamDoc{Name: "equals"}, sdk.ParamDoc{Name: "equals_truth", Doc: "truth scalar name"},
		sdk.ParamDoc{Name: "min"}, sdk.ParamDoc{Name: "max"}, sdk.ParamDoc{Name: "tolerance", Default: "0"})
	reg("no_missing", "Columns contain no NA/NaN/Inf (beyond max_fraction).", noMissing,
		pOutput, sdk.ParamDoc{Name: "columns", Doc: "list (default: all)"}, pWhere, sdk.ParamDoc{Name: "max_fraction", Default: "0"})
	reg("range", "All values of a column lie within [min, max] (e.g. p-values in [0,1]).", rangeCheck,
		pOutput, pColumn, pWhere, sdk.ParamDoc{Name: "min"}, sdk.ParamDoc{Name: "max"})
	reg("ids_preserved", "Output row IDs match the input/truth IDs exactly: nothing dropped, added, duplicated or mangled (e.g. SEPT2 -> 2-Sep).", idsPreserved,
		pOutput, sdk.ParamDoc{Name: "column", Doc: "ID column (default: output key)"}, sdk.ParamDoc{Name: "allow_missing", Default: "0"})
	reg("unique_keys", "The key column has no duplicates.", uniqueKeys, pOutput, pColumn)
	reg("close_to_truth", "Estimates are within an absolute/relative tolerance of truth for most rows.", closeToTruth,
		pOutput, pColumn, pTruth, pWhere, sdk.ParamDoc{Name: "abs_tol", Default: "0"}, sdk.ParamDoc{Name: "rel_tol", Default: "0"},
		sdk.ParamDoc{Name: "max_fraction_outside", Default: "0"})
	reg("correlation", "Pearson/Spearman correlation between a column and truth (or another column) is at least `min`.", correlation,
		pOutput, pColumn, pTruth, sdk.ParamDoc{Name: "with", Doc: "other output column instead of truth"}, pWhere,
		sdk.ParamDoc{Name: "method", Default: "spearman"}, sdk.ParamDoc{Name: "min", Default: "0.5"})
	reg("sign_agreement", "Signs of a column agree with truth (or with another column `with`), e.g. no significant fold-change sign reversals.", signAgreement,
		pOutput, pColumn, pTruth, sdk.ParamDoc{Name: "with", Doc: "other output column instead of truth"}, pWhere,
		sdk.ParamDoc{Name: "min_effect", Default: "0", Doc: "ignore rows where |reference| < min_effect"}, pMaxFlips,
		sdk.ParamDoc{Name: "max_rate", Doc: "allowed flip rate (overrides max_flips)"})
	reg("fdr", "Among rows called significant, the fraction that are true nulls (observed FDR) is at most `max_fdr`; also reports power.", fdrCheck,
		pOutput, sdk.ParamDoc{Name: "called", Default: "padj < 0.05", Doc: "expression selecting discoveries"},
		sdk.ParamDoc{Name: "null", Default: "truth.is_null == 1", Doc: "expression selecting true nulls"},
		sdk.ParamDoc{Name: "max_fdr", Default: "0.1"}, sdk.ParamDoc{Name: "min_power", Default: "0"})
	reg("pvalue_calibration", "P-values of true-null rows are Uniform(0,1) (KS test) and the false-positive rate at alpha is not inflated.", pvalCalibration,
		pOutput, pColumn, sdk.ParamDoc{Name: "null", Default: "truth.is_null == 1"}, sdk.ParamDoc{Name: "alpha", Default: "0.05"},
		sdk.ParamDoc{Name: "min_ks_p", Default: "0.001"}, sdk.ParamDoc{Name: "max_inflation", Default: "1.5", Doc: "allowed observed/nominal FPR ratio"})
	reg("interval_coverage", "Confidence intervals estimate ± z·SE contain the truth at (close to) the nominal rate.", intervalCoverage,
		pOutput, sdk.ParamDoc{Name: "estimate"}, sdk.ParamDoc{Name: "se"}, pTruth, pWhere,
		sdk.ParamDoc{Name: "level", Default: "0.95"}, sdk.ParamDoc{Name: "min_coverage", Doc: "default level - 0.05"},
		sdk.ParamDoc{Name: "scale", Default: "1", Doc: "multiply truth by this (e.g. 0.6931 for log2->ln)"})
	reg("swing", "Detects wild swings between two columns of the same output (e.g. MLE vs shrunk estimates) with robust z-scores and sign flips.", swingColumns,
		pOutput, sdk.ParamDoc{Name: "a", Doc: "reference column"}, sdk.ParamDoc{Name: "b", Doc: "compared column"}, pWhere,
		sdk.ParamDoc{Name: "significant", Doc: "rows where sign flips are errors"}, sdk.ParamDoc{Name: "z", Default: "6"},
		sdk.ParamDoc{Name: "rel_tol", Default: "0.1", Doc: "a swing must change by more than this fraction of the value"},
		sdk.ParamDoc{Name: "abs_tol", Default: "5% of MAD", Doc: "...and by more than this absolute amount"},
		sdk.ParamDoc{Name: "min_effect", Default: "0"}, pMaxFlips, sdk.ParamDoc{Name: "max_swings", Default: "-1", Doc: "-1 = report only"})
	reg("scalar", "A single value (first row of a column, or a metric) equals an expected number or truth scalar.", scalarCheck,
		pOutput, pColumn, sdk.ParamDoc{Name: "metric"}, sdk.ParamDoc{Name: "equals"}, sdk.ParamDoc{Name: "equals_truth"},
		sdk.ParamDoc{Name: "abs_tol", Default: "0"}, sdk.ParamDoc{Name: "rel_tol", Default: "0"}, sdk.ParamDoc{Name: "min"}, sdk.ParamDoc{Name: "max"})
	reg("metamorphic", "Compares base outputs with a transformed-input variant: relation equal | negate | same_sign | same_set | correlated.", metamorphic,
		pOutput, pVariant, pColumn, pWhere, sdk.ParamDoc{Name: "relation", Default: "equal"},
		sdk.ParamDoc{Name: "abs_tol", Default: "1e-6"}, sdk.ParamDoc{Name: "rel_tol", Default: "1e-6"},
		sdk.ParamDoc{Name: "id_prefix", Doc: "prefix the variant added to IDs (rename_ids)"},
		sdk.ParamDoc{Name: "min_correlation", Default: "0.99"}, sdk.ParamDoc{Name: "max_violations", Default: "0"})
	reg("set_concordance", "Compares the set of keys an output reports (e.g. splice junctions, peaks, variants) with a truth set: precision, recall, F1 with Wilson CIs.", setConcordance,
		pOutput, sdk.ParamDoc{Name: "column", Doc: "key column (default: output key)"}, pWhere, sdk.ParamDoc{Name: "truth_table", Doc: "named truth table"},
		sdk.ParamDoc{Name: "truth_where", Doc: "filter on the truth table"}, sdk.ParamDoc{Name: "min_recall", Default: "0"},
		sdk.ParamDoc{Name: "min_precision", Default: "0"}, sdk.ParamDoc{Name: "min_f1", Default: "0"})
	reg("interval_overlap", "Overlap-based precision/recall of reported intervals (chrom/start/end, e.g. called peaks) against truth intervals: a call is a true positive if it overlaps a truth interval by at least min_overlap bp (after slop).", intervalOverlap,
		pOutput, pWhere, sdk.ParamDoc{Name: "truth_table", Default: "(main)"}, sdk.ParamDoc{Name: "truth_where"},
		sdk.ParamDoc{Name: "min_overlap", Default: "1"}, sdk.ParamDoc{Name: "slop", Default: "0", Doc: "bp added to both sides of truth intervals"},
		sdk.ParamDoc{Name: "min_recall", Default: "0"}, sdk.ParamDoc{Name: "min_precision", Default: "0"}, sdk.ParamDoc{Name: "min_f1", Default: "0"})
	reg("variant_concordance", "Variant calls vs truth by CHROM:POS:REF:ALT: precision/recall per type and genotype concordance of true positives.", variantConcordance,
		pOutput, sdk.ParamDoc{Name: "variant_type", Default: "all", Doc: "snp | indel | all"}, pWhere, sdk.ParamDoc{Name: "truth_table", Default: "(main)"},
		sdk.ParamDoc{Name: "min_recall", Default: "0"}, sdk.ParamDoc{Name: "min_precision", Default: "0"},
		sdk.ParamDoc{Name: "min_genotype_concordance", Default: "0"})
	reg("expression", "Every row (optionally filtered by `where`) satisfies an expression, e.g. `end > start`.", exprCheck,
		pOutput, pWhere, sdk.ParamDoc{Name: "assert"}, sdk.ParamDoc{Name: "max_violations", Default: "0"})
}

// --- helpers -------------------------------------------------------------

// load returns the output (joined with truth, or with `truth_table`) and
// the `where` mask.
func load(ctx *sdk.CheckContext, a sdk.Args) (*sdk.Table, []bool, error) {
	t, err := ctx.WithTruthTable(a.String("output", ""), a.String("truth_table", ""))
	if err != nil {
		return nil, nil, err
	}
	m, err := sdk.Filter(t, a.String("where", ""))
	return t, m, err
}

func truthCol(a sdk.Args) string {
	if w := a.String("with", ""); w != "" {
		return w
	}
	c := a.String("truth", "")
	if c != "" && !strings.HasPrefix(c, "truth.") {
		c = "truth." + c
	}
	return c
}

func keyOf(ctx *sdk.CheckContext, a sdk.Args, t *sdk.Table) []string {
	k := ctx.Keys[a.String("output", "")]
	if k == "" && len(ctx.Keys) == 1 {
		for _, v := range ctx.Keys {
			k = v
		}
	}
	if k != "" && t.Has(k) {
		v, _ := t.Strings(k)
		return v
	}
	out := make([]string, t.Len())
	for i := range out {
		out[i] = fmt.Sprintf("row %d", i+1)
	}
	return out
}

func floats(t *sdk.Table, cols ...string) ([][]float64, error) {
	out := make([][]float64, len(cols))
	for i, c := range cols {
		if c == "" {
			return nil, fmt.Errorf("missing column argument")
		}
		v, err := t.Floats(c)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func f(v float64) string { return sdk.FormatFloat(v) }

func pct(v float64) string {
	if math.IsNaN(v) {
		return "NA"
	}
	return fmt.Sprintf("%.2f%%", 100*v)
}

func needTruth(ctx *sdk.CheckContext, a sdk.Args) *sdk.CheckResult {
	if tt, _, _ := ctx.TruthTable(a.String("truth_table", "")); strings.HasPrefix(truthCol(a), "truth.") && tt == nil {
		r := sdk.Skipf("no ground truth available (user data); check skipped")
		return &r
	}
	return nil
}

// --- checks --------------------------------------------------------------

func rowCount(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	n := 0
	for _, v := range m {
		if v {
			n++
		}
	}
	tol := a.Float("tolerance", 0)
	var r sdk.CheckResult
	switch {
	case a.Has("equals") || a.Has("equals_truth"):
		want := a.Float("equals", math.NaN())
		if a.Has("equals_truth") {
			v, ok := ctx.TruthScalars[a.String("equals_truth", "")]
			if !ok {
				if ctx.Truth == nil && len(ctx.TruthScalars) == 0 {
					return sdk.Skipf("no ground truth available")
				}
				return sdk.Errorf("unknown truth scalar %q", a.String("equals_truth", ""))
			}
			want = v
		}
		if math.Abs(float64(n)-want) <= tol {
			r = sdk.Passf("%d rows as expected", n)
		} else {
			r = sdk.Failf("%d rows, expected %s", n, f(want))
		}
		r.Expected = f(want)
	default:
		lo, hi := a.Float("min", math.Inf(-1)), a.Float("max", math.Inf(1))
		if float64(n) >= lo && float64(n) <= hi {
			r = sdk.Passf("%d rows within [%s, %s]", n, f(lo), f(hi))
		} else {
			r = sdk.Failf("%d rows outside [%s, %s]", n, f(lo), f(hi))
		}
		r.Expected = fmt.Sprintf("[%s, %s]", f(lo), f(hi))
	}
	r.Observed = fmt.Sprint(n)
	_ = t
	return r
}

func noMissing(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	t, err := ctx.Output(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	m, err := sdk.Filter(t, a.String("where", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	cols := a.Strings("columns")
	if len(cols) == 0 {
		cols = a.Strings("column")
	}
	if len(cols) == 0 {
		cols = t.Columns
	}
	keys := keyOf(ctx, a, t)
	r := sdk.CheckResult{}
	bad, total := 0, 0
	for _, c := range cols {
		v, err := t.Strings(c)
		if err != nil {
			return sdk.Errorf("%v", err)
		}
		nb := 0
		for i, s := range v {
			if !m[i] {
				continue
			}
			total++
			x := sdk.ParseFloat(s)
			if isNAText(s) || math.IsInf(x, 0) {
				nb++
				r.AddOffender(keys[i], "%s = %q", c, s)
			}
		}
		if nb > 0 {
			r.AddStat("missing:"+c, float64(nb))
		}
		bad += nb
	}
	frac := float64(bad) / math.Max(1, float64(total))
	r.Observed = fmt.Sprintf("%d missing of %d cells (%s)", bad, total, pct(frac))
	maxf := a.Float("max_fraction", 0)
	r.Expected = "≤ " + pct(maxf)
	if frac <= maxf {
		r.Status, r.Message = sdk.Pass, "no unexpected missing values"
		if bad > 0 {
			r.Message = fmt.Sprintf("%d missing values, within the allowed fraction", bad)
		}
	} else {
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d missing/non-finite values in %s", bad, strings.Join(cols, ", "))
	}
	return r
}

func isNAText(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "na", "nan", "null", "none", "n/a":
		return true
	}
	return false
}

func rangeCheck(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	col := a.String("column", "")
	v, err := t.Floats(col)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	lo, hi := a.Float("min", math.Inf(-1)), a.Float("max", math.Inf(1))
	keys := keyOf(ctx, a, t)
	r := sdk.CheckResult{Expected: fmt.Sprintf("%s in [%s, %s]", col, f(lo), f(hi))}
	obsLo, obsHi := math.Inf(1), math.Inf(-1)
	for i, x := range v {
		if !m[i] || math.IsNaN(x) {
			continue
		}
		obsLo, obsHi = math.Min(obsLo, x), math.Max(obsHi, x)
		if x < lo || x > hi {
			r.AddOffender(keys[i], "%s = %s", col, f(x))
		}
	}
	r.Observed = fmt.Sprintf("[%s, %s]", f(obsLo), f(obsHi))
	if r.Total == 0 {
		r.Status, r.Message = sdk.Pass, "all values in range"
	} else {
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d values of %s out of range", r.Total, col)
	}
	return r
}

var dateLike = regexp.MustCompile(`(?i)^(\d{1,2}-(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)|(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)-\d{1,2}|\d{4}-\d{2}-\d{2}|\d+(\.\d+)?e[+-]?\d+)$`)

func idsPreserved(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	t, err := ctx.Output(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	truth, tkey, err := ctx.TruthTable(a.String("truth_table", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	if truth == nil {
		return sdk.Skipf("no reference IDs (truth) available")
	}
	col := a.String("column", ctx.Keys[a.String("output", "")])
	if col == "" {
		return sdk.Errorf("set `column:` or the output `key:`")
	}
	m, err := sdk.Filter(t, a.String("where", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	t = t.Select(m)
	ids, err := t.Strings(col)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	tm, err := sdk.Filter(truth, a.String("truth_where", ""))
	if err != nil {
		return sdk.Errorf("truth_where: %v", err)
	}
	want, _ := truth.Select(tm).Strings(tkey)
	wantSet := map[string]bool{}
	for _, w := range want {
		wantSet[w] = true
	}
	r := sdk.CheckResult{}
	seen := map[string]int{}
	extra, dups := 0, 0
	for _, id := range ids {
		seen[id]++
		if seen[id] == 2 {
			dups++
			r.AddOffender(id, "duplicated in output")
		}
		if !wantSet[id] && seen[id] == 1 {
			extra++
			hint := "unexpected ID"
			if dateLike.MatchString(id) {
				hint = "looks like a spreadsheet-mangled gene name (date/number)"
			}
			r.AddOffender(id, "%s", hint)
		}
	}
	missing := 0
	for _, w := range want {
		if seen[w] == 0 {
			missing++
			r.AddOffender(w, "missing from output")
		}
	}
	r.AddStat("expected", float64(len(want)))
	r.AddStat("missing", float64(missing))
	r.AddStat("unexpected", float64(extra))
	r.AddStat("duplicated", float64(dups))
	r.Observed = fmt.Sprintf("%d missing, %d unexpected, %d duplicated", missing, extra, dups)
	r.Expected = fmt.Sprintf("all %d IDs exactly once", len(want))
	if missing <= a.Int("allow_missing", 0) && extra == 0 && dups == 0 {
		r.Status, r.Message = sdk.Pass, "IDs preserved"
		r.Offenders, r.Total = nil, 0
	} else {
		r.Status, r.Message = sdk.Fail, "output IDs differ from input IDs"
	}
	return r
}

func uniqueKeys(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	t, err := ctx.Output(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	col := a.String("column", ctx.Keys[a.String("output", "")])
	_, dups, err := t.KeyIndex(col)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	if len(dups) == 0 {
		return sdk.Passf("%d unique keys", t.Len())
	}
	r := sdk.Failf("%d duplicated keys in %s", len(dups), col)
	for _, d := range dups {
		r.AddOffender(d, "duplicate")
	}
	return r
}

func closeToTruth(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	if s := needTruth(ctx, a); s != nil {
		return *s
	}
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	col, tc := a.String("column", ""), truthCol(a)
	v, err := floats(t, col, tc)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	atol, rtol := a.Float("abs_tol", 0), a.Float("rel_tol", 0)
	keys := keyOf(ctx, a, t)
	r := sdk.CheckResult{}
	n := 0
	var est, tru []float64
	var hl []bool
	for i := range v[0] {
		if !m[i] {
			continue
		}
		e, tr := v[0][i], v[1][i]
		n++
		ok := !math.IsNaN(e) && math.Abs(e-tr) <= atol+rtol*math.Abs(tr)
		if !ok {
			r.AddOffender(keys[i], "%s = %s, truth = %s", col, f(e), f(tr))
		}
		est, tru, hl = append(est, e), append(tru, tr), append(hl, !ok)
	}
	frac := float64(r.Total) / math.Max(1, float64(n))
	r.AddStat("rows", float64(n))
	r.AddStat("rmse", stats.RMSE(est, tru))
	r.AddStat("mae", stats.MAE(est, tru))
	r.AddStat("bias", stats.Mean(est)-stats.Mean(tru))
	r.Observed = fmt.Sprintf("%d of %d outside tolerance (%s)", r.Total, n, pct(frac))
	r.Expected = fmt.Sprintf("|est-truth| ≤ %s + %s·|truth| for ≥ %s of rows", f(atol), f(rtol), pct(1-a.Float("max_fraction_outside", 0)))
	r.Plots = []sdk.Plot{{Kind: "scatter", Title: col + " vs truth", XLabel: tc, YLabel: col, X: tru, Y: est, Highlight: hl, RefLine: "identity"}}
	if frac <= a.Float("max_fraction_outside", 0) {
		r.Status, r.Message = sdk.Pass, "estimates agree with truth"
	} else {
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d estimates disagree with truth", r.Total)
	}
	return r
}

func correlation(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	if s := needTruth(ctx, a); s != nil {
		return *s
	}
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	col, other := a.String("column", ""), truthCol(a)
	v, err := floats(t, col, other)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	var x, y []float64
	for i := range v[0] {
		if m[i] {
			x, y = append(x, v[1][i]), append(y, v[0][i])
		}
	}
	method := a.String("method", "spearman")
	var rho float64
	if method == "pearson" {
		rho = stats.Pearson(x, y)
	} else {
		rho = stats.Spearman(x, y)
	}
	min := a.Float("min", 0.5)
	r := sdk.CheckResult{Observed: fmt.Sprintf("%s r = %.4f (n=%d)", method, rho, len(x)), Expected: fmt.Sprintf("≥ %s", f(min))}
	r.AddStat(method, rho)
	r.Plots = []sdk.Plot{{Kind: "scatter", Title: col + " vs " + other, XLabel: other, YLabel: col, X: x, Y: y, RefLine: "identity"}}
	switch {
	case math.IsNaN(rho):
		r.Status, r.Message = sdk.Fail, "correlation undefined (constant or too few values)"
	case rho >= min:
		r.Status, r.Message = sdk.Pass, "correlation acceptable"
	default:
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("correlation %.3f below %s", rho, f(min))
	}
	return r
}

func signAgreement(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	if s := needTruth(ctx, a); s != nil {
		return *s
	}
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	col, ref := a.String("column", ""), truthCol(a)
	v, err := floats(t, col, ref)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	minEff := a.Float("min_effect", 0)
	keys := keyOf(ctx, a, t)
	r := sdk.CheckResult{}
	n := 0
	var xs, ys []float64
	var hl []bool
	for i := range v[0] {
		e, rv := v[0][i], v[1][i]
		if !m[i] || math.IsNaN(e) || math.IsNaN(rv) || math.Abs(rv) < minEff || rv == 0 {
			continue
		}
		n++
		flip := stats.Sign(e) != stats.Sign(rv)
		if flip {
			r.AddOffender(keys[i], "%s = %s but %s = %s", col, f(e), ref, f(rv))
		}
		xs, ys, hl = append(xs, rv), append(ys, e), append(hl, flip)
	}
	rate := float64(r.Total) / math.Max(1, float64(n))
	lo, hi := stats.Wilson(r.Total, n, 0.95)
	r.AddStat("compared", float64(n))
	r.AddStat("flips", float64(r.Total))
	r.AddStat("flip_rate", rate)
	r.AddStat("flip_rate_ci_low", lo)
	r.AddStat("flip_rate_ci_high", hi)
	r.Observed = fmt.Sprintf("%d sign flips of %d (%s, 95%% CI %s–%s)", r.Total, n, pct(rate), pct(lo), pct(hi))
	r.Plots = []sdk.Plot{{Kind: "scatter", Title: "Sign agreement: " + col + " vs " + ref, XLabel: ref, YLabel: col, X: xs, Y: ys, Highlight: hl, RefLine: "zero"}}
	ok := false
	if a.Has("max_rate") {
		r.Expected = "flip rate ≤ " + pct(a.Float("max_rate", 0))
		ok = rate <= a.Float("max_rate", 0)
	} else {
		r.Expected = fmt.Sprintf("≤ %d flips", a.Int("max_flips", 0))
		ok = r.Total <= a.Int("max_flips", 0)
	}
	if n == 0 {
		r.Status, r.Message = sdk.Skip, "no rows to compare (column empty or filter too strict)"
		r.Plots = nil
		return r
	}
	if ok {
		r.Status, r.Message = sdk.Pass, "signs agree"
	} else {
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d sign reversal(s) between %s and %s", r.Total, col, ref)
	}
	return r
}

func fdrCheck(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	if ctx.Truth == nil {
		return sdk.Skipf("no ground truth available")
	}
	t, err := ctx.WithTruth(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	called, err := sdk.Filter(t, a.String("called", "padj < 0.05"))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	null, err := sdk.Filter(t, a.String("null", "truth.is_null == 1"))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	keys := keyOf(ctx, a, t)
	r := sdk.CheckResult{}
	nCalled, fd, nAlt, tp := 0, 0, 0, 0
	for i := range called {
		if !null[i] {
			nAlt++
		}
		if !called[i] {
			continue
		}
		nCalled++
		if null[i] {
			fd++
			r.AddOffender(keys[i], "called significant but truly null")
		} else {
			tp++
		}
	}
	fdr := float64(fd) / math.Max(1, float64(nCalled))
	power := float64(tp) / math.Max(1, float64(nAlt))
	r.AddStat("discoveries", float64(nCalled))
	r.AddStat("false_discoveries", float64(fd))
	r.AddStat("observed_fdr", fdr)
	r.AddStat("power", power)
	maxFDR := a.Float("max_fdr", 0.1)
	// one-sided binomial test: is the FDR significantly above the target?
	p := stats.BinomialTail(fd, nCalled, maxFDR)
	r.AddStat("p_fdr_exceeds", p)
	r.Observed = fmt.Sprintf("FDR %s (%d/%d), power %s", pct(fdr), fd, nCalled, pct(power))
	r.Expected = fmt.Sprintf("FDR ≤ %s, power ≥ %s", pct(maxFDR), pct(a.Float("min_power", 0)))
	switch {
	case nCalled > 0 && fdr > maxFDR && p < 0.05:
		r.Status, r.Message = sdk.Fail, "false discovery rate is significantly above target"
	case nCalled > 0 && fdr > maxFDR:
		r.Status, r.Message = sdk.Warn, "observed FDR above target (not statistically significant)"
	case power < a.Float("min_power", 0):
		r.Status, r.Message = sdk.Fail, "power below minimum"
	default:
		r.Status, r.Message = sdk.Pass, "FDR controlled"
		r.Offenders, r.Total = nil, 0
	}
	return r
}

func pvalCalibration(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	if ctx.Truth == nil {
		return sdk.Skipf("no ground truth available")
	}
	t, err := ctx.WithTruth(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	col := a.String("column", "pvalue")
	ps, err := t.Floats(col)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	null, err := sdk.Filter(t, a.String("null", "truth.is_null == 1"))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	var np []float64
	for i, p := range ps {
		if null[i] && !math.IsNaN(p) {
			np = append(np, p)
		}
	}
	if len(np) < 20 {
		return sdk.Skipf("only %d null p-values; need ≥ 20", len(np))
	}
	ks := stats.KSUniform(np)
	alpha := a.Float("alpha", 0.05)
	fp := 0
	for _, p := range np {
		if p < alpha {
			fp++
		}
	}
	fpr := float64(fp) / float64(len(np))
	pInfl := stats.BinomialTail(fp, len(np), alpha)
	r := sdk.CheckResult{}
	r.AddStat("null_pvalues", float64(len(np)))
	r.AddStat("ks_D", ks.D)
	r.AddStat("ks_p", ks.P)
	r.AddStat("fpr", fpr)
	r.AddStat("p_fpr_inflated", pInfl)
	va := alpha
	r.Plots = []sdk.Plot{{Kind: "hist", Title: "Null p-value distribution (should be flat)", XLabel: col, YLabel: "count", X: np, VLine: &va}}
	r.Observed = fmt.Sprintf("FPR at %s = %s; KS D=%.3f p=%s", f(alpha), pct(fpr), ks.D, f(ks.P))
	r.Expected = fmt.Sprintf("FPR ≈ %s (≤ ×%s), KS p ≥ %s", pct(alpha), f(a.Float("max_inflation", 1.5)), f(a.Float("min_ks_p", 0.001)))
	switch {
	case fpr > alpha*a.Float("max_inflation", 1.5) && pInfl < 0.01:
		r.Status, r.Message = sdk.Fail, "p-values are anti-conservative (false positives inflated)"
	case ks.P < a.Float("min_ks_p", 0.001):
		r.Status, r.Message = sdk.Warn, "null p-values deviate from uniform (often conservative; check shape)"
	default:
		r.Status, r.Message = sdk.Pass, "null p-values are calibrated"
	}
	return r
}

func intervalCoverage(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	if s := needTruth(ctx, a); s != nil {
		return *s
	}
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	est, se, tc := a.String("estimate", ""), a.String("se", ""), truthCol(a)
	v, err := floats(t, est, se, tc)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	level := a.Float("level", 0.95)
	z := stats.NormalQuantile(1 - (1-level)/2)
	scale := a.Float("scale", 1)
	keys := keyOf(ctx, a, t)
	r := sdk.CheckResult{}
	n, covered := 0, 0
	var zs []float64
	for i := range v[0] {
		e, s, tr := v[0][i], v[1][i], v[2][i]*scale
		if !m[i] || math.IsNaN(e) || math.IsNaN(s) || math.IsNaN(tr) || s <= 0 {
			continue
		}
		n++
		zz := (e - tr) / s
		zs = append(zs, zz)
		if math.Abs(zz) <= z {
			covered++
		} else {
			r.Total++ // not an offender list per se, but keep the worst few
			if len(r.Offenders) < 50 {
				r.Offenders = append(r.Offenders, sdk.Offender{Key: keys[i], Detail: fmt.Sprintf("truth %s outside %s ± %.2f·%s (z=%.1f)", f(tr), f(e), z, f(s), zz)})
			}
		}
	}
	if n == 0 {
		return sdk.Warnf("no rows to evaluate")
	}
	cov := float64(covered) / float64(n)
	lo, hi := stats.Wilson(covered, n, 0.95)
	minCov := a.Float("min_coverage", level-0.05)
	r.AddStat("rows", float64(n))
	r.AddStat("coverage", cov)
	r.AddStat("coverage_ci_low", lo)
	r.AddStat("coverage_ci_high", hi)
	r.AddStat("sd_standardized_error", stats.SD(zs))
	r.Plots = []sdk.Plot{{Kind: "hist", Title: "Standardized error (estimate − truth)/SE; ideal ≈ N(0,1)", XLabel: "z", YLabel: "count", X: zs}}
	r.Observed = fmt.Sprintf("coverage %s (95%% CI %s–%s, n=%d)", pct(cov), pct(lo), pct(hi), n)
	r.Expected = fmt.Sprintf("≥ %s (nominal %s)", pct(minCov), pct(level))
	if hi < minCov {
		r.Status, r.Message = sdk.Fail, "intervals under-cover the truth (miscalibrated uncertainty)"
	} else if cov < minCov {
		r.Status, r.Message = sdk.Warn, "coverage slightly below target"
	} else {
		r.Status, r.Message = sdk.Pass, "coverage near nominal"
		r.Offenders, r.Total = nil, 0
	}
	return r
}

// SwingStats summarizes differences between paired values.
type SwingStats struct {
	N, Swings, Flips int
	Spearman, KSP    float64
	MaxAbsZ          float64
}

// SwingOptions tune what counts as a swing.
type SwingOptions struct {
	Z         float64 // robust z threshold (default 6)
	MinEffect float64 // ignore sign flips with |a| < MinEffect
	// A swing must also be material: |b-a| > max(AbsTol, RelTol*|a|).
	// Defaults: RelTol 0.1, AbsTol 5% of the spread (MAD) of a.
	RelTol, AbsTol float64
}

// Swings compares paired values a (reference) and b, returning robust-z
// outliers of the difference that are also material, and sign flips (where
// sig[i] is true and |a| >= MinEffect). It is shared by the within-run
// `swing` check and cross-version comparisons.
func Swings(keys []string, a, b []float64, sig []bool, o SwingOptions, r *sdk.CheckResult, labelA, labelB string) SwingStats {
	zt, minEff := o.Z, o.MinEffect
	if zt == 0 {
		zt = 6
	}
	if o.RelTol == 0 {
		o.RelTol = 0.1
	}
	if o.AbsTol == 0 {
		spread := stats.MAD(a)
		if spread == 0 || math.IsNaN(spread) {
			spread = stats.Mean(absAll(a))
		}
		o.AbsTol = math.Max(1e-12, 0.05*spread)
	}
	var d []float64
	var idx []int
	for i := range a {
		if !math.IsNaN(a[i]) && !math.IsNaN(b[i]) {
			d = append(d, b[i]-a[i])
			idx = append(idx, i)
		}
	}
	st := SwingStats{N: len(d)}
	z := stats.RobustZ(d)
	type off struct {
		i int
		z float64
	}
	var offs []off
	hl := make([]bool, len(d))
	xs, ys := make([]float64, len(d)), make([]float64, len(d))
	for j, i := range idx {
		xs[j], ys[j] = a[i], b[i]
		big := math.Abs(z[j]) > zt && math.Abs(d[j]) > math.Max(o.AbsTol, o.RelTol*math.Abs(a[i]))
		flip := sig != nil && sig[i] && stats.Sign(a[i]) != 0 && stats.Sign(b[i]) != stats.Sign(a[i]) && math.Abs(a[i]) >= minEff
		if big {
			st.Swings++
		}
		if flip {
			st.Flips++
		}
		if big || flip {
			hl[j] = true
			offs = append(offs, off{i, z[j]})
		}
		if !math.IsInf(z[j], 0) {
			st.MaxAbsZ = math.Max(st.MaxAbsZ, math.Abs(z[j]))
		}
	}
	isFlip := func(i int) bool {
		return sig != nil && sig[i] && stats.Sign(a[i]) != 0 && stats.Sign(b[i]) != stats.Sign(a[i]) && math.Abs(a[i]) >= minEff
	}
	sort.SliceStable(offs, func(x, y int) bool {
		fx, fy := isFlip(offs[x].i), isFlip(offs[y].i)
		if fx != fy {
			return fx
		}
		return math.Abs(offs[x].z) > math.Abs(offs[y].z)
	})
	for _, o := range offs {
		kind := "swing"
		if isFlip(o.i) {
			kind = "SIGN FLIP"
		}
		r.AddOffender(keys[o.i], "%s: %s = %s → %s = %s (robust z = %.1f)", kind, labelA, f(a[o.i]), labelB, f(b[o.i]), o.z)
	}
	st.Spearman = stats.Spearman(a, b)
	st.KSP = stats.KSTwoSample(a, b).P
	r.AddStat("compared", float64(st.N))
	r.AddStat("swings", float64(st.Swings))
	r.AddStat("sign_flips", float64(st.Flips))
	r.AddStat("spearman", st.Spearman)
	r.AddStat("max_abs_robust_z", st.MaxAbsZ)
	r.AddStat("median_abs_diff", stats.Median(absAll(d)))
	r.Plots = append(r.Plots, sdk.Plot{Kind: "scatter", Title: labelB + " vs " + labelA + " (red: swings / sign flips)", XLabel: labelA, YLabel: labelB, X: xs, Y: ys, Highlight: hl, RefLine: "identity"})
	return st
}

func absAll(xs []float64) []float64 {
	out := make([]float64, len(xs))
	for i, x := range xs {
		out[i] = math.Abs(x)
	}
	return out
}

func swingColumns(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	ca, cb := a.String("a", ""), a.String("b", "")
	v, err := floats(t, ca, cb)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	for i := range m { // apply `where`
		if !m[i] {
			v[0][i], v[1][i] = math.NaN(), math.NaN()
		}
	}
	var sig []bool
	if e := a.String("significant", ""); e != "" {
		if sig, err = sdk.Filter(t, e); err != nil {
			return sdk.Errorf("%v", err)
		}
	}
	r := sdk.CheckResult{}
	st := Swings(keyOf(ctx, a, t), v[0], v[1], sig, SwingOptions{Z: a.Float("z", 6), MinEffect: a.Float("min_effect", 0),
		RelTol: a.Float("rel_tol", 0), AbsTol: a.Float("abs_tol", 0)}, &r, ca, cb)
	if st.N == 0 {
		r = sdk.Skipf("no rows with both %s and %s (column not produced by this version?)", ca, cb)
		return r
	}
	r.Observed = fmt.Sprintf("%d sign flips, %d extreme swings (|robust z| > %s) of %d rows", st.Flips, st.Swings, f(a.Float("z", 6)), st.N)
	maxFlips, maxSw := a.Int("max_flips", 0), a.Int("max_swings", -1)
	r.Expected = fmt.Sprintf("≤ %d sign flips", maxFlips)
	switch {
	case sig != nil && st.Flips > maxFlips:
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d significant rows change sign between %s and %s", st.Flips, ca, cb)
	case maxSw >= 0 && st.Swings > maxSw:
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d extreme swings between %s and %s", st.Swings, ca, cb)
	case st.Swings > 0:
		r.Status, r.Message = sdk.Pass, fmt.Sprintf("no sign flips; %d extreme swings listed for review (set max_swings to enforce a limit)", st.Swings)
	default:
		r.Status, r.Message = sdk.Pass, "no wild swings"
	}
	return r
}

func scalarCheck(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	var got float64
	var what string
	if mname := a.String("metric", ""); mname != "" {
		v, ok := ctx.Metrics[mname]
		if !ok {
			return sdk.Errorf("unknown metric %q", mname)
		}
		got, what = v, mname
	} else {
		t, err := ctx.Output(a.String("output", ""))
		if err != nil {
			return sdk.Errorf("%v", err)
		}
		col := a.String("column", "")
		v, err := t.Floats(col)
		if err != nil {
			return sdk.Errorf("%v", err)
		}
		if len(v) == 0 {
			return sdk.Failf("output %s is empty; no value for %s", t.Name, col)
		}
		got, what = v[0], col
	}
	r := sdk.CheckResult{Observed: what + " = " + f(got)}
	if a.Has("equals") || a.Has("equals_truth") {
		want := a.Float("equals", math.NaN())
		if a.Has("equals_truth") {
			v, ok := ctx.TruthScalars[a.String("equals_truth", "")]
			if !ok {
				if len(ctx.TruthScalars) == 0 {
					return sdk.Skipf("no ground truth available")
				}
				return sdk.Errorf("unknown truth scalar %q", a.String("equals_truth", ""))
			}
			want = v
		}
		tol := a.Float("abs_tol", 0) + a.Float("rel_tol", 0)*math.Abs(want)
		r.Expected = f(want)
		if tol > 0 {
			r.Expected += " ± " + f(tol)
		}
		if math.Abs(got-want) <= tol {
			r.Status, r.Message = sdk.Pass, "value matches"
		} else {
			r.Status, r.Message = sdk.Fail, fmt.Sprintf("%s is %s, expected %s", what, f(got), f(want))
		}
		return r
	}
	lo, hi := a.Float("min", math.Inf(-1)), a.Float("max", math.Inf(1))
	r.Expected = fmt.Sprintf("[%s, %s]", f(lo), f(hi))
	if got >= lo && got <= hi {
		r.Status, r.Message = sdk.Pass, "value within bounds"
	} else {
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%s = %s outside bounds", what, f(got))
	}
	return r
}

func metamorphic(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	vname := a.String("variant", "")
	vouts, ok := ctx.Related[vname]
	if !ok {
		return sdk.Errorf("variant %q did not run (see test log)", vname)
	}
	oname := a.String("output", "")
	base, err := ctx.Output(oname)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	if oname == "" {
		oname = base.Name
	}
	vt, ok := vouts[oname]
	if !ok {
		return sdk.Errorf("variant %q has no output %q", vname, oname)
	}
	key := ctx.Keys[oname]
	col := a.String("column", "")
	rel := a.String("relation", "equal")
	r := sdk.CheckResult{}
	// align rows by key (or position)
	var keys []string
	var x, y []float64
	bm, err := sdk.Filter(base, a.String("where", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	if key != "" {
		prefix := a.String("id_prefix", "")
		vi, _, err := vt.KeyIndex(key)
		if err != nil {
			return sdk.Errorf("%v", err)
		}
		bk, _ := base.Strings(key)
		missing := 0
		for i, k := range bk {
			if !bm[i] {
				continue
			}
			j, ok := vi[prefix+k]
			if !ok {
				missing++
				r.AddOffender(k, "row missing in variant %q", vname)
				continue
			}
			keys = append(keys, k)
			if col != "" {
				x = append(x, sdk.ParseFloat(base.Value(i, col)))
				y = append(y, sdk.ParseFloat(vt.Value(j, a.String("variant_column", col))))
			}
		}
		if rel == "same_set" {
			want := map[string]bool{}
			for _, k := range keys {
				want[k] = true
			}
			extra := 0
			vm, err := sdk.Filter(vt, a.String("where", ""))
			if err != nil {
				return sdk.Errorf("%v", err)
			}
			vk, _ := vt.Strings(key)
			for i, k := range vk {
				if vm[i] && !want[strings.TrimPrefix(k, prefix)] {
					extra++
					r.AddOffender(k, "selected in variant only")
				}
			}
			r.Observed = fmt.Sprintf("%d missing, %d extra", missing, extra)
			r.Expected = "identical row sets"
			if missing+extra <= a.Int("max_violations", 0) {
				r.Status, r.Message = sdk.Pass, "same rows selected"
			} else {
				r.Status, r.Message = sdk.Fail, fmt.Sprintf("row set changed under %q", vname)
			}
			return r
		}
	} else {
		if base.Len() != vt.Len() {
			return sdk.Failf("row count changed: %d vs %d in variant %q", base.Len(), vt.Len(), vname)
		}
		for i := 0; i < base.Len(); i++ {
			if bm[i] {
				keys = append(keys, fmt.Sprintf("row %d", i+1))
				x = append(x, sdk.ParseFloat(base.Value(i, col)))
				y = append(y, sdk.ParseFloat(vt.Value(i, a.String("variant_column", col))))
			}
		}
	}
	if col == "" {
		return sdk.Errorf("relation %q needs `column:`", rel)
	}
	atol, rtol := a.Float("abs_tol", 1e-6), a.Float("rel_tol", 1e-6)
	viol := 0
	hl := make([]bool, len(x))
	for i := range x {
		bad := false
		switch rel {
		case "equal":
			bad = !(math.IsNaN(x[i]) && math.IsNaN(y[i])) && !(math.Abs(x[i]-y[i]) <= atol+rtol*math.Abs(x[i]))
		case "negate":
			bad = !(math.IsNaN(x[i]) && math.IsNaN(y[i])) && !(math.Abs(x[i]+y[i]) <= atol+rtol*math.Abs(x[i]))
		case "same_sign":
			bad = stats.Sign(x[i]) != stats.Sign(y[i]) && math.Abs(x[i]) > atol
		case "correlated":
		default:
			return sdk.Errorf("unknown relation %q", rel)
		}
		if bad {
			viol++
			hl[i] = true
			r.AddOffender(keys[i], "base %s = %s, variant = %s", col, f(x[i]), f(y[i]))
		}
	}
	rho := stats.Pearson(x, y)
	r.AddStat("rows", float64(len(x)))
	r.AddStat("violations", float64(viol))
	r.AddStat("pearson", rho)
	ref := "identity"
	if rel == "negate" {
		ref = "diagonal-neg"
	}
	r.Plots = []sdk.Plot{{Kind: "scatter", Title: fmt.Sprintf("%s: base vs variant %q", col, vname), XLabel: "base", YLabel: vname, X: x, Y: y, Highlight: hl, RefLine: ref}}
	if rel == "correlated" {
		min := a.Float("min_correlation", 0.99)
		r.Observed, r.Expected = fmt.Sprintf("r = %.4f", rho), "≥ "+f(min)
		if rho >= min {
			r.Status, r.Message = sdk.Pass, "results stable under transformation"
		} else {
			r.Status, r.Message = sdk.Fail, fmt.Sprintf("results changed under %q (r=%.3f)", vname, rho)
		}
		return r
	}
	r.Observed = fmt.Sprintf("%d of %d rows violate %q", r.Total, len(x), rel)
	r.Expected = fmt.Sprintf("≤ %d violations", a.Int("max_violations", 0))
	if r.Total <= a.Int("max_violations", 0) {
		r.Status, r.Message = sdk.Pass, fmt.Sprintf("relation %q holds", rel)
	} else {
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("relation %q violated under variant %q", rel, vname)
	}
	return r
}

func exprCheck(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	t, m, err := load(ctx, a)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	cond := a.String("assert", "")
	ok, err := sdk.Filter(t, cond)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	keys := keyOf(ctx, a, t)
	r := sdk.CheckResult{Expected: cond}
	n := 0
	for i := range ok {
		if m[i] {
			n++
			if !ok[i] {
				r.AddOffender(keys[i], "violates %s", cond)
			}
		}
	}
	r.Observed = fmt.Sprintf("%d of %d rows violate (%s)", r.Total, n, pct(float64(r.Total)/math.Max(1, float64(n))))
	pass := r.Total <= a.Int("max_violations", 0)
	if a.Has("max_fraction") {
		pass = float64(r.Total) <= a.Float("max_fraction", 0)*float64(n)
		r.Expected = fmt.Sprintf("%s for ≥ %s of rows", cond, pct(1-a.Float("max_fraction", 0)))
	}
	if pass {
		r.Status, r.Message = sdk.Pass, "assertion holds"
	} else {
		r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d rows violate `%s`", r.Total, cond)
	}
	return r
}

type concord struct {
	tp, fp, fn            int
	precision, recall, f1 float64
	pLo, pHi, rLo, rHi    float64
	matched               []string
	missed, extra         []string
}

func concordance(got, want []string) concord {
	ws := map[string]bool{}
	for _, w := range want {
		ws[w] = true
	}
	gs := map[string]bool{}
	var c concord
	for _, g := range got {
		if gs[g] {
			continue
		}
		gs[g] = true
		if ws[g] {
			c.tp++
			c.matched = append(c.matched, g)
		} else {
			c.fp++
			c.extra = append(c.extra, g)
		}
	}
	for w := range ws {
		if !gs[w] {
			c.fn++
			c.missed = append(c.missed, w)
		}
	}
	sort.Strings(c.missed)
	sort.Strings(c.extra)
	c.precision = float64(c.tp) / math.Max(1, float64(c.tp+c.fp))
	c.recall = float64(c.tp) / math.Max(1, float64(c.tp+c.fn))
	if c.precision+c.recall > 0 {
		c.f1 = 2 * c.precision * c.recall / (c.precision + c.recall)
	}
	c.pLo, c.pHi = stats.Wilson(c.tp, c.tp+c.fp, 0.95)
	c.rLo, c.rHi = stats.Wilson(c.tp, c.tp+c.fn, 0.95)
	return c
}

func (c concord) report(r *sdk.CheckResult, label string, a sdk.Args) bool {
	r.AddStat(label+"tp", float64(c.tp))
	r.AddStat(label+"fp", float64(c.fp))
	r.AddStat(label+"fn", float64(c.fn))
	r.AddStat(label+"precision", c.precision)
	r.AddStat(label+"recall", c.recall)
	r.AddStat(label+"f1", c.f1)
	for _, m := range c.missed {
		r.AddOffender(m, "%smissed (false negative)", label)
	}
	for _, e := range c.extra {
		r.AddOffender(e, "%snot in truth (false positive)", label)
	}
	return c.recall >= a.Float("min_recall", 0) && c.precision >= a.Float("min_precision", 0) && c.f1 >= a.Float("min_f1", 0)
}

func keysOf(ctx *sdk.CheckContext, a sdk.Args, t *sdk.Table, where string) ([]string, error) {
	col := a.String("column", ctx.Keys[a.String("output", "")])
	if col == "" {
		return nil, fmt.Errorf("set `column:` or the output `key:`")
	}
	m, err := sdk.Filter(t, where)
	if err != nil {
		return nil, err
	}
	return t.Select(m).Strings(col)
}

func setConcordance(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	truth, tkey, err := ctx.TruthTable(a.String("truth_table", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	if truth == nil {
		return sdk.Skipf("no ground truth available")
	}
	out, err := ctx.Output(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	got, err := keysOf(ctx, a, out, a.String("where", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	tm, err := sdk.Filter(truth, a.String("truth_where", ""))
	if err != nil {
		return sdk.Errorf("truth_where: %v", err)
	}
	want, _ := truth.Select(tm).Strings(tkey)
	c := concordance(got, want)
	r := sdk.CheckResult{}
	ok := c.report(&r, "", a)
	r.Observed = fmt.Sprintf("precision %s (CI %s–%s), recall %s (CI %s–%s), F1 %.3f; TP %d FP %d FN %d",
		pct(c.precision), pct(c.pLo), pct(c.pHi), pct(c.recall), pct(c.rLo), pct(c.rHi), c.f1, c.tp, c.fp, c.fn)
	r.Expected = fmt.Sprintf("precision ≥ %s, recall ≥ %s", pct(a.Float("min_precision", 0)), pct(a.Float("min_recall", 0)))
	if ok {
		r.Status, r.Message = sdk.Pass, "reported set matches truth"
	} else {
		r.Status, r.Message = sdk.Fail, "reported set deviates from truth"
	}
	return r
}

func variantConcordance(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	truth, tkey, err := ctx.TruthTable(a.String("truth_table", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	if truth == nil {
		return sdk.Skipf("no truth variants available")
	}
	out, err := ctx.Output(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	for _, c := range []string{"id", "vtype", "gt_class"} {
		if !out.Has(c) || !truth.Has(c) {
			return sdk.Errorf("output and truth need column %q (use format: vcf)", c)
		}
	}
	typ := a.String("variant_type", "all")
	where := a.String("where", "")
	tw := ""
	if typ != "all" {
		where = strings.TrimPrefix(strings.TrimSpace(where+" and vtype == '"+typ+"'"), "and ")
		tw = "vtype == '" + typ + "'"
	}
	// no-call genotypes (0/0, ./.) are not calls
	where = strings.TrimPrefix(strings.TrimSpace(where+" and gt_class != 'hom_ref' and gt_class != 'missing'"), "and ")
	a2 := sdk.Args{"column": "id", "output": a.String("output", "")}
	got, err := keysOf(ctx, a2, out, where)
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	tm, _ := sdk.Filter(truth, tw)
	tsel := truth.Select(tm)
	want, _ := tsel.Strings(tkey)
	c := concordance(got, want)
	r := sdk.CheckResult{}
	ok := c.report(&r, "", a)
	// genotype concordance among true positives
	oi, _, _ := out.KeyIndex("id")
	ti, _, _ := tsel.KeyIndex(tkey)
	agree := 0
	for _, id := range c.matched {
		og, tg := out.Value(oi[id], "gt_class"), tsel.Value(ti[id], "gt_class")
		if og == tg {
			agree++
		} else {
			r.AddOffender(id, "genotype %s, truth %s", og, tg)
		}
	}
	gc := float64(agree) / math.Max(1, float64(len(c.matched)))
	r.AddStat("genotype_concordance", gc)
	r.Observed = fmt.Sprintf("%s: precision %s, recall %s (CI %s–%s), F1 %.3f, genotype concordance %s; TP %d FP %d FN %d",
		typ, pct(c.precision), pct(c.recall), pct(c.rLo), pct(c.rHi), c.f1, pct(gc), c.tp, c.fp, c.fn)
	r.Expected = fmt.Sprintf("precision ≥ %s, recall ≥ %s, genotypes ≥ %s", pct(a.Float("min_precision", 0)),
		pct(a.Float("min_recall", 0)), pct(a.Float("min_genotype_concordance", 0)))
	if len(want) == 0 {
		return sdk.Skipf("no truth variants of type %s", typ)
	}
	if ok && gc >= a.Float("min_genotype_concordance", 0) {
		r.Status, r.Message = sdk.Pass, "calls match the planted variants"
	} else {
		r.Status, r.Message = sdk.Fail, "calls deviate from the planted variants"
	}
	return r
}

type ival struct {
	id         string
	start, end float64
}

func intervalsOf(t *sdk.Table, label string) (map[string][]ival, int, error) {
	for _, c := range []string{"chrom", "start", "end"} {
		if !t.Has(c) {
			return nil, 0, fmt.Errorf("%s needs column %q (use format: bed or name the columns)", label, c)
		}
	}
	m := map[string][]ival{}
	for i := 0; i < t.Len(); i++ {
		id := t.Value(i, "id")
		if id == "" {
			id = fmt.Sprintf("%s:%s-%s", t.Value(i, "chrom"), t.Value(i, "start"), t.Value(i, "end"))
		}
		c := t.Value(i, "chrom")
		m[c] = append(m[c], ival{id, sdk.ParseFloat(t.Value(i, "start")), sdk.ParseFloat(t.Value(i, "end"))})
	}
	for _, v := range m {
		sort.Slice(v, func(i, j int) bool { return v[i].start < v[j].start })
	}
	return m, t.Len(), nil
}

func intervalOverlap(ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	truth, _, err := ctx.TruthTable(a.String("truth_table", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	if truth == nil {
		return sdk.Skipf("no truth intervals available")
	}
	out, err := ctx.Output(a.String("output", ""))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	m, err := sdk.Filter(out, a.String("where", ""))
	if err != nil {
		return sdk.Errorf("where: %v", err)
	}
	tm, err := sdk.Filter(truth, a.String("truth_where", ""))
	if err != nil {
		return sdk.Errorf("truth_where: %v", err)
	}
	calls, nCalls, err := intervalsOf(out.Select(m), "output")
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	want, nWant, err := intervalsOf(truth.Select(tm), "truth table")
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	minOv, slop := a.Float("min_overlap", 1), a.Float("slop", 0)
	hitTruth := map[string]bool{}
	var c concord
	for chrom, cs := range calls {
		ts := want[chrom]
		for _, x := range cs {
			hit := false
			for _, t := range ts { // truth sets are small; linear scan is fine
				if math.Min(x.end, t.end+slop)-math.Max(x.start, t.start-slop) >= minOv {
					hit = true
					hitTruth[t.id] = true
				}
			}
			if hit {
				c.tp++
			} else {
				c.fp++
				c.extra = append(c.extra, x.id)
			}
		}
	}
	for _, ts := range want {
		for _, t := range ts {
			if !hitTruth[t.id] {
				c.fn++
				c.missed = append(c.missed, t.id)
			}
		}
	}
	sort.Strings(c.missed)
	sort.Strings(c.extra)
	c.precision = float64(c.tp) / math.Max(1, float64(nCalls))
	c.recall = float64(len(hitTruth)) / math.Max(1, float64(nWant))
	if c.precision+c.recall > 0 {
		c.f1 = 2 * c.precision * c.recall / (c.precision + c.recall)
	}
	c.pLo, c.pHi = stats.Wilson(c.tp, nCalls, 0.95)
	c.rLo, c.rHi = stats.Wilson(len(hitTruth), nWant, 0.95)
	r := sdk.CheckResult{}
	ok := c.report(&r, "", a)
	r.Observed = fmt.Sprintf("%d calls; precision %s (CI %s–%s), recall %s (CI %s–%s) of %d truth intervals, F1 %.3f",
		nCalls, pct(c.precision), pct(c.pLo), pct(c.pHi), pct(c.recall), pct(c.rLo), pct(c.rHi), nWant, c.f1)
	r.Expected = fmt.Sprintf("precision ≥ %s, recall ≥ %s", pct(a.Float("min_precision", 0)), pct(a.Float("min_recall", 0)))
	if ok {
		r.Status, r.Message = sdk.Pass, "called intervals match truth"
	} else {
		r.Status, r.Message = sdk.Fail, "called intervals deviate from truth"
	}
	return r
}
