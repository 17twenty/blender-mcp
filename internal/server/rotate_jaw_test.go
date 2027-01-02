package server

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/17twenty/blender-mcp/internal/deform"
)

// TestShapeKeyRotateJaw: a lower jaw (a subdivided box) hangs below and in
// front of its hinge at the "ear", which sits behind and above the box. A
// shape key opens it 20 degrees about the X axis through the hinge with a
// SMOOTH region centred on the chin. Vertices next to the hinge barely
// move, each chin vertex turns by 20 x its weight about the hinge keeping
// its distance to it, and with the key at 0 the mesh is the rest pose.
func TestShapeKeyRotateJaw(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	loc := []float64{0.2, -0.3, 1.5}
	// Local box: x -0.05..0.05, y -0.10 (chin, front) .. 0 (back), z -0.03..0.
	py(s, `import bmesh
me = bpy.data.meshes.new("Jaw")
bm = bmesh.new()
bmesh.ops.create_cube(bm, size=1)
bmesh.ops.subdivide_edges(bm, edges=bm.edges[:], cuts=7, use_grid_fill=True)
for v in bm.verts:
    v.co.x = v.co.x * 0.1
    v.co.y = v.co.y * 0.1 - 0.05
    v.co.z = v.co.z * 0.03 - 0.015
bm.to_mesh(me)
bm.free()
ob = bpy.data.objects.new("Jaw", me)
ob.location = (0.2, -0.3, 1.5)
bpy.context.scene.collection.objects.link(ob)
bpy.context.view_layer.update()
_result = len(me.vertices)`, nil)

	hinge := []float64{loc[0], loc[1] + 0.02, loc[2] + 0.02}
	chin := []float64{loc[0], loc[1] - 0.10, loc[2] - 0.015}
	radii := [3]float64{0.2, 0.1, 0.2}
	const angle = 20.0
	r := s.must("blender_shape_key", map[string]any{"op": "create", "object": "Jaw", "name": "JawOpen",
		"ops": []map[string]any{{"center": chin, "radii": radii, "falloff": "SMOOTH",
			"rotate": map[string]any{"axis": []float64{1, 0, 0}, "angle": angle}, "pivot": hinge}}})
	if asNum(r.json["moved"]) == 0 {
		t.Fatalf("create: %s", r.text)
	}

	_, basis, keyed := s.shapeKeyState("Jaw", "JawOpen")
	// The expected weights, from the same falloff over the rest world positions.
	world := make([]float64, 0, 3*len(basis))
	for _, p := range basis {
		world = append(world, p[0]+loc[0], p[1]+loc[1], p[2]+loc[2])
	}
	w, err := deform.Mask(world, []deform.Region{{Center: [3]float64(chin), Radii: radii, Falloff: "SMOOTH"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	pv := []float64{hinge[0] - loc[0], hinge[1] - loc[1], hinge[2] - loc[2]} // the hinge in local space
	var hingeMost, chinLeast float64 = 0, math.Inf(1)
	chinN := 0
	for i, p := range basis {
		q := keyed[i]
		move := math.Sqrt((q[0]-p[0])*(q[0]-p[0]) + (q[1]-p[1])*(q[1]-p[1]) + (q[2]-p[2])*(q[2]-p[2]))
		if math.Abs(q[0]-p[0]) > 1e-7 {
			t.Fatalf("vertex %d moved along the hinge axis: %v -> %v", i, p, q)
		}
		if p[1] > -0.02 { // the back two rows next to the hinge (y 0 and -0.0125)
			hingeMost = math.Max(hingeMost, move)
		}
		if p[1] < -0.10+1e-6 { // the chin (front face)
			chinN++
			chinLeast = math.Min(chinLeast, move)
			ay, az := p[1]-pv[1], p[2]-pv[2]
			by, bz := q[1]-pv[1], q[2]-pv[2]
			if d0, d1 := math.Hypot(ay, az), math.Hypot(by, bz); math.Abs(d1-d0) > 1e-6 {
				t.Errorf("chin vertex %d: distance to the hinge %.7f -> %.7f", i, d0, d1)
			}
			got := math.Atan2(ay*bz-az*by, ay*by+az*bz) * 180 / math.Pi
			if math.Abs(got-angle*w[i]) > 1e-3 {
				t.Errorf("chin vertex %d turned %.4f degrees about the hinge, want 20 x weight %.4f = %.4f", i, got, w[i], angle*w[i])
			}
			if q[2] > p[2] {
				t.Errorf("chin vertex %d rose: %v -> %v; opening should drop the chin", i, p, q)
			}
		}
	}
	if chinN == 0 {
		t.Fatal("no chin vertices found")
	}
	if hingeMost > 0.001 {
		t.Errorf("vertices next to the hinge moved up to %.5f m, want < 1 mm", hingeMost)
	}
	if chinLeast < 0.02 {
		t.Errorf("the chin moved only %.4f m, want an open jaw (> 2 cm)", chinLeast)
	}

	// The rest pose: with the key at 0 the evaluated mesh is the Basis.
	s.must("blender_set", map[string]any{"path": `bpy.data.objects["Jaw"].data.shape_keys.key_blocks["JawOpen"]`, "values": map[string]any{"value": 0}})
	eval, _, _ := s.shapeKeyState("Jaw", "JawOpen")
	for i, e := range eval {
		if want := []float64{basis[i][0] + loc[0], basis[i][1] + loc[1], basis[i][2] + loc[2]}; !near(e, want, 1e-6) {
			t.Fatalf("key at 0: vertex %d at %v, want the rest %v", i, e, want)
		}
	}
	t.Logf("%d vertices; hinge strip moved at most %.5f m; %d chin vertices moved at least %.4f m", len(basis), hingeMost, chinN, chinLeast)
}
