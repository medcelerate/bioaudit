package stats

import (
	"math"
	"testing"
)

func near(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %v, want %v (±%v)", name, got, want, tol)
	}
}

func TestDescriptive(t *testing.T) {
	xs := []float64{1, 2, 3, 4, 100, math.NaN()}
	near(t, "mean", Mean(xs), 22, 1e-12)
	near(t, "median", Median(xs), 3, 1e-12)
	near(t, "q25", Quantile([]float64{1, 2, 3, 4}, 0.25), 1.75, 1e-12)
	near(t, "mad", MAD(xs), 1.4826, 1e-9)
	z := RobustZ(xs)
	if z[4] < 50 {
		t.Errorf("outlier robust z too small: %v", z[4])
	}
	near(t, "sd", SD([]float64{2, 4, 4, 4, 5, 5, 7, 9}), 2.13809, 1e-4)
}

func TestCorrelation(t *testing.T) {
	x := []float64{1, 2, 3, 4, 5}
	near(t, "pearson", Pearson(x, []float64{2, 4, 6, 8, 10}), 1, 1e-12)
	near(t, "spearman", Spearman(x, []float64{1, 4, 9, 16, 1000}), 1, 1e-12)
	near(t, "spearman-neg", Spearman(x, []float64{5, 4, 3, 2, 1}), -1, 1e-12)
}

func TestNormal(t *testing.T) {
	near(t, "cdf0", NormalCDF(0), 0.5, 1e-12)
	near(t, "q975", NormalQuantile(0.975), 1.959963985, 1e-8)
	near(t, "q001", NormalQuantile(0.001), -3.090232306, 1e-8)
}

func TestKS(t *testing.T) {
	r := NewRNG(1)
	u := make([]float64, 2000)
	for i := range u {
		u[i] = r.Float64()
	}
	if p := KSUniform(u).P; p < 0.01 {
		t.Errorf("uniform sample rejected: p=%v", p)
	}
	skew := make([]float64, 2000)
	for i := range skew {
		skew[i] = u[i] * u[i]
	}
	if p := KSUniform(skew).P; p > 1e-6 {
		t.Errorf("skewed sample not rejected: p=%v", p)
	}
	if p := KSTwoSample(u[:1000], u[1000:]).P; p < 0.01 {
		t.Errorf("same distribution rejected: p=%v", p)
	}
	shift := make([]float64, 1000)
	for i := range shift {
		shift[i] = u[i] + 0.3
	}
	if p := KSTwoSample(u[1000:], shift).P; p > 1e-6 {
		t.Errorf("shift not detected: p=%v", p)
	}
}

func TestWilsonBinomialBH(t *testing.T) {
	lo, hi := Wilson(0, 100, 0.95)
	near(t, "wilson-lo", lo, 0, 1e-12)
	near(t, "wilson-hi", hi, 0.037, 1e-3)
	near(t, "binom", BinomialTail(1, 10, 0.5), 1-math.Pow(0.5, 10), 1e-12)
	adj := BH([]float64{0.01, 0.04, 0.03, 0.2})
	near(t, "bh0", adj[0], 0.04, 1e-12)
	near(t, "bh1", adj[1], 0.0533333, 1e-6)
	near(t, "bh3", adj[3], 0.2, 1e-12)
}

func TestNegBinomMoments(t *testing.T) {
	r := NewRNG(42)
	for _, c := range []struct{ mu, alpha float64 }{{5, 0.1}, {200, 0.05}, {2000, 0.2}} {
		xs := make([]float64, 20000)
		for i := range xs {
			xs[i] = float64(r.NegBinom(c.mu, c.alpha))
		}
		near(t, "nb-mean", Mean(xs)/c.mu, 1, 0.03)
		wantVar := c.mu + c.alpha*c.mu*c.mu
		near(t, "nb-var", Var(xs)/wantVar, 1, 0.08)
	}
	// determinism
	a, b := NewRNG(7), NewRNG(7)
	for i := 0; i < 100; i++ {
		if a.NegBinom(50, 0.1) != b.NegBinom(50, 0.1) {
			t.Fatal("RNG not deterministic")
		}
	}
}
