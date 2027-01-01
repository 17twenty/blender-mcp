package deform

import (
	"math"
	"strings"
	"testing"
)

func grid() []float64 {
	var co []float64
	for x := -10; x <= 10; x++ {
		for z := -10; z <= 10; z++ {
			co = append(co, float64(x)*0.01, 0, float64(z)*0.01)
		}
	}
	return co
}

func TestOffsetFalloff(t *testing.T) {
	co := grid()
	moved, most, err := Apply(co, nil, []Op{{Center: [3]float64{0, 0, 0}, Radius: 0.05, Offset: [3]float64{0, -0.01, 0}}})
	if err != nil {
		t.Fatal(err)
	}
	// centre moves the full offset, the edge of the region not at all, outside untouched
	idx := func(x, z int) int { return ((x+10)*21 + (z + 10)) * 3 }
	if c := co[idx(0, 0)+1]; math.Abs(c+0.01) > 1e-12 {
		t.Errorf("centre y %v, want -0.01", c)
	}
	if e := co[idx(5, 0)+1]; e != 0 {
		t.Errorf("edge y %v, want 0", e)
	}
	if mid := co[idx(2, 0)+1]; !(mid < 0 && mid > -0.01) {
		t.Errorf("halfway y %v, want a partial move", mid)
	}
	if co[idx(9, 9)+1] != 0 {
		t.Error("outside moved")
	}
	if moved == 0 || math.Abs(most-0.01) > 1e-12 {
		t.Errorf("moved %d most %v", moved, most)
	}
}

func TestScaleAndMirror(t *testing.T) {
	co := grid()
	idx := func(x, z int) int { return ((x+10)*21 + (z + 10)) * 3 }
	// narrow a region centred at x = 0.05, mirrored: both sides pull in toward their centres
	_, _, err := Apply(co, nil, []Op{{Center: [3]float64{0.05, 0, 0}, Radii: [3]float64{0.04, 1, 0.04}, Scale: [3]float64{0.5, 1, 1}, Falloff: "CONSTANT", MirrorX: true}})
	if err != nil {
		t.Fatal(err)
	}
	if x := co[idx(7, 0)]; math.Abs(x-0.06) > 1e-12 {
		t.Errorf("right side x %v, want 0.06 (0.07 halfway to 0.05)", x)
	}
	if x := co[idx(-7, 0)]; math.Abs(x+0.06) > 1e-12 {
		t.Errorf("mirrored side x %v, want -0.06", x)
	}
}

func TestErrors(t *testing.T) {
	for _, op := range []Op{{Center: [3]float64{}, Radius: 0}, {Center: [3]float64{}, Radius: 1, Falloff: "BOUNCY"}} {
		if _, _, err := Apply(grid(), nil, []Op{op}); err == nil || !strings.ContainsAny(err.Error(), "rf") {
			t.Errorf("%+v: want an error, got %v", op, err)
		}
	}
}
