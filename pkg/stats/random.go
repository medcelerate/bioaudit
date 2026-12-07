package stats

import (
	"math"
	"math/rand/v2"
)

// RNG is a seeded random source with the distributions needed to simulate
// sequencing data. The same seed always yields the same data on every
// platform, which makes mock datasets reproducible.
type RNG struct{ *rand.Rand }

// NewRNG returns a deterministic generator.
func NewRNG(seed uint64) *RNG {
	return &RNG{rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
}

// Normal draws from N(mu, sd^2).
func (r *RNG) Normal(mu, sd float64) float64 { return mu + sd*r.NormFloat64() }

// Gamma draws from Gamma(shape, scale) (Marsaglia-Tsang).
func (r *RNG) Gamma(shape, scale float64) float64 {
	if shape <= 0 || scale <= 0 {
		return 0
	}
	if shape < 1 {
		u := r.Float64()
		return r.Gamma(1+shape, scale) * math.Pow(u, 1/shape)
	}
	d := shape - 1.0/3
	c := 1 / math.Sqrt(9*d)
	for {
		x := r.NormFloat64()
		v := 1 + c*x
		if v <= 0 {
			continue
		}
		v = v * v * v
		u := r.Float64()
		if u < 1-0.0331*x*x*x*x || math.Log(u) < 0.5*x*x+d*(1-v+math.Log(v)) {
			return d * v * scale
		}
	}
}

// Poisson draws from Poisson(lambda) (Knuth for small lambda, PTRS by
// Hörmann for large lambda).
func (r *RNG) Poisson(lambda float64) int {
	if lambda <= 0 {
		return 0
	}
	if lambda < 30 {
		l := math.Exp(-lambda)
		k, p := 0, 1.0
		for {
			p *= r.Float64()
			if p <= l {
				return k
			}
			k++
		}
	}
	slam := math.Sqrt(lambda)
	loglam := math.Log(lambda)
	b := 0.931 + 2.53*slam
	a := -0.059 + 0.02483*b
	invalpha := 1.1239 + 1.1328/(b-3.4)
	vr := 0.9277 - 3.6224/(b-2)
	for {
		u := r.Float64() - 0.5
		v := r.Float64()
		us := 0.5 - math.Abs(u)
		k := math.Floor((2*a/us+b)*u + lambda + 0.43)
		if us >= 0.07 && v <= vr {
			return int(k)
		}
		if k < 0 || (us < 0.013 && v > us) {
			continue
		}
		lg, _ := math.Lgamma(k + 1)
		if math.Log(v)+math.Log(invalpha)-math.Log(a/(us*us)+b) <= -lambda+k*loglam-lg {
			return int(k)
		}
	}
}

// NegBinom draws a count with mean mu and dispersion alpha
// (variance = mu + alpha*mu^2), the standard RNA-seq count model.
func (r *RNG) NegBinom(mu, alpha float64) int {
	if mu <= 0 {
		return 0
	}
	if alpha <= 0 {
		return r.Poisson(mu)
	}
	shape := 1 / alpha
	return r.Poisson(r.Gamma(shape, mu/shape))
}

// Choose returns k distinct indices from [0, n) in random order.
func (r *RNG) Choose(n, k int) []int {
	if k > n {
		k = n
	}
	p := r.Perm(n)
	return p[:k]
}
