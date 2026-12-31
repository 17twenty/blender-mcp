package server

import (
	"image"
	"image/color"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/17twenty/blender-mcp/internal/imagecmp"
)

func ngon(cx, cz, r float64, n int) [][]float64 {
	p := make([][]float64, n)
	for i := range p {
		a := 2 * math.Pi * float64(i) / float64(n)
		p[i] = []float64{cx + r*math.Cos(a), cz + r*math.Sin(a)}
	}
	return p
}

func box2(h0, z0, h1, z1 float64) [][]float64 {
	return [][]float64{{h0, z0}, {h1, z0}, {h1, z1}, {h0, z1}}
}

func span(v [][]float64, k int) float64 {
	lo, hi := extent(v, k)
	return hi - lo
}

// closed reports whether every edge is shared by exactly two faces, in
// opposite directions: a watertight, consistently wound solid.
func closed(t *testing.T, faces [][]int) {
	t.Helper()
	type e struct{ a, b int }
	n := map[e]int{}
	for _, f := range faces {
		for i := range f {
			n[e{f[i], f[(i+1)%len(f)]}]++
		}
	}
	for k, c := range n {
		if c != 1 || n[e{k.b, k.a}] != 1 {
			t.Fatalf("edge %v used %d times forwards, %d backwards: not a closed, consistently wound solid", k, c, n[e{k.b, k.a}])
		}
	}
	// Manifold at each vertex too: its faces form one fan, joined through
	// its edges. Two fans meeting at a point (a pinch) pass the edge test.
	around := map[int][]int{}
	for fi, f := range faces {
		for _, v := range f {
			around[v] = append(around[v], fi)
		}
	}
	for v, fs := range around {
		byEdge := map[int][]int{} // neighbour vertex -> faces with edge v-neighbour
		for _, fi := range fs {
			f := faces[fi]
			for i, x := range f {
				if x == v {
					byEdge[f[(i+1)%len(f)]] = append(byEdge[f[(i+1)%len(f)]], fi)
					byEdge[f[(i+len(f)-1)%len(f)]] = append(byEdge[f[(i+len(f)-1)%len(f)]], fi)
				}
			}
		}
		seen := map[int]bool{fs[0]: true}
		stack := []int{fs[0]}
		for len(stack) > 0 {
			fi := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, nb := range byEdge {
				if slicesContains(nb, fi) {
					for _, o := range nb {
						if !seen[o] {
							seen[o] = true
							stack = append(stack, o)
						}
					}
				}
			}
		}
		if len(seen) != len(fs) {
			t.Fatalf("vertex %d is a pinch: its %d faces form more than one fan", v, len(fs))
		}
	}
}

func slicesContains(s []int, x int) bool {
	for _, y := range s {
		if y == x {
			return true
		}
	}
	return false
}

func TestEDT1(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for trial := 0; trial < 50; trial++ {
		f := make([]float64, 1+r.Intn(40))
		for i := range f {
			if r.Intn(3) == 0 {
				f[i] = 0
			} else {
				f[i] = 1e9
			}
		}
		f[r.Intn(len(f))] = 0
		got := edt1(f)
		for q := range f {
			want := math.Inf(1)
			for p := range f {
				want = math.Min(want, float64((q-p)*(q-p))+f[p])
			}
			if got[q] != want {
				t.Fatalf("edt1(%v)[%d] = %g, want %g", f, q, got[q], want)
			}
		}
	}
}

func TestInflateMesh(t *testing.T) {
	r := 0.5
	ball := 4.0 / 3 * math.Pi * r * r * r
	for _, tc := range []struct {
		name      string
		in        inflateIn
		volume    float64 // 0: not checked
		tol       float64
		depthAxis int // world axis the thickness runs along
		depth     float64
		depthTol  float64
		width     [2]int // world axes the outline spans
	}{
		{name: "disc inflates to a ball", in: inflateIn{Outline: ngon(0, 1, r, 128), Cell: 0.01},
			volume: ball, tol: 0.08, depthAxis: 1, depth: 2 * r, depthTol: 0.03, width: [2]int{0, 2}},
		{name: "max_radius caps the thickness", in: inflateIn{Outline: ngon(0, 1, r, 128), Cell: 0.01, MaxRadius: 0.1},
			depthAxis: 1, depth: 0.2, depthTol: 0.02, width: [2]int{0, 2}},
		{name: "a bar becomes a round tube, not a slab", in: inflateIn{Outline: box2(-0.5, 0, 0.5, 0.2), Cell: 0.005},
			volume: math.Pi * 0.1 * 0.1 * 1.0, tol: 0.1, depthAxis: 1, depth: 0.2, depthTol: 0.02, width: [2]int{0, 2}},
		{name: "LEFT view: thickness on X", in: inflateIn{View: "LEFT", Outline: ngon(0, 1, r, 128), Cell: 0.01, Depth: 3},
			volume: ball, tol: 0.08, depthAxis: 0, depth: 2 * r, depthTol: 0.03, width: [2]int{1, 2}},
		// Arms 0.2 wide inflate to 0.2, but the elbow fits a bigger circle
		// (radius ~0.12), as a knuckle is thicker than the finger.
		{name: "an L thickens at its elbow", in: inflateIn{Outline: [][]float64{{0, 0}, {0.6, 0}, {0.6, 0.2}, {0.2, 0.2}, {0.2, 0.6}, {0, 0.6}}, Cell: 0.005},
			depthAxis: 1, depth: 0.24, depthTol: 0.02, width: [2]int{0, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := strings.ToUpper(or(tc.in.View, "FRONT"))
			g, err := inflateGridFor(tc.in, view, nil)
			if err != nil {
				t.Fatal(err)
			}
			v, f, err := inflateMesh(g, tc.in.MaxRadius, view, tc.in.Depth)
			if err != nil {
				t.Fatal(err)
			}
			closed(t, f)
			vol := meshVolume(v, f)
			if vol <= 0 {
				t.Fatalf("volume %g: faces point inwards", vol)
			}
			if tc.volume != 0 && math.Abs(vol-tc.volume) > tc.tol*tc.volume {
				t.Errorf("volume %.4f, want %.4f within %.0f%%", vol, tc.volume, 100*tc.tol)
			}
			if d := span(v, tc.depthAxis); math.Abs(d-tc.depth) > tc.depthTol {
				t.Errorf("thickness %.3f along axis %d, want %.3f", d, tc.depthAxis, tc.depth)
			}
			lo, hi := extent(v, tc.depthAxis)
			if mid := (lo + hi) / 2; math.Abs(mid-tc.in.Depth) > 1e-9 {
				t.Errorf("thickness centred on %g, want depth %g", mid, tc.in.Depth)
			}
		})
	}
}

