package server

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// evalCo returns the evaluated (modifier-, shape-key- and armature-
// deformed) world positions, the Basis positions (local) and the named
// key's positions (local) of obj's mesh at the current frame.
func (s *session) shapeKeyState(obj, key string) (eval, basis, keyed [][]float64) {
	s.t.Helper()
	r := s.must("blender_execute_python", map[string]any{"code": `ob = bpy.data.objects["` + obj + `"]
dg = bpy.context.evaluated_depsgraph_get()
ev = ob.evaluated_get(dg)
me = ev.to_mesh()
kb = ob.data.shape_keys.key_blocks
_result = [[list(ob.matrix_world @ v.co) for v in me.vertices], [list(d.co) for d in kb[0].data], [list(d.co) for d in kb["` + key + `"].data]]
ev.to_mesh_clear()`})
	res, _ := r.json["result"].([]any)
	if len(res) != 3 {
		s.t.Fatalf("got %s", r.text)
	}
	for i, out := range []*[][]float64{&eval, &basis, &keyed} {
		for _, v := range res[i].([]any) {
			*out = append(*out, asVec(v))
		}
	}
	return
}

func near(a, b []float64, tol float64) bool {
	for i := range a {
		if math.Abs(a[i]-b[i]) > tol {
			return false
		}
	}
	return len(a) == len(b)
}

