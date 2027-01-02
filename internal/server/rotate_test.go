package server

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

// TestShapeKeyRotateBlink builds an eyeball (radius 12 mm) and an upper-lid
// shell just outside it (a spherical cap, radius 12.5 mm, over its upper
// half), then authors a blink by rotating the lid 40 degrees down about the
// eyeball's centre on the X axis. Every lid vertex in the key stays 12.5 mm
// from the centre, so the lid never cuts into the eyeball, while the same
// region closed by an offset does.
func TestShapeKeyRotateBlink(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	eye := []float64{0.5, -0.1, 1.6}
	const rEye, rLid = 0.012, 0.0125
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Eyeball", "size": rEye, "location": eye,
		"options": map[string]any{"segments": 32, "ring_count": 16}})

	// The lid in local space about the eyeball's centre (the object's origin).
	const seg, rings = 24, 9
	var verts [][]float64
	var faces [][]int
	for j := range rings {
		phi := math.Pi / 2 * float64(j) / float64(rings-1) // 0 at the equator, pi/2 at the top
		for i := range seg {
			a := math.Pi * float64(i) / float64(seg-1) // the front half, -x to +x through -y
			verts = append(verts, []float64{-rLid * math.Cos(phi) * math.Cos(a), -rLid * math.Cos(phi) * math.Sin(a), rLid * math.Sin(phi)})
			if j+1 < rings && i+1 < seg {
				faces = append(faces, []int{j*seg + i, j*seg + i + 1, (j+1)*seg + i + 1, (j+1)*seg + i})
			}
		}
	}
	s.must("blender_create_mesh", map[string]any{"name": "Lid", "vertices": verts, "faces": faces, "location": eye})

	// The region is centred on the top of the lid with a SMOOTH falloff, so
	// the weights (and the angles) vary across the lid.
	region := func(edit map[string]any) []map[string]any {
		op := map[string]any{"center": []float64{eye[0], eye[1] - 0.004, eye[2] + rLid}, "radii": []float64{0.03, 0.03, 0.02}, "falloff": "SMOOTH"}
		for k, v := range edit {
			op[k] = v
		}
		return []map[string]any{op}
	}
	r := s.must("blender_shape_key", map[string]any{"op": "create", "object": "Lid", "name": "Blink",
		"ops": region(map[string]any{"rotate": map[string]any{"axis": []float64{1, 0, 0}, "angle": 40}, "pivot": eye})})
	if asNum(r.json["moved"]) == 0 {
		t.Fatalf("create: %s", r.text)
	}
	s.must("blender_shape_key", map[string]any{"op": "create", "object": "Lid", "name": "BlinkOffset",
		"ops": region(map[string]any{"offset": []float64{0, 0, -0.007}})})

	_, basis, keyed := s.shapeKeyState("Lid", "Blink")
	var most float64
	for i, p := range keyed {
		if d := math.Sqrt(p[0]*p[0] + p[1]*p[1] + p[2]*p[2]); math.Abs(d-rLid) > 1e-6 {
			t.Fatalf("rotated key: lid vertex %d is %.7f from the eye's centre, want %.4f +- 1e-6", i, d, rLid)
		}
		// +40 about +X turns the top of the lid forward (-y) and down; nothing rises.
		if p[2] > basis[i][2]+1e-9 {
			t.Fatalf("vertex %d moved up: %v from %v", i, p, basis[i])
		}
		most = math.Max(most, math.Sqrt((p[1]-basis[i][1])*(p[1]-basis[i][1])+(p[2]-basis[i][2])*(p[2]-basis[i][2])))
	}
	if most < 0.006 {
		t.Errorf("the lid moved at most %.4f m, want a real blink (> 6 mm)", most)
	}

	_, _, offset := s.shapeKeyState("Lid", "BlinkOffset")
	inside := 0
	var least = rLid
	for _, p := range offset {
		d := math.Sqrt(p[0]*p[0] + p[1]*p[1] + p[2]*p[2])
		least = math.Min(least, d)
		if d < rEye {
			inside++
		}
	}
	if inside == 0 {
		t.Errorf("offset closing kept the lid outside the eyeball (closest %.5f); the comparison is not showing anything", least)
	}
	t.Logf("rotate: largest move %.4f m, every vertex on the shell; offset: %d vertices inside the eyeball, closest %.5f m", most, inside, least)
}

// TestSoftDeformRotate turns a scaled, moved slab 90 degrees about a world
// Z axis through a pivot off its centre with soft_deform, checks each vertex
// lands where the rotation puts it (world space through the transform), and
// that rotate is refused with smooth.
func TestSoftDeformRotate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	loc, sc := []float64{3, 1, 0.5}, 2.0
	var verts [][]float64
	var faces [][]int
	const n = 6
	for j := range n {
		for i := range n {
			verts = append(verts, []float64{0.01 * float64(i), 0.01 * float64(j), 0.02})
			if i+1 < n && j+1 < n {
				faces = append(faces, []int{j*n + i, j*n + i + 1, (j+1)*n + i + 1, (j+1)*n + i})
			}
		}
	}
	s.must("blender_create_mesh", map[string]any{"name": "Slab", "vertices": verts, "faces": faces, "location": loc})
	s.must("blender_set_transform", map[string]any{"name": "Slab", "scale": []float64{sc, sc, sc}})
	pivot := []float64{3, 1, 0.5} // the object's origin, a corner of the slab
	r := s.must("blender_soft_deform", map[string]any{"object": "Slab", "ops": []map[string]any{{
		"center": []float64{3.05, 1.05, 0.54}, "radius": 1, "falloff": "CONSTANT",
		"rotate": map[string]any{"axis": []float64{0, 0, 3}, "angle": 90}, "pivot": pivot}}})
	if asNum(r.json["moved"]) != n*n-1 { // the vertex on the axis stays
		t.Fatalf("soft_deform: %s", r.text)
	}
	r = s.must("blender_execute_python", map[string]any{"code": `_result = [list(v.co) for v in bpy.data.objects["Slab"].data.vertices]`})
	for i, v := range r.json["result"].([]any) {
		got := asVec(v)
		p := verts[i]
		want := []float64{-p[1], p[0], p[2]} // 90 degrees about z through the origin, in local space
		if !near(got, want, 1e-6) {
			t.Fatalf("vertex %d at %v, want %v", i, got, want)
		}
	}
	if r := s.call("blender_soft_deform", map[string]any{"object": "Slab", "ops": []map[string]any{{
		"center": pivot, "radius": 1, "smooth": 0.5, "rotate": map[string]any{"axis": []float64{0, 0, 1}, "angle": 10}}}}); !r.isErr || !strings.Contains(r.text, "rotate") {
		t.Errorf("rotate with smooth: %s", r.text)
	}
}
