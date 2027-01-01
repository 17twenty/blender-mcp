package server

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

// TestSoftDeformSmooth builds a tube with a hard step in its radius (a
// forearm meeting a hand), moved and scaled so the edit goes through the
// object's transform, and smooths a band round the step with
// blender_soft_deform. The step between neighbouring rings inside the
// band has to drop, vertices outside the band have to keep their exact
// float32 coordinates, and the mesh keeps its vertex, edge and face counts.
func TestSoftDeformSmooth(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)

	const seg, rings, dz = 16, 41, 0.005 // local units; the object is scaled 2x
	var verts [][]float64
	var faces [][]int
	for j := range rings {
		z := dz * float64(j-rings/2)
		r := 0.030
		if j >= rings/2 {
			r = 0.036
		}
		for i := range seg {
			a := 2 * math.Pi * float64(i) / float64(seg)
			verts = append(verts, []float64{r * math.Cos(a), r * math.Sin(a), z})
			if j+1 < rings {
				faces = append(faces, []int{j*seg + i, j*seg + (i+1)%seg, (j+1)*seg + (i+1)%seg, (j+1)*seg + i})
			}
		}
	}
	s.must("blender_create_mesh", map[string]any{"name": "Wrist", "vertices": verts, "faces": faces, "location": []float64{5, 0, 1}})
	s.must("blender_set_transform", map[string]any{"name": "Wrist", "scale": []float64{2, 2, 2}})

	read := func() (co [][]float64, counts []float64) {
		r := s.must("blender_execute_python", map[string]any{"code": `me = bpy.data.objects["Wrist"].data
_result = [[list(v.co) for v in me.vertices], [len(me.vertices), len(me.edges), len(me.polygons)]]`})
		res, _ := r.json["result"].([]any)
		if len(res) != 2 {
			t.Fatalf("got %s", r.text)
		}
		for _, v := range res[0].([]any) {
			co = append(co, asVec(v))
		}
		return co, asVec(res[1])
	}
	radii := func(co [][]float64) []float64 {
		out := make([]float64, rings)
		for v, p := range co {
			out[v/seg] += math.Hypot(p[0], p[1]) / seg
		}
		return out
	}
	before, n0 := read()

	// World space: the step is at (5, 0, 1); the band is z 1 +- 0.1 m
	// (local +-5 cm, rings 10..30), wide enough to take the whole girth.
	r := s.must("blender_soft_deform", map[string]any{"object": "Wrist", "ops": []map[string]any{
		{"center": []float64{5, 0, 1}, "radii": []float64{0.2, 0.2, 0.1}, "smooth": 0.5, "iterations": 20},
	}})
	if asNum(r.json["moved"]) == 0 {
		t.Fatalf("nothing moved: %s", r.text)
	}
	after, n1 := read()

	for i := range n0 {
		if n0[i] != n1[i] {
			t.Fatalf("vertex/edge/face counts %v -> %v", n0, n1)
		}
	}
	rb, ra := radii(before), radii(after)
	var was, worst float64
	for j := 15; j < 25; j++ { // the inner half of the band, local |z| <= 2.5 cm
		was = math.Max(was, math.Abs(rb[j+1]-rb[j]))
		worst = math.Max(worst, math.Abs(ra[j+1]-ra[j]))
	}
	t.Logf("largest ring-to-ring step (local) %.2f mm -> %.2f mm", was*1e3, worst*1e3)
	if worst > 0.0015 {
		t.Errorf("largest ring-to-ring step after smoothing %.2f mm, want <= 1.5 mm (was %.2f)", worst*1e3, was*1e3)
	}
	if shrink := (rb[12] - ra[12]) / rb[12]; math.Abs(shrink) > 0.01 {
		t.Errorf("ring 12 radius changed %.1f%% (the default smoothing should keep the girth)", shrink*100)
	}
	for v := range before {
		if math.Abs(before[v][2]) < 0.05 {
			continue
		}
		for k := range 3 {
			if before[v][k] != after[v][k] {
				t.Fatalf("vertex %d outside the band changed %v -> %v", v, before[v], after[v])
			}
		}
	}

	for _, tc := range []struct {
		op   map[string]any
		want string
	}{
		{map[string]any{"center": []float64{5, 0, 1}, "radius": 0.2, "smooth": 2}, "smooth"},
		{map[string]any{"center": []float64{5, 0, 1}, "radius": 0.2, "smooth": 0.5, "offset": []float64{0, 0, 0.1}}, "offset"},
	} {
		if r := s.call("blender_soft_deform", map[string]any{"object": "Wrist", "ops": []map[string]any{tc.op}}); !r.isErr || !strings.Contains(r.text, tc.want) {
			t.Errorf("%v: want an error mentioning %q, got %s", tc.op, tc.want, r.text)
		}
	}
}
