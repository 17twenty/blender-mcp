package server

import (
	"math"
	"math/rand"
	"testing"
)

// TestFitEllipsoidCoverage: points on a 0.2 m x 0.1 m x 0.5 m box's
// surface get an ellipsoid holding the asked-for fraction of them, centred
// on the box, and no larger than the box's circumscribed ellipsoid.
func TestFitEllipsoidCoverage(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	h := [3]float64{0.2, 0.1, 0.5}
	var pts [][3]float64
	for range 3000 {
		var p [3]float64
		for a := range 3 {
			p[a] = (2*rng.Float64() - 1) * h[a]
		}
		a := rng.Intn(3)
		p[a] = math.Copysign(h[a], p[a])
		pts = append(pts, [3]float64{p[0] + 1, p[1] - 2, p[2] + 3})
	}
	for _, cov := range []float64{0.95, 1} {
		c, r, in := fitEllipsoid(pts, cov)
		if in < cov {
			t.Errorf("coverage %g: only %.3f inside", cov, in)
		}
		if math.Abs(c[0]-1) > 0.01 || math.Abs(c[1]+2) > 0.01 || math.Abs(c[2]-3) > 0.01 {
			t.Errorf("coverage %g: centre %v, want near (1, -2, 3)", cov, c)
		}
		for a := range 3 {
			if r[a] < 0.9*h[a] || r[a] > math.Sqrt(3)*h[a]+1e-9 {
				t.Errorf("coverage %g: radius %d = %.3f outside [%.3f, %.3f]", cov, a, r[a], 0.9*h[a], math.Sqrt(3)*h[a])
			}
		}
	}
	if got := fitSegment([3]float64{0, 0, 0.9}, [3]float64{}, [3]float64{0, 0, 1}, 3); got != 2 {
		t.Errorf("z 0.9 of a 1 m bone in thirds: segment %d, want 2", got)
	}
}
