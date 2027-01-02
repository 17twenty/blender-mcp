package meshcheck

import (
	"math"
	"testing"
)

// A unit cube (corners 0..1) scaled by 2 in X and lifted 3 in Z.
func TestMeasureCube(t *testing.T) {
	var co []float32
	for i := range 8 {
		co = append(co, float32(i&1), float32(i>>1&1), float32(i>>2&1))
	}
	var edges []int32
	for i := range int32(8) {
		for _, bit := range []int32{1, 2, 4} {
			if i&bit == 0 {
				edges = append(edges, i, i|bit)
			}
		}
	}
	m := [4][4]float64{{2, 0, 0, 0}, {0, 1, 0, 0}, {0, 0, 1, 3}, {0, 0, 0, 1}}
	box, secs := Measure(co, edges, m, []float64{3.5, 10})
	if box.Min != [3]float64{0, 0, 3} || box.Max != [3]float64{2, 1, 4} {
		t.Fatalf("box %v", box)
	}
	s := secs[0]
	if s.Hits != 4 || s.Box.Min[0] != 0 || s.Box.Max[0] != 2 || s.Box.Max[1] != 1 {
		t.Fatalf("section %+v", s)
	}
	if secs[1].Hits != 0 || !secs[1].Box.Empty() {
		t.Fatalf("plane above the cube hit %+v", secs[1])
	}
}

// A slanted edge is interpolated, not snapped to a vertex.
func TestMeasureInterpolates(t *testing.T) {
	co := []float32{0, 0, 0, 1, 0, 1}
	id := [4][4]float64{{1, 0, 0, 0}, {0, 1, 0, 0}, {0, 0, 1, 0}, {0, 0, 0, 1}}
	_, secs := Measure(co, []int32{0, 1}, id, []float64{0.25})
	if math.Abs(secs[0].Box.Max[0]-0.25) > 1e-9 {
		t.Fatalf("x at z=0.25: %v", secs[0].Box.Max[0])
	}
}
