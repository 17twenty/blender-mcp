package meshcheck

import (
	"math"
	"math/rand/v2"
	"os"
	"testing"
)

// socketHead is a closed UV sphere of radius r and seg segments with a hole cut round +X
// (everything within hole radians of the axis) and an eye socket: a tube
// from the hole's rim straight in, depth deep, open at its inner end.
// With flip the tube's faces point into the head, as an inward-facing lid
// or a socket modelled from the inside does.
func socketHead(r float64, seg int, hole, deep float64, flip bool) ([]float32, []int32) {
	co, all := sphere(r, seg)
	pos := func(i int32) [3]float64 {
		return [3]float64{float64(co[3*i]), float64(co[3*i+1]), float64(co[3*i+2])}
	}
	var tris []int32
	cut := make(map[int32]bool)
	for i := 0; i < len(all); i += 3 {
		a, b, c := pos(all[i]), pos(all[i+1]), pos(all[i+2])
		cen := scale(add(a, add(b, c)), 1/norm(add(a, add(b, c))))
		if math.Acos(cen[0]) < hole {
			for k := range 3 {
				cut[all[i+k]] = true
			}
			continue
		}
		tris = append(tris, all[i], all[i+1], all[i+2])
	}
	// The rim: kept vertices that touched a cut triangle, in angle order.
	var rim []int32
	used := make(map[int32]bool)
	for i := range tris {
		used[tris[i]] = true
	}
	for v := range cut {
		if used[v] {
			rim = append(rim, v)
		}
	}
	ang := func(v int32) float64 { p := pos(v); return math.Atan2(p[2], p[1]) }
	for i := 1; i < len(rim); i++ {
		for j := i; j > 0 && ang(rim[j]) < ang(rim[j-1]); j-- {
			rim[j], rim[j-1] = rim[j-1], rim[j]
		}
	}
	// Rim edges as wound by the kept triangles tell which way the tube
	// must go to join them consistently.
	dir := make(map[[2]int32]bool)
	for i := 0; i < len(tris); i += 3 {
		for k := range 3 {
			dir[[2]int32{tris[i+k], tris[i+(k+1)%3]}] = true
		}
	}
	base := int32(len(co) / 3)
	for _, v := range rim {
		p := pos(v)
		co = append(co, float32(p[0]-deep), float32(p[1]), float32(p[2]))
	}
	n := int32(len(rim))
	for i := range n {
		a, b := rim[i], rim[(i+1)%n]
		a2, b2 := base+i, base+(i+1)%n
		// The sphere has a->b; a consistent tube has b->a.
		if dir[[2]int32{a, b}] != flip {
			tris = append(tris, b, a, a2, b, a2, b2)
		} else {
			tris = append(tris, a, b, b2, a, b2, a2)
		}
	}
	return co, tris
}

// TestDepthSocket: G28. An open head with an eye socket must not count
// points outside it (in the socket, at its rim, above the top) and must
// still count points in its volume.
func TestDepthSocket(t *testing.T) {
	const r = 0.1
	hole := 0.35 // radians: a socket about 3.4 cm across
	for _, flip := range []bool{false, true} {
		co, tris := socketHead(r, 48, hole, 0.04, flip)
		top, s := solid(t, co, tris, ident)
		if top.Open == 0 {
			t.Fatalf("socket head should be open")
		}
		rr := r * math.Sin(hole) * 0.98 // the socket's radius, a bit in
		for _, c := range []struct {
			name   string
			p      [3]float64
			inside bool
		}{
			{"socket axis, just in", [3]float64{0.09, 0, 0}, false},
			{"socket axis, deep", [3]float64{0.07, 0, 0}, false},
			{"in the socket by its wall", [3]float64{0.08, rr - 0.003, 0}, false},
			{"in the socket by its wall, z", [3]float64{0.075, 0, rr - 0.004}, false},
			{"at the rim, outside", [3]float64{r * math.Cos(hole), 0, r*math.Sin(hole) + 0.001}, false},
			{"over the rim", [3]float64{0.096, 0, 0.033}, false},
			{"above the top", [3]float64{0, 0, 0.102}, false},
			{"over the top, 1 mm out", [3]float64{0.02, 0.01, 0.1}, false},
			{"centre", [3]float64{0, 0, 0}, true},
			{"under the crown", [3]float64{0, 0, 0.09}, true},
			{"behind the socket", [3]float64{0.03, 0, 0}, true},
			{"beside the socket, in the flesh", [3]float64{0.075, 0, rr + 0.006}, true},
			{"side, 5 mm in", [3]float64{-0.095, 0, 0}, true},
		} {
			d := s.Depth(c.p)
			if got := d > 0.001; got != c.inside {
				t.Errorf("flip %v, %s %v: depth %.4f, winding %.3f; want inside %v", flip, c.name, c.p, d, bruteWinding(c.p, s.p, top.tris), c.inside)
			}
		}
	}
}

// TestDepthSocketAccuracy measures the inside test on random points in the
// socket head's box against its true inside (the ball less the socket),
// beside the generalised winding number and a simple 3-of-5 vote. Points
// within 2 mm of the surface are left out; the region by the socket's open
// inner end has no true answer. Set MESHCHECK_ACCURACY=1.
func TestDepthSocketAccuracy(t *testing.T) {
	if os.Getenv("MESHCHECK_ACCURACY") == "" {
		t.Skip("measurement: set MESHCHECK_ACCURACY=1 to run")
	}
	const r, hole, deep = 0.1, 0.35, 0.04
	for _, flip := range []bool{false, true} {
		co, tris := socketHead(r, 48, hole, deep, flip)
		top, s := solid(t, co, tris, ident)
		rr := r * math.Sin(hole)
		x0 := r*math.Cos(hole) - deep
		rg := rand.New(rand.NewPCG(5, 6))
		var n, bad45, bad35, badW, nearBad int
		for range 20000 {
			p := [3]float64{rg.Float64()*0.2 - 0.1, rg.Float64()*0.2 - 0.1, rg.Float64()*0.2 - 0.1}
			if math.Abs(norm(p)-r) < 0.002 || math.Abs(p[0]-x0) < 0.002 && p[1]*p[1]+p[2]*p[2] < rr*rr || math.Abs(math.Hypot(p[1], p[2])-rr) < 0.002 && p[0] > x0 {
				continue // too near the surface to call
			}
			truth := norm(p) < r && !(p[0] > x0 && p[1]*p[1]+p[2]*p[2] < rr*rr)
			n++
			out := 0
			for _, d := range parityRays {
				if s.crossings(p, d)%2 == 0 {
					out++
				}
			}
			nearEnd := math.Abs(p[0]-x0) < 0.02 && math.Hypot(p[1], p[2]) < rr+0.02
			if (out <= 1) != truth {
				bad45++
				if nearEnd {
					nearBad++
				}
			}
			if (out <= 2) != truth {
				bad35++
			}
			if (bruteWinding(p, s.p, top.tris) >= 0.5) != truth {
				badW++
			}
		}
		t.Logf("flip %v: %d points; wrong: parity 4/5 %d, parity 3/5 %d, winding %d; of the 4/5 errors %d within 2 cm of the open inner end", flip, n, bad45, bad35, badW, nearBad)
	}
}
