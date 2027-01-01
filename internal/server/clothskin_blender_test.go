package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// skirtScene builds a skinned tube "skirt" (radius 0.3, z 0.2..1.0, rings
// every 0.1 m) on a two-bone rig: "hip" holds the waistband, "thigh" the
// hem, blended over z 0.6..0.9. The hip is keyed to swing along x over
// frames 1..24, and a collision "Body" cylinder rides on it inside the
// skirt.
func skirtScene(s *session) {
	s.must("blender_create_armature", map[string]any{"name": "SkirtRig", "bones": []map[string]any{
		{"name": "hip", "head": []float64{0, 0, 1}, "tail": []float64{0, 0, 1.4}},
		{"name": "thigh", "head": []float64{0, 0, 1}, "tail": []float64{0, 0, 0.2}, "parent": "hip"},
	}})
	s.must("blender_execute_python", map[string]any{"code": `import math
rig = bpy.data.objects["SkirtRig"]
vs, fs = [], []
for r in range(9):
    for k in range(16):
        a = 2*math.pi*k/16
        vs.append((0.3*math.cos(a), 0.3*math.sin(a), 0.2 + 0.1*r))
for r in range(8):
    for k in range(16):
        fs.append((r*16+k, r*16+(k+1)%16, (r+1)*16+(k+1)%16, (r+1)*16+k))
me = bpy.data.meshes.new("Skirt")
me.from_pydata(vs, [], fs)
o = bpy.data.objects.new("Skirt", me)
bpy.context.scene.collection.objects.link(o)
gh, gt = o.vertex_groups.new(name="hip"), o.vertex_groups.new(name="thigh")
for i, v in enumerate(vs):
    w = min(1, max(0, (v[2] - 0.6) / 0.3))
    if w > 0: gh.add([i], w, "REPLACE")
    if w < 1: gt.add([i], 1 - w, "REPLACE")
o.parent = rig
o.modifiers.new("Armature", "ARMATURE").object = rig
bpy.ops.mesh.primitive_cylinder_add(radius=0.2, depth=0.7, location=(0, 0, 0.65))
body = bpy.context.active_object
body.name = "Body"
mw = body.matrix_world.copy()
body.parent, body.parent_type, body.parent_bone = rig, "BONE", "hip"
bpy.context.view_layer.update()
body.matrix_world = mw
pb = rig.pose.bones["hip"]
for f, x in ((1, 0), (8, 0.5), (16, -0.5), (24, 0)):
    pb.location = (0, 0, 0)
    # the hip bone's local y is world z; its local x is world x
    pb.location[0] = x
    pb.keyframe_insert("location", frame=f)
sc = bpy.context.scene
sc.frame_start, sc.frame_end = 1, 24
sc.frame_set(1)`})
}

// skirtPositions is the evaluated world position of every skirt vertex at
// each frame, in the order given, plus (for the top ring) where the
// armature alone puts it.
func skirtPositions(s *session, frames ...int) (cloth [][][3]float64, skin [][][3]float64) {
	fr, _ := json.Marshal(frames)
	var got [][2][][3]float64
	py(s, `sc = bpy.context.scene
rig = bpy.data.objects["SkirtRig"]
o = bpy.data.objects["Skirt"]
out = []
for f in `+string(fr)+`:
    sc.frame_set(f)
    dg = bpy.context.evaluated_depsgraph_get()
    e = o.evaluated_get(dg)
    pb = rig.pose.bones["hip"]
    m = o.matrix_world @ pb.matrix @ pb.bone.matrix_local.inverted()
    out.append([[list(e.matrix_world @ v.co) for v in e.data.vertices], [list(m @ v.co) for v in o.data.vertices]])
_result = out`, &got)
	for _, g := range got {
		cloth, skin = append(cloth, g[0]), append(skin, g[1])
	}
	return cloth, skin
}

// py runs code and decodes its _result into out.
func py(s *session, code string, out any) string {
	s.t.Helper()
	r := s.must("blender_execute_python", map[string]any{"code": code})
	var env struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(r.text), &env); err != nil {
		s.t.Fatalf("%v: %.300s", err, r.text)
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			s.t.Fatalf("%v: %.300s", err, r.text)
		}
	}
	return string(env.Result)
}

// ringWeights reads the Skirt's cloth pin weight on each ring, bottom up.
const ringWeights = `o = bpy.data.objects["Skirt"]
c = o.modifiers["Cloth"].settings
g = o.vertex_groups.get(c.vertex_group_mass)
def w(v):
    for e in v.groups:
        if g is not None and e.group == g.index: return round(e.weight, 3)
    return 0
_result = {"group": c.vertex_group_mass, "by_ring": [w(o.data.vertices[r*16]) for r in range(9)]}`

