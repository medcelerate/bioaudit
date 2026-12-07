package report

import (
	"fmt"
	"html/template"
	"math"
	"sort"
	"strings"

	"github.com/medcelerate/bioaudit/pkg/sdk"
	"github.com/medcelerate/bioaudit/pkg/stats"
)

const (
	plotW, plotH           = 520.0, 300.0
	padL, padR, padT, padB = 58.0, 14.0, 26.0, 42.0
	colorPoint             = "#3b6ea5"
	colorHighlight         = "#d1342f"
	colorRef               = "#8a8f98"
	colorBar               = "#5b8fc7"
)

func esc(s string) string { return template.HTMLEscapeString(s) }

type axis struct{ lo, hi float64 }

func (a axis) scale(v, from, to float64) float64 {
	if a.hi == a.lo {
		return (from + to) / 2
	}
	return from + (v-a.lo)/(a.hi-a.lo)*(to-from)
}

func niceRange(xs []float64) axis {
	c := stats.Clean(xs)
	if len(c) == 0 {
		return axis{0, 1}
	}
	// robust limits: clip extreme tails so one outlier does not squash the plot
	lo, hi := stats.Quantile(c, 0), stats.Quantile(c, 1)
	if len(c) > 200 {
		qlo, qhi := stats.Quantile(c, 0.002), stats.Quantile(c, 0.998)
		span := qhi - qlo
		lo, hi = math.Max(lo, qlo-0.5*span), math.Min(hi, qhi+0.5*span)
	}
	if lo == hi {
		lo, hi = lo-1, hi+1
	}
	pad := (hi - lo) * 0.04
	return axis{lo - pad, hi + pad}
}

func ticks(a axis, n int) []float64 {
	span := a.hi - a.lo
	step := math.Pow(10, math.Floor(math.Log10(span/float64(n))))
	for _, m := range []float64{1, 2, 5, 10} {
		if span/(step*m) <= float64(n) {
			step *= m
			break
		}
	}
	var out []float64
	for v := math.Ceil(a.lo/step) * step; v <= a.hi+1e-12; v += step {
		out = append(out, v)
	}
	return out
}