// TestShapeKey authors a key with a soft offset on a sphere moved off the
// origin (world-space regions), checks Basis is untouched, that value 0
// and 1 evaluate to Basis and Basis+offset, keys the value 0 -> 1 -> 0,
// and covers set, list, remove and the error cases.
func TestShapeKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Ball", "size": 0.5, "location": []float64{2, 0, 1},
		"options": map[string]any{"segments": 32, "ring_count": 16}})
	s.must("blender_execute_python", map[string]any{"code": `ob = bpy.data.objects["Ball"]
m = ob.modifiers.new("Sub", "SUBSURF"); m.levels = 1
bpy.context.view_layer.objects.active = ob
bpy.ops.object.modifier_apply(modifier="Sub")
_result = len(ob.data.vertices)`})

	// No keys yet: list says so.
	if r := s.must("blender_shape_key", map[string]any{"op": "list", "object": "Ball"}); len(r.json["keys"].([]any)) != 0 {
		t.Fatalf("list on a keyless mesh: %s", r.text)
	}
	r := s.must("blender_execute_python", map[string]any{"code": `_result = [list(v.co) for v in bpy.data.objects["Ball"].data.vertices]`})
	var orig [][]float64
	pole := 0
	for i, v := range r.json["result"].([]any) {
		orig = append(orig, asVec(v))
		if orig[i][2] > orig[pole][2] {
			pole = i
		}
	}
	top := []float64{orig[pole][0] + 2, orig[pole][1], orig[pole][2] + 1} // the north pole, world space
	off := []float64{0, 0.004, -0.004}
	r = s.must("blender_shape_key", map[string]any{"op": "create", "object": "Ball", "name": "Dent",
		"ops": []map[string]any{{"center": top, "radius": 0.2, "offset": off, "falloff": "SMOOTH"}}})
	if asNum(r.json["moved"]) == 0 || r.json["relative_key"] != "Basis" || r.json["basis_created"] != true {
		t.Fatalf("create: %s", r.text)
	}

	eval, basis, keyed := s.shapeKeyState("Ball", "Dent")
	// Basis is the mesh as it was: the edit went into the key only.
	for i := range basis {
		if !near(basis[i], orig[i], 0) {
			t.Fatalf("basis vertex %d moved: %v, was %v", i, basis[i], orig[i])
		}
	}
	// Value 0 (a new key's default): the evaluated mesh is Basis.
	for i := range eval {
		w := []float64{basis[i][0] + 2, basis[i][1], basis[i][2] + 1}
		if !near(eval[i], w, 1e-5) {
			t.Fatalf("value 0: vertex %d evaluates to %v, basis %v", i, eval[i], w)
		}
	}
	// The key itself: the pole (at the centre) moved by the whole offset,
	// a vertex outside the radius not at all.
	if d := []float64{keyed[pole][0] - basis[pole][0], keyed[pole][1] - basis[pole][1], keyed[pole][2] - basis[pole][2]}; !near(d, off, 1e-6) {
		t.Fatalf("pole moved %v in the key, want %v", d, off)
	}

	r = s.must("blender_shape_key", map[string]any{"op": "set", "object": "Ball", "name": "Dent", "value": 1, "slider_max": 2})
	eval, _, _ = s.shapeKeyState("Ball", "Dent")
	want := []float64{basis[pole][0] + 2 + off[0], basis[pole][1] + off[1], basis[pole][2] + 1 + off[2]}
	if !near(eval[pole], want, 1e-5) {
		t.Fatalf("value 1: pole evaluates to %v, want %v", eval[pole], want)
	}
	for i := range eval {
		if basis[i][2] < 0 && !near(eval[i], []float64{basis[i][0] + 2, basis[i][1], basis[i][2] + 1}, 1e-5) {
			t.Fatalf("value 1: southern vertex %d moved", i)
		}
	}

	// Key 0 -> 1 -> 0 over frames 1, 11, 21, LINEAR.
	r = s.must("blender_shape_key", map[string]any{"op": "keyframe", "object": "Ball", "name": "Dent", "interpolation": "LINEAR",
		"keyframes": []map[string]any{{"frame": 1, "value": 0}, {"frame": 11, "value": 1}, {"frame": 21, "value": 0}}})
	if asNum(r.json["interpolation_set"]) != 3 {
		t.Fatalf("keyframe: %s", r.text)
	}
	for _, c := range []struct {
		f int
		v float64
	}{{1, 0}, {3, 0.2}, {6, 0.5}, {11, 1}, {16, 0.5}, {21, 0}} {
		s.must("blender_execute_python", map[string]any{"code": fmt.Sprintf("bpy.context.scene.frame_set(%d)", c.f)})
		r := s.must("blender_shape_key", map[string]any{"op": "list", "object": "Ball"})
		ks := r.json["keys"].([]any)
		got := asNum(ks[1].(map[string]any)["value"])
		if math.Abs(got-c.v) > 1e-4 {
			t.Errorf("frame %v: value %v, want %v", c.f, got, c.v)
		}
	}
	r = s.must("blender_shape_key", map[string]any{"op": "list", "object": "Ball"})
	k := r.json["keys"].([]any)[1].(map[string]any)
	if k["name"] != "Dent" || asNum(k["slider_max"]) != 2 || k["relative_key"] != "Basis" {
		t.Fatalf("list: %s", r.text)
	}

	// from_object: a same-topology copy, squashed.
	s.must("blender_execute_python", map[string]any{"code": `src = bpy.data.objects["Ball"]
me = bpy.data.meshes.new("Squash"); me.from_pydata([(v.co.x, v.co.y, v.co.z * 0.5) for v in src.data.vertices], [], [])
bpy.context.scene.collection.objects.link(bpy.data.objects.new("Squash", me))`})
	r = s.must("blender_shape_key", map[string]any{"op": "create", "object": "Ball", "name": "Squash", "from_object": "Squash"})
	_, basis, keyed = s.shapeKeyState("Ball", "Squash")
	if !near(keyed[pole], []float64{basis[pole][0], basis[pole][1], basis[pole][2] * 0.5}, 1e-6) {
		t.Fatalf("from_object: pole %v", keyed[pole])
	}

	// Errors.
	s.must("blender_create_object", map[string]any{"type": "EMPTY", "name": "Dummy"})
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"op": "bend", "object": "Ball"}, "op"},
		{map[string]any{"op": "create", "object": "Ball", "name": "Dent"}, "already"},
		{map[string]any{"op": "create", "object": "Ball"}, "name"},
		{map[string]any{"op": "create", "object": "Squash", "name": "K", "from_object": "Nope"}, "Nope"},
		{map[string]any{"op": "create", "object": "Ball", "name": "K2", "relative_key": "Nope"}, "Nope"},
		{map[string]any{"op": "create", "object": "Ball", "name": "K3", "vertex_group": "Lids"}, "Lids"},
		{map[string]any{"op": "set", "object": "Ball", "name": "Nope", "value": 1}, "Nope"},
		{map[string]any{"op": "keyframe", "object": "Ball", "name": "Dent"}, "keyframes"},
		{map[string]any{"op": "remove", "object": "Ball", "name": "Basis"}, "Basis"},
		{map[string]any{"op": "list", "object": "Dummy"}, "EMPTY"},
	} {
		r := s.call("blender_shape_key", c.args)
		if !r.isErr || !strings.Contains(r.text, c.want) {
			t.Errorf("%v: want an error mentioning %q, got %s", c.args, c.want, r.text)
		}
	}
	// A from_object with a different vertex count.
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "Box"})
	if r := s.call("blender_shape_key", map[string]any{"op": "create", "object": "Ball", "name": "K4", "from_object": "Box"}); !r.isErr || !strings.Contains(r.text, "vertices") {
		t.Errorf("from_object with other topology: %s", r.text)
	}

	s.must("blender_shape_key", map[string]any{"op": "remove", "object": "Ball", "name": "Squash"})
	r = s.must("blender_shape_key", map[string]any{"op": "list", "object": "Ball"})
	if n := len(r.json["keys"].([]any)); n != 2 {
		t.Fatalf("after remove: %s", r.text)
	}
}

