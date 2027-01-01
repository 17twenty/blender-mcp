package server

import (
	"math"
	"testing"
)

// springTestChain is a 4-bone connected chain of 0.25 m bones along dir
// from the origin, held still by the animation.
func springTestChain(dir vec3) ([]springBone, springPose) {
	bones := []springBone{{parent: -1, name: "c0"}, {parent: 0, name: "c1"}, {parent: 1, name: "c2"}, {parent: 2, name: "c3", leaf: true}}
	var p springPose
	for i := range bones {
		p.head = append(p.head, dir.scale(0.25*float64(i)))
		p.tail = append(p.tail, dir.scale(0.25*float64(i+1)))
	}
	return bones, p
}

// runSpringSim steps a still pose for frames frames and returns the energy
// after every frame, checking every bone keeps its exact length.
func runSpringSim(t *testing.T, s *springSim, p springPose, frames int) []float64 {
	t.Helper()
	var res springResult
	var es []float64
	for f := 0; f < frames; f++ {
		for k := 0; k < s.prm.substeps; k++ {
			s.step(p, k == s.prm.substeps-1, f, &res)
		}
		for i := range s.bones {
			if got := s.x[i].sub(s.head[i]).len(); math.Abs(got-0.25) > 1e-9 {
				t.Fatalf("frame %d bone %d length %.12f, want 0.25", f, i, got)
			}
		}
		es = append(es, s.energy())
	}
	return es
}

func TestSpringSimAtRestStaysPut(t *testing.T) {
	bones, p := springTestChain(vec3{1, 0, 0})
	s := newSpringSim(bones, p, springParams{substeps: 4, fps: 24})
	runSpringSim(t, s, p, 500)
	for i := range bones {
		if d := s.x[i].sub(p.tail[i]).len(); d > 1e-12 {
			t.Errorf("joint %d drifted %.3g m at rest with no forces", i, d)
		}
	}
}

// With gravity and no damping, a chain dropped from horizontal swings on;
// PBD may lose a little energy but must never gain it.
func TestSpringSimEnergyDoesNotGrow(t *testing.T) {
	bones, p := springTestChain(vec3{1, 0, 0})
	for _, sub := range []int{1, 4} {
		s := newSpringSim(bones, p, springParams{substeps: sub, fps: 24, gravity: vec3{0, 0, -9.81}})
		e0 := s.energy()
		es := runSpringSim(t, s, p, 500)
		// The drop converts up to 24.5 J/kg of potential energy; allow 1%
		// of it for the lagged (x - xPrev)/h velocity estimate.
		const tol = 0.245
		mx, last := math.Inf(-1), es[len(es)-1]
		for _, e := range es {
			mx = math.Max(mx, e)
		}
		t.Logf("substeps %d: E0 %.4f, max %.4f, at frame 500 %.4f (rest -24.525)", sub, e0, mx, last)
		if mx > e0+tol {
			t.Errorf("substeps %d: energy grew from %.4f to %.4f", sub, e0, mx)
		}
	}
}

func TestSpringSimDampingDecays(t *testing.T) {
	bones, p := springTestChain(vec3{1, 0, 0})
	s := newSpringSim(bones, p, springParams{substeps: 4, fps: 24, damping: 0.1, gravity: vec3{0, 0, -9.81}})
	es := runSpringSim(t, s, p, 500)
	rest := -9.81 * -(0.25 + 0.5 + 0.75 + 1.0)
	rest = -rest
	settled := -1
	for f, e := range es {
		if e-rest > 1e-3 {
			settled = -1
		} else if settled < 0 {
			settled = f
		}
	}
	t.Logf("damping 0.1: energy within 1e-3 of rest from frame %d; E(48)=%.4f E(96)=%.4f", settled, es[47], es[95])
	if settled < 0 || settled > 200 {
		t.Errorf("damping 0.1 did not settle by frame 200 (settled %d, final E %.6f, rest %.6f)", settled, es[len(es)-1], rest)
	}
}
