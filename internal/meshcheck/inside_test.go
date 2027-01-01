package meshcheck

import (
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"
	"time"
)

var ident = [4][4]float64{{1, 0, 0, 0}, {0, 1, 0, 0}, {0, 0, 1, 0}, {0, 0, 0, 1}}

// cube is the unit cube 0..1, outward-wound, minus the faces named in drop
// (0..5: -X +X -Y +Y -Z +Z).
func cube(drop ...int) ([]float32, []int32) {
	var co []float32
	for i := range 8 {
		co = append(co, float32(i&1), float32(i>>1&1), float32(i>>2&1))
	}
	quads := [6][4]int32{{0, 4, 6, 2}, {1, 3, 7, 5}, {0, 1, 5, 4}, {2, 6, 7, 3}, {0, 2, 3, 1}, {4, 5, 7, 6}}
	var tris []int32
	for f, q := range quads {
		skip := false
		for _, d := range drop {
			skip = skip || d == f
		}
		if !skip {
			tris = append(tris, q[0], q[1], q[2], q[0], q[2], q[3])
		}
	}
	return co, tris
}

// sphere is a UV sphere of radius r with about 2*seg*seg triangles.
func sphere(r float64, seg int) ([]float32, []int32) {
	co := []float32{0, 0, float32(r)}
	for i := 1; i < seg; i++ {
		th := math.Pi * float64(i) / float64(seg)
		for j := range 2 * seg {
			ph := math.Pi * float64(j) / float64(seg)
			co = append(co, float32(r*math.Sin(th)*math.Cos(ph)), float32(r*math.Sin(th)*math.Sin(ph)), float32(r*math.Cos(th)))
		}
	}
	co = append(co, 0, 0, float32(-r))
	ring := func(i, j int) int32 { return int32(1 + (i-1)*2*seg + j%(2*seg)) }
	bottom := int32(len(co)/3 - 1)
	var tris []int32
	for j := range 2 * seg {
		tris = append(tris, 0, ring(1, j), ring(1, j+1))
		tris = append(tris, bottom, ring(seg-1, j+1), ring(seg-1, j))
		for i := 1; i < seg-1; i++ {
			a, b, c, d := ring(i, j), ring(i+1, j), ring(i+1, j+1), ring(i, j+1)
			tris = append(tris, a, b, c, a, c, d)
		}
	}
	return co, tris
}

func solid(t *testing.T, co []float32, tris []int32, mw [4][4]float64) (*Topology, *Solid) {
	t.Helper()
	top, err := NewTopology(tris, len(co)/3)
	if err != nil {
		t.Fatal(err)
	}
	s, err := top.Solid(co, mw)
	if err != nil {
		t.Fatal(err)
	}
	return top, s
}

func TestDepthCube(t *testing.T) {
	co, tris := cube()
	top, s := solid(t, co, tris, ident)
	if !top.Closed() {
		t.Fatalf("cube not closed: %d open, %d non-manifold", top.Open, top.NonManif)
	}
	for _, c := range []struct {
		p    [3]float64
		want float64
	}{
		{[3]float64{0.5, 0.5, 0.5}, 0.5},
		{[3]float64{0.1, 0.5, 0.5}, 0.1},
		{[3]float64{0.5, 0.5, 0.97}, 0.03},
		{[3]float64{0.05, 0.05, 0.5}, 0.05}, // nearest two faces at once
		{[3]float64{1.2, 0.5, 0.5}, 0},
		{[3]float64{1.1, 1.1, 1.1}, 0},       // off a corner: vertex pseudonormal
		{[3]float64{1.01, 1.01, 0.5}, 0},     // off an edge
		{[3]float64{0.99, 0.99, 0.99}, 0.01}, // just inside a corner
		{[3]float64{-5, 0.5, 0.5}, 0},
	} {
		if got := s.Depth(c.p); math.Abs(got-c.want) > 1e-6 {
			t.Errorf("depth at %v = %g, want %g", c.p, got, c.want)
		}
	}
}

func TestDepthTransformed(t *testing.T) {
	co, tris := cube()
	// Scaled 2x, moved to x 10: the point (11, 1, 1) is the centre, 1 deep.
	mw := [4][4]float64{{2, 0, 0, 10}, {0, 2, 0, 0}, {0, 0, 2, 0}, {0, 0, 0, 1}}
	_, s := solid(t, co, tris, mw)
	if got := s.Depth([3]float64{11, 1, 1}); math.Abs(got-1) > 1e-9 {
		t.Errorf("centre depth %g, want 1", got)
	}
	if got := s.Depth([3]float64{1, 1, 1}); got != 0 {
		t.Errorf("the untransformed centre is outside now, got %g", got)
	}
}

