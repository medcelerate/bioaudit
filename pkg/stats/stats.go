// Package stats contains the statistics bioaudit uses to decide whether a
// tool's output is plausible: descriptive statistics, robust outlier scores,
// correlation, hypothesis tests and interval estimates. Everything is plain
// Go with no dependencies so results are reproducible across platforms.
//
// Functions ignore NaN values unless documented otherwise.
package stats

import (
	"math"
	"sort"
)

// Clean returns the finite values of xs.
func Clean(xs []float64) []float64 {
	out := make([]float64, 0, len(xs))
	for _, x := range xs {
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			out = append(out, x)
		}
	}
	return out
}

// Pairs returns the index-aligned finite pairs of xs and ys.
func Pairs(xs, ys []float64) ([]float64, []float64) {
	n := min(len(xs), len(ys))
	a := make([]float64, 0, n)
	b := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		if isFinite(xs[i]) && isFinite(ys[i]) {
			a = append(a, xs[i])
			b = append(b, ys[i])
		}
	}
	return a, b
}

func isFinite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

// Sum of finite values.
func Sum(xs []float64) float64 {
	s := 0.0
	for _, x := range xs {
		if isFinite(x) {
			s += x
		}
	}
	return s
}

// Mean of finite values (NaN if none).
func Mean(xs []float64) float64 {
	c := Clean(xs)
	if len(c) == 0 {
		return math.NaN()
	}
	return Sum(c) / float64(len(c))
}

// Var is the sample variance (n-1 denominator).
func Var(xs []float64) float64 {
	c := Clean(xs)
	if len(c) < 2 {
		return math.NaN()
	}
	m := Mean(c)
	s := 0.0
	for _, x := range c {
		s += (x - m) * (x - m)
	}
	return s / float64(len(c)-1)
}

// SD is the sample standard deviation.
func SD(xs []float64) float64 { return math.Sqrt(Var(xs)) }

// Quantile uses linear interpolation (type 7, the R/NumPy default).
func Quantile(xs []float64, q float64) float64 {
	c := Clean(xs)
	if len(c) == 0 {
		return math.NaN()
	}
	sort.Float64s(c)
	return quantileSorted(c, q)
}

func quantileSorted(c []float64, q float64) float64 {
	if q <= 0 {
		return c[0]
	}
	if q >= 1 {
		return c[len(c)-1]
	}
	h := (float64(len(c)) - 1) * q
	lo := math.Floor(h)
	i := int(lo)
	if i+1 >= len(c) {
		return c[i]
	}
	return c[i] + (h-lo)*(c[i+1]-c[i])
}

// Median of finite values.
func Median(xs []float64) float64 { return Quantile(xs, 0.5) }

// MAD is the median absolute deviation scaled by 1.4826 so that it estimates
// the standard deviation for normal data.
func MAD(xs []float64) float64 {
	c := Clean(xs)
	if len(c) == 0 {
		return math.NaN()
	}
	m := Median(c)
	d := make([]float64, len(c))
	for i, x := range c {
		d[i] = math.Abs(x - m)
	}
	return 1.4826 * Median(d)
}

// RobustZ returns (x - median) / MAD for each value. Robust z-scores are not
// distorted by the very outliers they are meant to find. When MAD is zero
// (most values identical) the mean absolute deviation is used instead, and
// if that is also zero every non-median value gets +/-Inf.
func RobustZ(xs []float64) []float64 {
	med := Median(xs)
	scale := MAD(xs)
	if scale == 0 || math.IsNaN(scale) {
		c := Clean(xs)
		s := 0.0
		for _, x := range c {
			s += math.Abs(x - med)
		}
		if len(c) > 0 {
			scale = 1.2533 * s / float64(len(c))
		}
	}
	z := make([]float64, len(xs))
	for i, x := range xs {
		switch {
		case !isFinite(x):
			z[i] = math.NaN()
		case scale == 0:
			if x == med {
				z[i] = 0
			} else {
				z[i] = math.Copysign(math.Inf(1), x-med)
			}
		default:
			z[i] = (x - med) / scale
		}
	}
	return z
}

// Pearson correlation of finite pairs.
func Pearson(xs, ys []float64) float64 {
	a, b := Pairs(xs, ys)
	n := len(a)
	if n < 3 {
		return math.NaN()
	}
	ma, mb := Mean(a), Mean(b)
	var sab, saa, sbb float64
	for i := 0; i < n; i++ {
		da, db := a[i]-ma, b[i]-mb
		sab += da * db
		saa += da * da
		sbb += db * db
	}
	if saa == 0 || sbb == 0 {
		return math.NaN()
	}
	return sab / math.Sqrt(saa*sbb)
}

// Ranks returns average ranks (1-based, ties averaged).
func Ranks(xs []float64) []float64 {
	idx := make([]int, len(xs))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool { return xs[idx[i]] < xs[idx[j]] })
	r := make([]float64, len(xs))
	for i := 0; i < len(idx); {
		j := i
		for j+1 < len(idx) && xs[idx[j+1]] == xs[idx[i]] {
			j++
		}
		avg := float64(i+j)/2 + 1
		for k := i; k <= j; k++ {
			r[idx[k]] = avg
		}
		i = j + 1
	}
	return r
}

// Spearman rank correlation of finite pairs.
func Spearman(xs, ys []float64) float64 {
	a, b := Pairs(xs, ys)
	return Pearson(Ranks(a), Ranks(b))
}

// RMSE and MAE between estimates and truth.
func RMSE(est, truth []float64) float64 {
	a, b := Pairs(est, truth)
	if len(a) == 0 {
		return math.NaN()
	}
	s := 0.0
	for i := range a {
		s += (a[i] - b[i]) * (a[i] - b[i])
	}
	return math.Sqrt(s / float64(len(a)))
}

// MAE is the mean absolute error.
func MAE(est, truth []float64) float64 {
	a, b := Pairs(est, truth)
	if len(a) == 0 {
		return math.NaN()
	}
	s := 0.0
	for i := range a {
		s += math.Abs(a[i] - b[i])
	}
	return s / float64(len(a))
}

// Sign returns -1, 0 or 1.
func Sign(x float64) int {
	switch {
	case x > 0:
		return 1
	case x < 0:
		return -1
	}
	return 0
}
