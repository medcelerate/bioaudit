// Package swing compares a tool's outputs between two versions on the same
// input and flags "wild swings": rows whose values move far more than the
// typical version-to-version change (robust z-scores of the differences),
// sign reversals of significant results, distribution shifts (two-sample
// KS) and rows that appear or disappear.
package swing

import (
	"fmt"
	"math"

	"github.com/medcelerate/bioaudit/internal/checks"
	"github.com/medcelerate/bioaudit/internal/spec"
	"github.com/medcelerate/bioaudit/pkg/sdk"
)

// Compare returns one check result per compared numeric column.
func Compare(output string, cur, base *sdk.Table, key string, sp *spec.SwingSpec, curV, baseV string) []sdk.CheckResult {
	if sp != nil && sp.Disabled {
		return nil
	}
	if sp == nil {
		sp = &spec.SwingSpec{}
	}
	z := sp.Z
	if z == 0 {
		z = 6
	}
	id := "version_swing:" + output
	if key == "" || !cur.Has(key) || !base.Has(key) {
		r := sdk.Skipf("output %q has no key column; set `key:` to compare versions row by row", output)
		r.ID, r.Type = id, "version_swing"
		return []sdk.CheckResult{r}
	}
	j, unmatched, err := cur.Join(key, base, key, "base.")
	if err != nil {
		r := sdk.Errorf("%v", err)
		r.ID, r.Type = id, "version_swing"
		return []sdk.CheckResult{r}
	}
	baseIdx, _, _ := base.KeyIndex(key)
	curIdx, _, _ := cur.KeyIndex(key)
	removed := 0
	for k := range baseIdx {
		if _, ok := curIdx[k]; !ok {
			removed++
		}
	}
	mask, err := sdk.Filter(j, sp.Where)
	if err != nil {
		r := sdk.Errorf("%v", err)
		r.ID, r.Type = id, "version_swing"
		return []sdk.CheckResult{r}
	}
	var sig, sigNow []bool
	if sp.Significant != "" {
		sigNow, _ = sdk.Filter(j, sp.Significant)
		// evaluate significance on the *baseline* values: a result that was
		// significant before must not reverse
		bt := sdk.NewTable("base", base.Columns...)
		bt.Rows = make([][]string, j.Len())
		keys, _ := j.Strings(key)
		for i, k := range keys {
			if bi, ok := baseIdx[k]; ok {
				bt.Rows[i] = base.Rows[bi]
			} else {
				bt.Rows[i] = make([]string, len(base.Columns))
			}
		}
		if sig, err = sdk.Filter(bt, sp.Significant); err != nil {
			sig = nil
		}
	}
	cols := sp.Columns
	if len(cols) == 0 {
		cols = numericColumns(cur, base, key)
	}
	keys, _ := j.Strings(key)
	var out []sdk.CheckResult
	for _, c := range cols {
		if !cur.Has(c) || !base.Has(c) {
			continue
		}
		a, _ := j.Floats("base." + c)
		b, _ := j.Floats(c)
		for i := range mask {
			if !mask[i] {
				a[i], b[i] = math.NaN(), math.NaN()
			}
		}
		r := sdk.CheckResult{ID: id + "." + c, Type: "version_swing",
			Description: fmt.Sprintf("%s.%s: %s vs baseline %s", output, c, curV, baseV)}
		st := checks.Swings(keys, a, b, sig, checks.SwingOptions{Z: z, MinEffect: sp.MinEffect, RelTol: sp.RelTol, AbsTol: sp.AbsTol}, &r, baseV, curV)
		identical := true
		for i := range a {
			if !(math.IsNaN(a[i]) && math.IsNaN(b[i])) && a[i] != b[i] {
				identical = false
				break
			}
		}
		// significance calls that changed between versions (once per output)
		callChanges := 0
		if c == cols[0] && sig != nil && sigNow != nil {
			for i := range sig {
				if mask[i] && sig[i] != sigNow[i] {
					callChanges++
					dir := "gained"
					if sig[i] {
						dir = "lost"
					}
					r.AddOffender(keys[i], "significance %s (%s → %s)", dir, baseV, curV)
				}
			}
			r.AddStat("significance_changes", float64(callChanges))
		}
		r.AddStat("rows_added", float64(unmatched))
		r.AddStat("rows_removed", float64(removed))
		r.Observed = fmt.Sprintf("%d sign flips, %d material swings (|z|>%s), %d calls changed, Spearman %.4f, KS p=%s, +%d/−%d rows",
			st.Flips, st.Swings, sdk.FormatFloat(z), callChanges, st.Spearman, sdk.FormatFloat(st.KSP), unmatched, removed)
		r.Expected = "no sign flips of significant rows; no extreme swings"
		switch {
		case identical && unmatched == 0 && removed == 0:
			r.Status, r.Message = sdk.Pass, "identical to "+baseV
			r.Plots = nil
		case st.Flips > 0:
			r.Status, r.Message = sdk.Fail, fmt.Sprintf("%d significant rows reversed sign since %s", st.Flips, baseV)
		case st.Swings > 0 || callChanges > 0 || unmatched+removed > 0 || (!math.IsNaN(st.KSP) && st.KSP < 1e-3):
			r.Status, r.Message = sdk.Warn, fmt.Sprintf("results changed since %s: %d material swings, %d significance calls changed", baseV, st.Swings, callChanges)
		default:
			r.Status, r.Message = sdk.Pass, fmt.Sprintf("small, consistent changes since %s", baseV)
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		r := sdk.Skipf("no common numeric columns to compare")
		r.ID, r.Type = id, "version_swing"
		out = append(out, r)
	}
	return out
}

func numericColumns(a, b *sdk.Table, key string) []string {
	var out []string
	for _, c := range a.Columns {
		if c == key || !b.Has(c) {
			continue
		}
		v, _ := a.Floats(c)
		num, n := 0, 0
		for _, x := range v {
			n++
			if !math.IsNaN(x) {
				num++
			}
			if n > 200 {
				break
			}
		}
		if num > 0 && float64(num) >= 0.5*float64(n) {
			out = append(out, c)
		}
	}
	return out
}
