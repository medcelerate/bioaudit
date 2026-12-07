package checks

import (
	"fmt"
	"math"
	"testing"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

// fixture: 200 genes, truth lfc, estimate = truth + noise, se = 0.3;
// genes 0..9 have their estimate sign flipped and are "significant".
func fixture(flip bool) *sdk.CheckContext {
	r := stats.NewRNG(1)
	out := sdk.NewTable("results", "gene", "lfc", "se", "padj", "pvalue")
	truth := sdk.NewTable("truth", "gene", "true_log2fc", "is_null")
	for i := 0; i < 200; i++ {
		g := fmt.Sprintf("g%03d", i)
		tl := 0.0
		null := "1"
		if i < 60 {
			tl = 1 + r.Float64()*2
			if i%2 == 1 {
				tl = -tl
			}
			null = "0"
		}
		est := tl + r.Normal(0, 0.3)
		if flip && i < 10 {
			est = -est
		}
		padj, p := 0.5, r.Float64()
		if i < 60 {
			padj, p = 0.001, 1e-5
		}
		out.AddRow(g, sdk.FormatFloat(est), "0.3", sdk.FormatFloat(padj), sdk.FormatFloat(p))
		truth.AddRow(g, sdk.FormatFloat(tl), null)
	}
	return &sdk.CheckContext{Outputs: map[string]*sdk.Table{"results": out}, Keys: map[string]string{"results": "gene"},
		Truth: truth, TruthKey: "gene", TruthScalars: map[string]float64{"n": 200}}
}

func run(name string, ctx *sdk.CheckContext, a sdk.Args) sdk.CheckResult {
	c, ok := sdk.LookupCheck(name)
	if !ok {
		panic(name)
	}
	return c.Fn(ctx, a)
}

func TestSignAgreement(t *testing.T) {
	a := sdk.Args{"output": "results", "column": "lfc", "truth": "true_log2fc", "where": "padj < 0.05", "min_effect": 0.5}
	if r := run("sign_agreement", fixture(false), a); r.Status != sdk.Pass {
		t.Fatalf("clean: %s %s", r.Status, r.Observed)
	}
	r := run("sign_agreement", fixture(true), a)
	if r.Status != sdk.Fail || r.Total != 10 {
		t.Fatalf("flipped: %s %s", r.Status, r.Observed)
	}
}

func TestCoverageAndFDR(t *testing.T) {
	cov := sdk.Args{"output": "results", "estimate": "lfc", "se": "se", "truth": "true_log2fc"}
	if r := run("interval_coverage", fixture(false), cov); r.Status != sdk.Pass {
		t.Fatalf("coverage clean: %s %s", r.Status, r.Observed)
	}
	if r := run("interval_coverage", fixture(true), sdk.Args{"output": "results", "estimate": "lfc", "se": "se", "truth": "true_log2fc", "where": "padj < 0.05"}); r.Status != sdk.Fail {
		t.Fatalf("coverage flipped: %s %s", r.Status, r.Observed)
	}
	if r := run("fdr", fixture(false), sdk.Args{"output": "results"}); r.Status != sdk.Pass {
		t.Fatalf("fdr: %s %s", r.Status, r.Observed)
	}
	if r := run("pvalue_calibration", fixture(false), sdk.Args{"output": "results"}); r.Status != sdk.Pass {
		t.Fatalf("calibration: %s %s", r.Status, r.Observed)
	}
}

func TestSwingsMateriality(t *testing.T) {
	n := 500
	a, b := make([]float64, n), make([]float64, n)
	keys := make([]string, n)
	sig := make([]bool, n)
	for i := range a {
		a[i] = math.Sin(float64(i)) * 2
		b[i] = a[i]
		keys[i] = fmt.Sprint(i)
		sig[i] = math.Abs(a[i]) > 1
	}
	b[3] += 1e-6 // immaterial numeric noise: must not count
	var r sdk.CheckResult
	st := Swings(keys, a, b, sig, SwingOptions{}, &r, "a", "b")
	if st.Swings != 0 || st.Flips != 0 {
		t.Fatalf("noise counted as swing: %+v", st)
	}
	for i := range a { // material swing on a non-significant row
		if !sig[i] && i > 3 {
			b[i] = a[i] + 5*math.Copysign(1, a[i])
			break
		}
	}
	for i := range a {
		if sig[i] {
			b[i] = -a[i] // flip one significant row
			break
		}
	}
	r = sdk.CheckResult{}
	st = Swings(keys, a, b, sig, SwingOptions{}, &r, "a", "b")
	if st.Swings < 1 || st.Flips != 1 || r.Offenders[0].Detail[:9] != "SIGN FLIP" {
		t.Fatalf("expected a swing and a sign flip listed first: %+v %+v", st, r.Offenders)
	}
}

func TestExpressionAndIDs(t *testing.T) {
	ctx := fixture(false)
	if r := run("expression", ctx, sdk.Args{"output": "results", "assert": "se > 0"}); r.Status != sdk.Pass {
		t.Fatal(r.Message)
	}
	if r := run("ids_preserved", ctx, sdk.Args{"output": "results"}); r.Status != sdk.Pass {
		t.Fatal(r.Message)
	}
	ctx.Outputs["results"].Rows[0][0] = "2-Sep"
	r := run("ids_preserved", ctx, sdk.Args{"output": "results"})
	if r.Status != sdk.Fail || r.Offenders[0].Detail != "looks like a spreadsheet-mangled gene name (date/number)" {
		t.Fatalf("mangled id not detected: %+v", r)
	}
}
