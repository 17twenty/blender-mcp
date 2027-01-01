package deform

import (
	"math"
	"testing"
)

// TestMaskFalloff: 1 at a region's centre, 0 at and beyond its radius, the
// named falloff in between; mirror_x paints the other side; MAX keeps the
// larger of overlapping regions and ADD sums them, clamped to 1.
func TestMaskFalloff(t *testing.T) {
	co := []float64{
		0, 0, 1, // centre
		0, 0, 1.5, // half way (radius 1)
		0, 0, 2, // on the edge
		0, 0, 3, // outside
		-0.5, 0, 0, // mirror of the second region's centre
	}
	w, err := Mask(co, []Region{{Center: [3]float64{0, 0, 1}, Radius: 1, Falloff: "LINEAR"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []float64{1, 0.5, 0, 0, 0}
	for i := range want {
		if math.Abs(w[i]-want[i]) > 1e-9 {
			t.Fatalf("LINEAR weights %v, want %v", w, want)
		}
	}
	w, _ = Mask(co, []Region{{Center: [3]float64{0, 0, 1}, Radius: 1}}, "")
	if w[0] != 1 || math.Abs(w[1]-0.5) > 1e-9 || w[2] != 0 || w[3] != 0 { // SMOOTH is 0.5 half way
		t.Fatalf("SMOOTH weights %v", w)
	}
	s6 := 0.6
	regions := []Region{
		{Center: [3]float64{0, 0, 1}, Radius: 1, Falloff: "CONSTANT", Strength: &s6},
		{Center: [3]float64{0.5, 0, 0}, Radii: [3]float64{0.2, 0.2, 0.2}, Falloff: "CONSTANT", MirrorX: true},
	}
	if w, _ = Mask(co, regions, "MAX"); w[0] != 0.6 || w[4] != 1 || w[3] != 0 {
		t.Fatalf("MAX/mirror weights %v", w)
	}
	regions[1] = Region{Center: [3]float64{0, 0, 1.2}, Radius: 1, Falloff: "CONSTANT", Strength: &s6}
	if w, _ = Mask(co, regions, "ADD"); math.Abs(w[0]-1) > 1e-9 || math.Abs(w[2]-0.6) > 1e-9 {
		t.Fatalf("ADD weights %v, want clamped sums", w)
	}
	for _, bad := range [][]Region{nil, {{Center: [3]float64{0, 0, 0}}}, {{Radius: 1, Falloff: "WOBBLY"}}} {
		if _, err := Mask(co, bad, ""); err == nil {
			t.Errorf("regions %+v: want an error", bad)
		}
	}
	if _, err := Mask(co, regions, "MULTIPLY"); err == nil {
		t.Error("combine MULTIPLY: want an error")
	}
}