// With the top missing, a point whose nearest surface point is on the
// hole's rim is in the hole, not inside; points behind a wall or the floor
// (inside the cup) still count.
func TestDepthOpen(t *testing.T) {
	co, tris := cube(5)
	top, s := solid(t, co, tris, ident)
	if top.Closed() || top.Open != 4 {
		t.Fatalf("want 4 open edges, got %d", top.Open)
	}
	if got := s.Depth([3]float64{0.5, 0.05, 1}); got != 0 {
		t.Errorf("a point in the hole should be outside, got %g", got)
	}
	if got := s.Depth([3]float64{0.5, 0.05, 0.5}); math.Abs(got-0.05) > 1e-9 {
		t.Errorf("behind a wall, got %g want 0.05", got)
	}
	if got := s.Depth([3]float64{0.5, 0.5, 0.1}); math.Abs(got-0.1) > 1e-9 {
		t.Errorf("behind the floor, got %g want 0.1", got)
	}
}

func TestDepthSphere(t *testing.T) {
	co, tris := sphere(1, 64)
	top, s := solid(t, co, tris, ident)
	if !top.Closed() {
		t.Fatalf("sphere not closed: %d open, %d non-manifold", top.Open, top.NonManif)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		p := [3]float64{r.Float64()*3 - 1.5, r.Float64()*3 - 1.5, r.Float64()*3 - 1.5}
		l := norm(p)
		want := math.Max(0, 1-l)
		// The facets sit inside the true sphere by up to 1-cos(pi/64).
		if got := s.Depth(p); math.Abs(got-want) > 2e-3 {
			t.Fatalf("depth at %v (|p| %g) = %g, want %g", p, l, got, want)
		}
	}
}

func TestTopologyRejectsBadIndex(t *testing.T) {
	if _, err := NewTopology([]int32{0, 1, 9}, 3); err == nil {
		t.Fatal("want an error for vertex 9 of 3")
	}
	top, _ := NewTopology([]int32{0, 1, 2}, 3)
	if _, err := top.Solid(make([]float32, 12), ident); err == nil {
		t.Fatal("want an error for a vertex count change")
	}
}

func TestWorldSample(t *testing.T) {
	co := make([]float32, 30)
	for i := range 10 {
		co[3*i] = float32(i)
	}
	got := World(co, ident, 3)
	if len(got) != 4 || got[1][0] != 3 || got[3][0] != 9 {
		t.Fatalf("got %v", got)
	}
}

// The target in the G21 brief: 100k sampled points against a 50k-triangle
// body for 100 frames, in well under a minute. Each frame refits the
// hierarchy and queries every point, most of them close to the surface.
func TestDepthSpeed(t *testing.T) {
	// A wall-clock check: it fails under -race or on a loaded machine, so
	// it runs only when asked for, like TestCheckIntersectionsSpeedBlender.
	if os.Getenv("BLENDER_MCP_TIMING") == "" {
		t.Skip("timing: set BLENDER_MCP_TIMING=1 to run")
	}
	co, tris := sphere(0.3, 112) // 4*112*112 = 50.2k triangles
	depthSpeed(t, co, tris)
}

// TestDepthSpeedOpen is TestDepthSpeed against the same sphere with an
// eye socket cut in it: open, so every point in its box casts rays.
func TestDepthSpeedOpen(t *testing.T) {
	if os.Getenv("BLENDER_MCP_TIMING") == "" {
		t.Skip("timing: set BLENDER_MCP_TIMING=1 to run")
	}
	co, tris := socketHead(0.3, 112, 0.35, 0.1, false)
	depthSpeed(t, co, tris)
}

func depthSpeed(t *testing.T, co []float32, tris []int32) {
	top, err := NewTopology(tris, len(co)/3)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(3, 4))
	pts := make([][3]float64, 100_000)
	for i := range pts {
		d := [3]float64{r.NormFloat64(), r.NormFloat64(), r.NormFloat64()}
		pts[i] = scale(d, (0.28+r.Float64()*0.1)/norm(d)) // a shell 2 cm in to 8 cm out
	}
	out := make([]float64, len(pts))
	start := time.Now()
	// 10 frames by default to keep the suite quick; DEPTH_FRAMES=100 for
	// the full target.
	frames := 10
	if os.Getenv("DEPTH_FRAMES") != "" {
		frames, _ = strconv.Atoi(os.Getenv("DEPTH_FRAMES"))
	}
	inside := 0
	for f := range frames {
		mw := ident
		mw[0][3] = 0.001 * float64(f)
		s, err := top.Solid(co, mw)
		if err != nil {
			t.Fatal(err)
		}
		s.Depths(pts, out)
		for _, d := range out {
			if d > 0.001 {
				inside++
			}
		}
	}
	el := time.Since(start)
	t.Logf("%d triangles, %d points, %d frames: %v (%v a frame), %d penetrations", len(tris)/3, len(pts), frames, el, el/time.Duration(frames), inside)
	if inside == 0 {
		t.Fatal("expected some points inside")
	}
	if el > time.Duration(frames)*3*time.Second {
		t.Fatalf("too slow: %v", el)
	}
}