// TestShapeKeySkinned puts a key on an armature-skinned mesh: the key's
// offset is applied first and the armature still moves the result.
func TestShapeKeySkinned(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Head", "size": 0.5, "location": []float64{0, 0, 1}})
	s.must("blender_execute_python", map[string]any{"code": `ob = bpy.data.objects["Head"]
arm = bpy.data.armatures.new("Rig")
rig = bpy.data.objects.new("Rig", arm)
bpy.context.scene.collection.objects.link(rig)
bpy.context.view_layer.objects.active = rig
bpy.ops.object.mode_set(mode="EDIT")
b = arm.edit_bones.new("neck"); b.head = (0, 0, 0); b.tail = (0, 0, 1)
bpy.ops.object.mode_set(mode="OBJECT")
vg = ob.vertex_groups.new(name="neck"); vg.add(list(range(len(ob.data.vertices))), 1.0, "REPLACE")
ob.modifiers.new("Armature", "ARMATURE").object = rig
_result = True`})
	top := []float64{0, 0, 1.5}
	off := []float64{0.01, 0, 0}
	s.must("blender_shape_key", map[string]any{"op": "create", "object": "Head", "name": "Nudge", "vertex_group": "neck",
		"ops": []map[string]any{{"center": top, "radius": 0.1, "offset": off}}})
	s.must("blender_shape_key", map[string]any{"op": "set", "object": "Head", "name": "Nudge", "value": 1})
	// Pose the bone: its local +y is world +z, so this lifts the head 0.5 m.
	s.must("blender_execute_python", map[string]any{"code": `bpy.data.objects["Rig"].pose.bones["neck"].location = (0, 0.5, 0)
bpy.context.view_layer.update()`})
	eval, basis, keyed := s.shapeKeyState("Head", "Nudge")
	moved := 0
	for i := range eval {
		want := []float64{keyed[i][0], keyed[i][1], keyed[i][2] + 1 + 0.5}
		if !near(eval[i], want, 1e-5) {
			t.Fatalf("vertex %d evaluates to %v, want key %v + armature lift = %v", i, eval[i], keyed[i], want)
		}
		if !near(keyed[i], basis[i], 1e-9) {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("the key moved nothing")
	}
}