var allFrames = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24}

func maxDiff(a, b [][3]float64) float64 {
	d := 0.0
	for i := range a {
		for k := range 3 {
			d = math.Max(d, math.Abs(a[i][k]-b[i][k]))
		}
	}
	return d
}

// TestClothPinOnSkinnedSkirt: cloth on an armature-skinned skirt, pinned
// at the waist by a height gradient, with a collision body. The cloth must
// come after the armature, the pinned waist follow the bone exactly and
// the free hem lag.
func TestClothPinOnSkinnedSkirt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	skirtScene(s)

	s.must("blender_add_physics", map[string]any{"object": "Body", "type": "COLLISION"})
	add := s.must("blender_add_physics", map[string]any{"object": "Skirt", "type": "CLOTH", "preset": "COTTON",
		"pin": map[string]any{"above_z": 0.8, "falloff": 0.2}})
	t.Logf("add_physics: %s", add.text)

	if mods := py(s, `_result = [m.type for m in bpy.data.objects["Skirt"].modifiers]`, nil); mods != `["ARMATURE","CLOTH"]` {
		t.Errorf("the cloth should come after the armature: %s", mods)
	}
	// The pin group: 1 from z 0.8 up (the top three rings), fading to 0 at
	// z 0.6 and below.
	var pg struct {
		Group  string    `json:"group"`
		ByRing []float64 `json:"by_ring"`
	}
	pin := py(s, ringWeights, &pg)
	want := []float64{0, 0, 0, 0, 0, 0.5, 1, 1, 1}
	if len(pg.ByRing) != 9 {
		t.Fatalf("no pin group on the cloth: %s", pin)
	}
	for i, w := range want {
		if math.Abs(pg.ByRing[i]-w) > 0.02 {
			t.Errorf("ring %d (z %.1f): pin weight %.3f, want %.2f: %s", i, 0.2+0.1*float64(i), pg.ByRing[i], w, pin)
		}
	}

	// By the skin weights of a bone, times a hard height cut: the hip's
	// weights (0.333 at z 0.7 up to 1 at z 0.9), nothing below z 0.65.
	py(s, `o = bpy.data.objects["Skirt"]
c = o.copy(); c.data = o.data.copy(); c.name = "Skirt2"
c.modifiers.remove(c.modifiers["Cloth"])
bpy.context.scene.collection.objects.link(c)`, nil)
	r := s.must("blender_add_physics", map[string]any{"object": "Skirt2", "type": "CLOTH", "pin": map[string]any{"bones": []string{"hip"}, "above_z": 0.65}})
	var pg2 struct {
		ByRing []float64 `json:"by_ring"`
	}
	py(s, strings.ReplaceAll(ringWeights, `"Skirt"`, `"Skirt2"`), &pg2)
	if p, _ := r.json["pinned"].(float64); p != 64 || fmt.Sprint(pg2.ByRing) != "[0 0 0 0 0 0.333 0.667 1 1]" {
		t.Errorf("pin by the hip bone above z 0.65: %s, weights by ring %v", r.text, pg2.ByRing)
	}
	py(s, `bpy.data.objects.remove(bpy.data.objects["Skirt2"])`, nil)

	// frame_end defaults to the scene's.
	t.Logf("simulate: %s", s.must("blender_simulate", map[string]any{}).text)
	seq, skin := skirtPositions(s, allFrames...)
	top := func(p [][3]float64) [][3]float64 { return p[6*16:] } // z 0.8..1.0: weight 1
	hem := func(p [][3]float64) [][3]float64 { return p[:16] }
	// The hip eases out to x 0.5 at frame 8, over to -0.5 at 16 and back
	// to 0 at 24: the waist rides it exactly, and the hem's inertia carries
	// it the other way to each change of direction (-x as the hip sets
	// off at frame 3, +x as it turns back at 9, -x again at 16).
	lag := func(f int) float64 {
		d := 0.0
		for i, p := range hem(seq[f-1]) {
			d += (p[0] - hem(skin[f-1])[i][0]) / 16
		}
		return d
	}
	for f := range seq {
		if d := maxDiff(top(seq[f]), top(skin[f])); d > 1e-4 {
			t.Errorf("frame %d: the pinned waist is %.4f m off the bone", f+1, d)
		}
	}
	for _, c := range []struct{ frame, sign int }{{3, -1}, {9, 1}, {16, -1}} {
		if d := lag(c.frame) * float64(c.sign); d < 0.015 {
			t.Errorf("frame %d: the hem is %+.4f m along x from the rigid skin; it should trail the swing by 1.5 cm or more", c.frame, lag(c.frame))
		}
	}
}

