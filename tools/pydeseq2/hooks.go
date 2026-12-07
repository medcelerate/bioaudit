// Package pydeseq2 adds a custom check for the PyDESeq2 audit.
//
// It is an example of extending bioaudit in Go: the check tests the
// *mechanism* of the Cook's/lfcShrink bug, not just its symptom. If
// shrinkage reverses the sign of significant genes because it refits on raw
// counts while dispersions come from outlier-replaced counts, the reversals
// should be concentrated in genes that carried an outlier.
package pydeseq2

import (
	"fmt"
	"math"

	"github.com/medcelerate/bioaudit/pkg/sdk"
)

func init() {
	sdk.RegisterCheck("pydeseq2.flip_enrichment",
		"Sign reversals between MLE and shrunken LFC must not be concentrated in genes with outliers (one-sided Fisher exact test).",
		flipEnrichment,
		sdk.ParamDoc{Name: "output", Default: "results"},
		sdk.ParamDoc{Name: "significant", Default: "padj < 0.05"},
		sdk.ParamDoc{Name: "outlier", Default: "truth.spiked == 1", Doc: "rows that carry an outlier"},
		sdk.ParamDoc{Name: "alpha", Default: "0.01"},
	)
}

func flipEnrichment(ctx *sdk.CheckContext, args sdk.Args) sdk.CheckResult {
	if ctx.Truth == nil && args.String("outlier", "truth.spiked == 1") == "truth.spiked == 1" {
		return sdk.Skipf("needs ground truth (which genes carry outliers); use outlier: \"replaced == 1\" for user data")
	}
	t, err := ctx.WithTruth(args.String("output", "results"))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	sig, err := sdk.Filter(t, args.String("significant", "padj < 0.05"))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	outl, err := sdk.Filter(t, args.String("outlier", "truth.spiked == 1"))
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	mle, err := t.Floats("log2FoldChange")
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	shr, err := t.Floats("log2FoldChange_shrunk")
	if err != nil {
		return sdk.Errorf("%v", err)
	}
	genes, _ := t.Strings("gene")

	// 2x2 table among significant genes: outlier yes/no x flipped yes/no
	var a, b, c, d int // a: outlier&flip, b: outlier&ok, c: clean&flip, d: clean&ok
	res := sdk.CheckResult{}
	for i := range sig {
		if !sig[i] || math.IsNaN(mle[i]) || math.IsNaN(shr[i]) || mle[i] == 0 {
			continue
		}
		flip := math.Signbit(mle[i]) != math.Signbit(shr[i]) && shr[i] != 0
		switch {
		case outl[i] && flip:
			a++
			res.AddOffender(genes[i], "outlier gene: MLE %.3f → shrunk %.3f", mle[i], shr[i])
		case outl[i]:
			b++
		case flip:
			c++
			res.AddOffender(genes[i], "clean gene: MLE %.3f → shrunk %.3f", mle[i], shr[i])
		default:
			d++
		}
	}
	p := fisherGreater(a, b, c, d)
	res.AddStat("flips_in_outlier_genes", float64(a))
	res.AddStat("outlier_genes_significant", float64(a+b))
	res.AddStat("flips_in_clean_genes", float64(c))
	res.AddStat("clean_genes_significant", float64(c+d))
	res.AddStat("fisher_p", p)
	res.Observed = fmt.Sprintf("flips: %d/%d outlier genes vs %d/%d clean genes (Fisher p = %.2g)", a, a+b, c, c+d, p)
	res.Expected = "no sign reversals; none enriched in outlier genes"
	switch {
	case a+c == 0:
		res.Status, res.Message = sdk.Pass, "shrinkage never reversed a significant sign"
		res.Offenders, res.Total = nil, 0
	case p < args.Float("alpha", 0.01):
		res.Status, res.Message = sdk.Fail, "sign reversals are concentrated in genes with outliers: shrinkage and testing see different counts"
	default:
		res.Status, res.Message = sdk.Warn, "sign reversals occur but are not specific to outlier genes"
	}
	return res
}

// fisherGreater is the one-sided Fisher exact test P(X >= a) for the 2x2
// table [[a, b], [c, d]] (hypergeometric upper tail).
func fisherGreater(a, b, c, d int) float64 {
	n := a + b + c + d
	r1, c1 := a+b, a+c
	lf := func(k int) float64 { v, _ := math.Lgamma(float64(k + 1)); return v }
	logp := func(x int) float64 {
		return lf(r1) + lf(n-r1) + lf(c1) + lf(n-c1) - lf(n) - lf(x) - lf(r1-x) - lf(c1-x) - lf(n-r1-c1+x)
	}
	p := 0.0
	for x := a; x <= min(r1, c1); x++ {
		if n-r1-c1+x < 0 {
			continue
		}
		p += math.Exp(logp(x))
	}
	return math.Min(1, p)
}