func tickLabel(v float64) string {
	if math.Abs(v) < 1e-12 {
		return "0"
	}
	if math.Abs(v) >= 1e5 || math.Abs(v) < 1e-3 {
		return fmt.Sprintf("%.0e", v)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", v), "0"), ".")
}

func frame(b *strings.Builder, title, xl, yl string, ax, ay axis) {
	fmt.Fprintf(b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" class="plot" role="img" aria-label="%s">`, plotW, plotH, esc(title))
	fmt.Fprintf(b, `<text x="%.0f" y="16" class="pt">%s</text>`, padL, esc(title))
	x0, x1, y0, y1 := padL, plotW-padR, plotH-padB, padT
	for _, t := range ticks(ax, 6) {
		x := ax.scale(t, x0, x1)
		fmt.Fprintf(b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" class="grid"/><text x="%.1f" y="%.1f" class="tk" text-anchor="middle">%s</text>`, x, y0, x, y1, x, y0+14, tickLabel(t))
	}
	for _, t := range ticks(ay, 5) {
		y := ay.scale(t, y0, y1)
		fmt.Fprintf(b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" class="grid"/><text x="%.1f" y="%.1f" class="tk" text-anchor="end">%s</text>`, x0, y, x1, y, x0-5, y+3, tickLabel(t))
	}
	fmt.Fprintf(b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" class="box"/>`, x0, y1, x1-x0, y0-y1)
	fmt.Fprintf(b, `<text x="%.1f" y="%.1f" class="al" text-anchor="middle">%s</text>`, (x0+x1)/2, plotH-6, esc(xl))
	fmt.Fprintf(b, `<text transform="translate(13,%.1f) rotate(-90)" class="al" text-anchor="middle">%s</text>`, (y0+y1)/2, esc(yl))
}

// Scatter renders a scatter plot with highlighted points and a reference line.
func Scatter(p sdk.Plot) template.HTML {
	x, y := p.X, p.Y
	n := min(len(x), len(y))
	idx := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if !math.IsNaN(x[i]) && !math.IsNaN(y[i]) && !math.IsInf(x[i], 0) && !math.IsInf(y[i], 0) {
			idx = append(idx, i)
		}
	}
	hl := func(i int) bool { return i < len(p.Highlight) && p.Highlight[i] }
	// downsample non-highlighted points deterministically
	const maxPts = 2500
	if len(idx) > maxPts {
		var keep []int
		step := float64(len(idx)) / maxPts
		for k := 0.0; int(k) < len(idx); k += step {
			keep = append(keep, idx[int(k)])
		}
		for _, i := range idx {
			if hl(i) {
				keep = append(keep, i)
			}
		}
		idx = keep
	}
	xs, ys := make([]float64, len(idx)), make([]float64, len(idx))
	for k, i := range idx {
		xs[k], ys[k] = x[i], y[i]
	}
	ax, ay := niceRange(xs), niceRange(ys)
	if p.RefLine == "identity" || p.RefLine == "diagonal-neg" {
		lo := math.Min(ax.lo, ay.lo)
		hi := math.Max(ax.hi, ay.hi)
		if p.RefLine == "identity" {
			ax, ay = axis{lo, hi}, axis{lo, hi}
		}
	}
	var b strings.Builder
	frame(&b, p.Title, p.XLabel, p.YLabel, ax, ay)
	x0, x1, y0, y1 := padL, plotW-padR, plotH-padB, padT
	clip := func(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }
	switch p.RefLine {
	case "identity":
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" class="ref"/>`, ax.scale(ax.lo, x0, x1), ay.scale(ax.lo, y0, y1), ax.scale(ax.hi, x0, x1), ay.scale(ax.hi, y0, y1))
	case "diagonal-neg":
		lo, hi := math.Max(ax.lo, -ay.hi), math.Min(ax.hi, -ay.lo)
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" class="ref"/>`, ax.scale(lo, x0, x1), ay.scale(-lo, y0, y1), ax.scale(hi, x0, x1), ay.scale(-hi, y0, y1))
	case "zero":
		if ax.lo < 0 && ax.hi > 0 {
			xz := ax.scale(0, x0, x1)
			fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" class="ref"/>`, xz, y0, xz, y1)
		}
		if ay.lo < 0 && ay.hi > 0 {
			yz := ay.scale(0, y0, y1)
			fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" class="ref"/>`, x0, yz, x1, yz)
		}
	}
	// normal points first, highlighted on top
	for pass := 0; pass < 2; pass++ {
		for k, i := range idx {
			h := hl(i)
			if (pass == 0) == h {
				continue
			}
			cx := clip(ax.scale(xs[k], x0, x1), x0, x1)
			cy := clip(ay.scale(ys[k], y0, y1), y1, y0)
			if h {
				fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="2.8" fill="%s" fill-opacity="0.9"/>`, cx, cy, colorHighlight)
			} else {
				fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="1.7" fill="%s" fill-opacity="0.45"/>`, cx, cy, colorPoint)
			}
		}
	}
	nh := 0
	for _, i := range idx {
		if hl(i) {
			nh++
		}
	}
	if nh > 0 {
		fmt.Fprintf(&b, `<text x="%.0f" y="16" class="tk" text-anchor="end" fill="%s">● %d flagged</text>`, plotW-padR, colorHighlight, nh)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// Hist renders a histogram of p.X.
func Hist(p sdk.Plot) template.HTML {
	c := stats.Clean(p.X)
	r := niceRange(c)
	clipped := make([]float64, len(c))
	for i, v := range c {
		clipped[i] = math.Max(r.lo, math.Min(r.hi, v))
	}
	edges, counts := stats.Histogram(clipped, 30, r.lo, r.hi)
	maxc := 1
	for _, k := range counts {
		maxc = max(maxc, k)
	}
	ax, ay := axis{r.lo, r.hi}, axis{0, float64(maxc) * 1.08}
	var b strings.Builder
	frame(&b, p.Title, p.XLabel, p.YLabel, ax, ay)
	x0, x1, y0, y1 := padL, plotW-padR, plotH-padB, padT
	for i, k := range counts {
		xa, xb := ax.scale(edges[i], x0, x1), ax.scale(edges[i+1], x0, x1)
		yt := ay.scale(float64(k), y0, y1)
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="%s"/>`, xa+0.5, yt, math.Max(0.5, xb-xa-1), y0-yt, colorBar)
	}
	if p.VLine != nil && *p.VLine >= ax.lo && *p.VLine <= ax.hi {
		xv := ax.scale(*p.VLine, x0, x1)
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-dasharray="4 3"/>`, xv, y0, xv, y1, colorHighlight)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// Trend renders a metric across versions.
func Trend(title string, versions []string, values map[string]float64, swings map[string]string) template.HTML {
	var vs []string
	var ys []float64
	for _, v := range versions {
		if y, ok := values[v]; ok && !math.IsNaN(y) {
			vs = append(vs, v)
			ys = append(ys, y)
		}
	}
	if len(vs) == 0 {
		return ""
	}
	ax := axis{-0.5, float64(len(vs)) - 0.5}
	ay := niceRange(ys)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" class="plot small" role="img" aria-label="%s">`, plotW, 200.0, esc(title))
	h := 200.0
	x0, x1, y0, y1 := padL, plotW-padR, h-padB, padT
	fmt.Fprintf(&b, `<text x="%.0f" y="16" class="pt">%s</text>`, padL, esc(title))
	for _, t := range ticks(ay, 4) {
		y := ay.scale(t, y0, y1)
		fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" class="grid"/><text x="%.1f" y="%.1f" class="tk" text-anchor="end">%s</text>`, x0, y, x1, y, x0-5, y+3, tickLabel(t))
	}
	var pts []string
	for i, y := range ys {
		pts = append(pts, fmt.Sprintf("%.1f,%.1f", ax.scale(float64(i), x0, x1), ay.scale(y, y0, y1)))
	}
	fmt.Fprintf(&b, `<polyline points="%s" fill="none" stroke="%s" stroke-width="1.6"/>`, strings.Join(pts, " "), colorPoint)
	for i, y := range ys {
		cx, cy := ax.scale(float64(i), x0, x1), ay.scale(y, y0, y1)
		col := colorPoint
		if _, s := swings[vs[i]]; s {
			col = colorHighlight
		}
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="3.5" fill="%s"/>`, cx, cy, col)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" class="tk" text-anchor="middle">%s</text>`, cx, y0+14, esc(vs[i]))
	}
	fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" class="box"/>`, x0, y1, x1-x0, y0-y1)
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// RenderPlot dispatches on plot kind.
func RenderPlot(p sdk.Plot) template.HTML {
	switch p.Kind {
	case "hist":
		return Hist(p)
	case "scatter":
		return Scatter(p)
	}
	return ""
}

// sortedKeys returns map keys sorted.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