func TestInflateFromImage(t *testing.T) {
	// A 100 px disc at 0.01 m/px, origin at its bottom centre: a 1 m ball
	// standing on z = 0 at h = 0.
	img := image.NewNRGBA(image.Rect(0, 0, 200, 140))
	for y := 0; y < 140; y++ {
		for x := 0; x < 200; x++ {
			c := uint8(255)
			if math.Hypot(float64(x)+0.5-100, float64(y)+0.5-70) < 50 {
				c = 0
			}
			img.Pix[y*img.Stride+x*4], img.Pix[y*img.Stride+x*4+1], img.Pix[y*img.Stride+x*4+2], img.Pix[y*img.Stride+x*4+3] = c, c, c, 255
		}
	}
	in := inflateIn{Image: "disc.png", Region: []int{0, 0, 200, 140}, Scale: 0.01, Origin: []float64{100, 120}}
	g, err := inflateGridFor(in, "FRONT", func() (*imagecmp.Mask, error) {
		return imagecmp.Foreground(img, color.NRGBA{255, 255, 255, 255}, 30), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	v, f, err := inflateMesh(g, 0, "FRONT", 0)
	if err != nil {
		t.Fatal(err)
	}
	closed(t, f)
	for _, c := range []struct {
		axis   int
		lo, hi float64
	}{{0, -0.5, 0.5}, {2, 0, 1}, {1, -0.5, 0.5}} {
		lo, hi := extent(v, c.axis)
		if math.Abs(lo-c.lo) > 0.02 || math.Abs(hi-c.hi) > 0.02 {
			t.Errorf("axis %d spans [%.3f, %.3f], want [%g, %g]", c.axis, lo, hi, c.lo, c.hi)
		}
	}
}

func TestInflateThinParts(t *testing.T) {
	// Both shapes made non-manifold solids (edges used four times) until
	// manifoldQuads, found on the T-pose hand.
	cell := 0.01
	for _, tc := range []struct {
		name   string
		inside func(h, z float64) bool
	}{
		{"a neck one quad wide between two blobs", func(h, z float64) bool {
			return math.Hypot(h+0.3, z) < 0.2 || math.Hypot(h-0.3, z) < 0.2 || (math.Abs(z) < 0.011 && math.Abs(h) < 0.2)
		}},
		// Cell centres sit at ±0.005, ±0.015...: the lower square reaches the
		// centre (0.005, 0.005) and the upper starts there, so their quads
		// share that one vertex and nothing else.
		{"squares sharing only a corner vertex", func(h, z float64) bool {
			return (h > -0.2 && h < 0.01 && z > -0.2 && z < 0.01) || (h > 0 && h < 0.2 && z > 0 && z < 0.2)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := newGrid(-0.6, 0.6, -0.3, 0.3, cell, tc.inside)
			if err != nil {
				t.Fatal(err)
			}
			v, f, err := inflateMesh(g, 0, "FRONT", 0)
			if err != nil {
				t.Fatal(err)
			}
			closed(t, f)
			if meshVolume(v, f) <= 0 {
				t.Errorf("faces point inwards")
			}
		})
	}
}

func TestInflateErrors(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		in         inflateIn
	}{
		{"neither", "give outline", inflateIn{}},
		{"both", "give outline", inflateIn{Outline: ngon(0, 0, 1, 8), Image: "x.png"}},
		{"two points", "at least 3", inflateIn{Outline: [][]float64{{0, 0}, {1, 1}}}},
		{"bad point", "want [h, z]", inflateIn{Outline: [][]float64{{0, 0}, {1, 1}, {1}}}},
		{"image without scale", "needs region", inflateIn{Image: "x.png", Region: []int{0, 0, 1, 1}}},
		{"too fine", "use a larger cell", inflateIn{Outline: ngon(0, 0, 1, 8), Cell: 0.001}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := inflateGridFor(tc.in, "FRONT", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	g, _ := newGrid(0, 0.01, 0, 1, 0.01, func(h, z float64) bool { return true })
	if _, _, err := inflateMesh(g, 0, "FRONT", 0); err == nil || !strings.Contains(err.Error(), "too thin") {
		t.Errorf("one cell wide: %v", err)
	}
}