// TestClothCacheReplaysOutOfOrder: after blender_simulate, the skinned
// skirt's cloth must read the same at frames 12, 5, 12 as in the
// sequential run, through blender_render_animation (also after an
// unrelated edit, as an agent makes between calls) and after a save and
// reopen of the .blend.
func TestClothCacheReplaysOutOfOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	skirtScene(s)
	s.must("blender_add_physics", map[string]any{"object": "Body", "type": "COLLISION"})
	// Pinned by the hip's own skin weights, set directly so this also runs
	// against a server without the pin argument.
	s.must("blender_add_physics", map[string]any{"object": "Skirt", "type": "CLOTH", "settings": map[string]any{"vertex_group_mass": "hip"}})
	t.Logf("simulate: %s", s.must("blender_simulate", map[string]any{"frame_end": 24}).text)
	cacheState := `c = bpy.data.objects["Skirt"].modifiers["Cloth"].point_cache
_result = {"baked": c.is_baked, "outdated": c.is_outdated, "range": [c.frame_start, c.frame_end], "info": c.info}`
	t.Logf("cache after simulate: %s", py(s, cacheState, nil))
	seq, _ := skirtPositions(s, allFrames...)

	// Out of order, as render_animation does on a resume.
	oo, _ := skirtPositions(s, 12, 5, 12)
	for i, f := range []int{12, 5, 12} {
		if d := maxDiff(oo[i], seq[f-1]); d > 1e-5 {
			t.Errorf("frame %d read out of order (step %d of 12, 5, 12) is %.4f m off the sequential run", f, i+1, d)
		}
	}
	// blender_render_animation over part of the range, then again over
	// more of it (resuming: only the missing frames render), after an
	// unrelated edit to the scene, as an agent makes between calls.
	py(s, `bpy.ops.object.camera_add(location=(0, -4, 0.6), rotation=(1.5708, 0, 0))
bpy.context.scene.camera = bpy.context.active_object`, nil)
	dir := t.TempDir()
	s.must("blender_render_animation", map[string]any{"directory": dir, "frame_start": 12, "frame_end": 12, "engine": "WORKBENCH", "resolution_x": 32, "resolution_y": 32})
	if again, _ := skirtPositions(s, 12, 5); maxDiff(again[0], seq[11]) > 1e-5 || maxDiff(again[1], seq[4]) > 1e-5 {
		t.Errorf("after render_animation, frames 12 and 5 are %.4f and %.4f m off the sequential run", maxDiff(again[0], seq[11]), maxDiff(again[1], seq[4]))
	}
	py(s, `bpy.data.objects["SkirtRig"].data.display_type = "STICK"
bpy.data.objects["Skirt"].data.materials.append(bpy.data.materials.new("Fabric"))`, nil)
	s.must("blender_render_animation", map[string]any{"directory": dir, "frame_start": 10, "frame_end": 14, "engine": "WORKBENCH", "resolution_x": 32, "resolution_y": 32})
	t.Logf("cache after an edit and render_animation: %s", py(s, cacheState, nil))
	if again, _ := skirtPositions(s, 12, 5); maxDiff(again[0], seq[11]) > 1e-5 || maxDiff(again[1], seq[4]) > 1e-5 {
		t.Errorf("after an edit and render_animation, frames 12 and 5 are %.4f and %.4f m off the sequential run", maxDiff(again[0], seq[11]), maxDiff(again[1], seq[4]))
	}

	path := filepath.Join(t.TempDir(), "skirt.blend")
	s.must("blender_save_file", map[string]any{"path": path})
	s.must("blender_open_file", map[string]any{"path": path})
	t.Logf("cache after reopen: %s", py(s, cacheState, nil))
	re, _ := skirtPositions(s, 12, 5, 24)
	for i, f := range []int{12, 5, 24} {
		if d := maxDiff(re[i], seq[f-1]); d > 1e-5 {
			t.Errorf("frame %d after save and reopen is %.4f m off the sequential run", f, d)
		}
	}
	// Simulating again replaces the bake rather than failing on it.
	s.must("blender_simulate", map[string]any{"frame_end": 24})
	if again, _ := skirtPositions(s, 12); maxDiff(again[0], seq[11]) > 1e-5 {
		t.Errorf("frame 12 after simulating again is %.4f m off the first run", maxDiff(again[0], seq[11]))
	}
}
