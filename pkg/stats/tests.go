package stats

import (
	"math"
	"sort"
)

// NormalCDF is the standard normal cumulative distribution function.
func NormalCDF(x float64) float64 { return 0.5 * math.Erfc(-x/math.Sqrt2) }

// NormalQuantile is the inverse of NormalCDF (Acklam's algorithm, refined
// with one Halley step; |error| < 1e-12).
func NormalQuantile(p float64) float64 {
	if p <= 0 {
		return math.Inf(-1)
	}
	if p >= 1 {
		return math.Inf(1)
	}
	a := []float64{-3.969683028665376e+01, 2.209460984245205e+02, -2.759285104469687e+02, 1.383577518672690e+02, -3.066479806614716e+01, 2.506628277459239e+00}
	b := []float64{-5.447609879822406e+01, 1.615858368580409e+02, -1.556989798598866e+02, 6.680131188771972e+01, -1.328068155288572e+01}
	c := []float64{-7.784894002430293e-03, -3.223964580411365e-01, -2.400758277161838e+00, -2.549732539343734e+00, 4.374664141464968e+00, 2.938163982698783e+00}
	d := []float64{7.784695709041462e-03, 3.224671290700398e-01, 2.445134137142996e+00, 3.754408661907416e+00}
	const plow = 0.02425
	var x float64
	switch {
	case p < plow:
		q := math.Sqrt(-2 * math.Log(p))
		x = (((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) / ((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1)
	case p <= 1-plow:
		q := p - 0.5
		r := q * q
		x = (((((a[0]*r+a[1])*r+a[2])*r+a[3])*r+a[4])*r + a[5]) * q / (((((b[0]*r+b[1])*r+b[2])*r+b[3])*r+b[4])*r + 1)
	default:
		q := math.Sqrt(-2 * math.Log(1-p))
		x = -(((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) / ((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1)
	}
	e := NormalCDF(x) - p
	u := e * math.Sqrt(2*math.Pi) * math.Exp(x*x/2)
	return x - u/(1+x*u/2)
}

// KSResult is the outcome of a Kolmogorov-Smirnov test.
type KSResult struct {
	D float64 // maximum CDF distance
	P float64 // asymptotic p-value
	N int     // effective sample size
}

// ksPValue is the asymptotic Kolmogorov distribution tail with the Stephens
// small-sample correction.
func ksPValue(d float64, ne float64) float64 {
	if ne <= 0 {
		return math.NaN()
	}
	sq := math.Sqrt(ne)
	lambda := (sq + 0.12 + 0.11/sq) * d
	if lambda < 1e-3 {
		return 1
	}
	s := 0.0
	for k := 1; k <= 100; k++ {
		term := 2 * math.Pow(-1, float64(k-1)) * math.Exp(-2*float64(k*k)*lambda*lambda)
		s += term
		if math.Abs(term) < 1e-12 {
			break
		}
	}
	return math.Max(0, math.Min(1, s))
}

// KSUniform tests whether values (e.g. p-values of true-null features) are
// Uniform(0,1). A small p-value means the p-values are miscalibrated.
func KSUniform(xs []float64) KSResult {
	c := Clean(xs)
	sort.Float64s(c)
	n := float64(len(c))
	if n == 0 {
		return KSResult{D: math.NaN(), P: math.NaN()}
	}
	d := 0.0
	for i, x := range c {
		x = math.Max(0, math.Min(1, x))
		d = math.Max(d, math.Max(float64(i+1)/n-x, x-float64(i)/n))
	}
	return KSResult{D: d, P: ksPValue(d, n), N: len(c)}
}

// KSTwoSample tests whether two samples come from the same distribution;
// used to detect distribution shifts between tool versions.
func KSTwoSample(xs, ys []float64) KSResult {
	a, b := Clean(xs), Clean(ys)
	sort.Float64s(a)
	sort.Float64s(b)
	na, nb := float64(len(a)), float64(len(b))
	if na == 0 || nb == 0 {
		return KSResult{D: math.NaN(), P: math.NaN()}
	}
	i, j, d := 0, 0, 0.0
	for i < len(a) && j < len(b) {
		x := math.Min(a[i], b[j])
		for i < len(a) && a[i] <= x {
			i++
		}
		for j < len(b) && b[j] <= x {
			j++
		}
		d = math.Max(d, math.Abs(float64(i)/na-float64(j)/nb))
	}
	ne := na * nb / (na + nb)
	return KSResult{D: d, P: ksPValue(d, ne), N: int(ne)}
}

// Wilson returns the Wilson score interval for k successes in n trials at
// the given confidence level (e.g. 0.95).
func Wilson(k, n int, level float64) (lo, hi float64) {
	if n == 0 {
		return 0, 1
	}
	z := NormalQuantile(1 - (1-level)/2)
	p := float64(k) / float64(n)
	nn := float64(n)
	den := 1 + z*z/nn
	center := (p + z*z/(2*nn)) / den
	half := z * math.Sqrt(p*(1-p)/nn+z*z/(4*nn*nn)) / den
	return math.Max(0, center-half), math.Min(1, center+half)
}

// BinomialTail returns P(X >= k) for X ~ Binomial(n, p).
func BinomialTail(k, n int, p float64) float64 {
	if k <= 0 {
		return 1
	}
	if k > n {
		return 0
	}
	s := 0.0
	for i := k; i <= n; i++ {
		s += math.Exp(lchoose(n, i) + float64(i)*math.Log(p) + float64(n-i)*math.Log1p(-p))
	}
	return math.Min(1, s)
}

// BinomialLowerTail returns P(X <= k).
func BinomialLowerTail(k, n int, p float64) float64 {
	if k >= n {
		return 1
	}
	return 1 - BinomialTail(k+1, n, p)
}

func lchoose(n, k int) float64 {
	a, _ := math.Lgamma(float64(n + 1))
	b, _ := math.Lgamma(float64(k + 1))
	c, _ := math.Lgamma(float64(n - k + 1))
	return a - b - c
}

// BH applies the Benjamini-Hochberg procedure, returning adjusted p-values
// (NaN inputs stay NaN and are not counted).
func BH(ps []float64) []float64 {
	type iv struct {
		i int
		p float64
	}
	var v []iv
	for i, p := range ps {
		if isFinite(p) {
			v = append(v, iv{i, p})
		}
	}
	sort.Slice(v, func(a, b int) bool { return v[a].p < v[b].p })
	out := make([]float64, len(ps))
	for i := range out {
		out[i] = math.NaN()
	}
	m := float64(len(v))
	prev := 1.0
	for r := len(v) - 1; r >= 0; r-- {
		q := math.Min(prev, v[r].p*m/float64(r+1))
		prev = q
		out[v[r].i] = q
	}
	return out
}

// Histogram bins finite values into n equal-width bins over [lo, hi].
// If lo == hi the range is computed from the data.
func Histogram(xs []float64, n int, lo, hi float64) (edges []float64, counts []int) {
	c := Clean(xs)
	if n <= 0 {
		n = 20
	}
	if lo == hi {
		if len(c) == 0 {
			return nil, nil
		}
		lo, hi = c[0], c[0]
		for _, x := range c {
			lo, hi = math.Min(lo, x), math.Max(hi, x)
		}
		if lo == hi {
			lo, hi = lo-0.5, hi+0.5
		}
	}
	edges = make([]float64, n+1)
	for i := range edges {
		edges[i] = lo + (hi-lo)*float64(i)/float64(n)
	}
	counts = make([]int, n)
	for _, x := range c {
		b := int((x - lo) / (hi - lo) * float64(n))
		if b == n {
			b = n - 1
		}
		if b >= 0 && b < n {
			counts[b]++
		}
	}
	return edges, counts
}
