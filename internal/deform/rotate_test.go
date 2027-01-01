package deform

import (
	"math"
	"strings"
	"testing"
)

func dist(a, b []float64) float64 {
	return math.Sqrt((a[0]-b[0])*(a[0]-b[0]) + (a[1]-b[1])*(a[1]-b[1]) + (a[2]-b[2])*(a[2]-b[2]))
}

// rotX rotates p about the X axis through c by deg degrees.
func rotX(p, c []float64, deg float64) []float64 {
	s, k := math.Sincos(deg * math.Pi / 180)
	y, z := p[1]-c[1], p[2]-c[2]
	return []float64{p[0], c[1] + y*k - z*s, c[2] + y*s + z*k}
}

func pivot(x, y, z float64) *[3]float64 { return &[3]float64{x, y, z} }

// A vertex at the pivot stays put; at full weight every vertex keeps its
// distance to the pivot and turns by the whole angle.
func TestRotateFullWeight(t *testing.T) {
	c := []float64{0.01, 0.02, -0.03}
	co := []float64{c[0], c[1], c[2]}
	for i := range 40 {
		a := float64(i) * 0.7
		r := 0.002 + 0.0003*float64(i)
		co = append(co, c[0]+r*math.Cos(a)*math.Sin(a*1.3), c[1]+r*math.Sin(a)*math.Sin(a*1.3), c[2]+r*math.Cos(a*1.3))
	}
	orig := append([]float64(nil), co...)
	_, _, err := Apply(co, nil, []Op{{Center: [3]float64(c), Radius: 1, Falloff: "CONSTANT",
		Rotate: &Rotation{Axis: [3]float64{2, 0, 0}, Angle: 40}}})
	if err != nil {
		t.Fatal(err)
	}
	if d := dist(co[0:3], c); d != 0 {
		t.Errorf("the vertex at the pivot moved %v", d)
	}
	for i := 3; i < len(co); i += 3 {
		p, o := co[i:i+3], orig[i:i+3]
		if d := dist(p, c) - dist(o, c); math.Abs(d) > 1e-9 {
			t.Fatalf("vertex %d: distance to the pivot changed by %v", i/3, d)
		}
		if d := dist(p, rotX(o, c, 40)); d > 1e-12 {
			t.Fatalf("vertex %d at %v, want %v", i/3, p, rotX(o, c, 40))
		}
	}
}

// With a LINEAR falloff a vertex halfway to the region's edge turns by half
// the angle; an explicit pivot away from the centre is honoured.
func TestRotateHalfWeightAndPivot(t *testing.T) {
	pv := []float64{0, 0, -0.5}
	p := []float64{0.5, 0, 0} // half the radius from the centre (origin)
	co := append([]float64(nil), p...)
	_, _, err := Apply(co, nil, []Op{{Center: [3]float64{}, Radius: 1, Falloff: "LINEAR", Pivot: pivot(pv[0], pv[1], pv[2]),
		Rotate: &Rotation{Axis: [3]float64{0, 1, 0}, Angle: 60}}})
	if err != nil {
		t.Fatal(err)
	}
	// 30 degrees about +Y through pv: x' = x cos + z sin, z' = -x sin + z cos (relative)
	s, k := math.Sincos(math.Pi / 6)
	want := []float64{0.5*k + 0.5*s, 0, -0.5 + (-0.5*s + 0.5*k)}
	if d := dist(co, want); d > 1e-12 {
		t.Errorf("half weight: at %v, want %v (30 of 60 degrees)", co, want)
	}
	if d := dist(co, pv) - dist(p, pv); math.Abs(d) > 1e-12 {
		t.Errorf("distance to the pivot changed by %v", d)
	}
}

// mirror_x applies the reflected rotation on the other side: the pivot's x
// and the axis' y and z flip sign, so the mirrored vertex lands on the
// mirror image of the rotated one.
func TestRotateMirror(t *testing.T) {
	op := Op{Center: [3]float64{0.3, 0.1, 0}, Radius: 0.2, Falloff: "SMOOTH", MirrorX: true, Pivot: pivot(0.3, 0, 0.05),
		Rotate: &Rotation{Axis: [3]float64{1, 2, 3}, Angle: 35}}
	p := []float64{0.35, 0.15, 0.03}
	co := []float64{p[0], p[1], p[2], -p[0], p[1], p[2]}
	if _, _, err := Apply(co, nil, []Op{op}); err != nil {
		t.Fatal(err)
	}
	if co[0] == p[0] && co[1] == p[1] && co[2] == p[2] {
		t.Fatal("the right-side vertex did not move")
	}
	if want := []float64{-co[0], co[1], co[2]}; dist(co[3:6], want) > 1e-12 {
		t.Errorf("mirrored vertex at %v, want %v (the mirror of %v)", co[3:6], want, co[0:3])
	}
}

// Rotation and offset/scale in one op: rotate first, then scale and offset
// by the same weight.
func TestRotateThenOffset(t *testing.T) {
	co := []float64{0, 1, 0}
	_, _, err := Apply(co, nil, []Op{{Center: [3]float64{}, Radius: 5, Falloff: "CONSTANT",
		Rotate: &Rotation{Axis: [3]float64{0, 0, 1}, Angle: 90}, Offset: [3]float64{0, 0, 1}, Scale: [3]float64{2, 1, 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []float64{-2, 0, 1}; dist(co, want) > 1e-12 {
		t.Errorf("at %v, want %v", co, want)
	}
}

func TestRotateErrors(t *testing.T) {
	for _, c := range []struct {
		op   Op
		want string
	}{
		{Op{Center: [3]float64{}, Radius: 1, Rotate: &Rotation{Angle: 10}}, "axis"},
		{Op{Center: [3]float64{}, Radius: 1, Rotate: &Rotation{Axis: [3]float64{1, 0, 0}, Angle: 10}, Smooth: 0.5}, "rotate"},
		{Op{Center: [3]float64{}, Radius: 1, Pivot: pivot(0, 0, 0), Offset: [3]float64{1, 0, 0}}, "pivot"},
	} {
		if _, _, err := Apply(grid(), nil, []Op{c.op}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: want an error about %s, got %v", c.op, c.want, err)
		}
	}
}
