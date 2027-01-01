package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
	"time"
)

// springPerfPy builds PerfRig, the size of the character's hair (G36): a
// "head" bone that turns and bobs over frames 1-168, 16 chains h0_0.. of 8
// bones hanging from it in a ring, and 15 collider bones around the head.
const springPerfPy = `
import math
scn = bpy.context.scene
scn.frame_start, scn.frame_end = 1, 168
scn.render.fps, scn.render.fps_base = 24, 1
bpy.ops.object.armature_add(location=(0, 0, 0))
o = bpy.context.object
o.name = "PerfRig"
bpy.ops.object.mode_set(mode='EDIT')
eb = o.data.edit_bones
h = eb[0]; h.name = "head"; h.head = (0, 0, 1.6); h.tail = (0, 0, 1.8)
for c in range(16):
    a = 2 * math.pi * c / 16
    x, y = 0.1 * math.cos(a), 0.1 * math.sin(a)
    prev = h
    for i in range(8):
        b = eb.new("h%d_%d" % (c, i))
        b.head = (x, y, 1.75 - 0.04 * i); b.tail = (x, y, 1.75 - 0.04 * (i + 1))
        b.parent = prev
        b.use_connect = i > 0
        prev = b
for k in range(15):
    b = eb.new("col%d" % k)
    a = 2 * math.pi * k / 15
    b.head = (0.3 * math.cos(a), 0.3 * math.sin(a), 1.3); b.tail = (0.3 * math.cos(a), 0.3 * math.sin(a), 1.4)
    b.parent = h
bpy.ops.object.mode_set(mode='OBJECT')
pb = o.pose.bones["head"]
pb.rotation_mode = 'XYZ'
for f in range(1, 169, 8):
    pb.rotation_euler = (0.2 * math.sin(f / 9), 0, 0.8 * math.sin(f / 13))
    pb.location = (0.05 * math.sin(f / 7), 0, 0)
    pb.keyframe_insert("rotation_euler", frame=f)
    pb.keyframe_insert("location", frame=f)
_result = "ok"
`

// springPerfHeavyPy makes PerfRig more like the character: 60 body bones
// keyed on every frame (a big action), and a 100k-vertex mesh skinned to
// every chain bone, so frame_set has a deform to evaluate.
const springPerfHeavyPy = `
import math
o = bpy.data.objects["PerfRig"]
bpy.context.view_layer.objects.active = o
bpy.ops.object.mode_set(mode='EDIT')
eb = o.data.edit_bones
for k in range(60):
    b = eb.new("body%d" % k)
    b.head = (0.5 + 0.01 * k, 0, 1); b.tail = (0.5 + 0.01 * k, 0, 1.1)
bpy.ops.object.mode_set(mode='OBJECT')
for k in range(60):
    pb = o.pose.bones["body%d" % k]
    for f in range(1, 169):
        pb.location = (0, 0.01 * math.sin(f / 5 + k), 0)
        pb.rotation_quaternion = (1, 0.01 * math.sin(f / 7), 0, 0)
        pb.keyframe_insert("location", frame=f)
        pb.keyframe_insert("rotation_quaternion", frame=f)
bpy.ops.mesh.primitive_grid_add(x_subdivisions=316, y_subdivisions=316, size=0.4, location=(0, 0, 1.6))
m = bpy.context.object
m.name = "PerfHair"
names = ["h%d_%d" % (c, i) for c in range(16) for i in range(8)]
groups = [m.vertex_groups.new(name=n) for n in names]
nv = len(m.data.vertices)
for gi, g in enumerate(groups):
    g.add(list(range(gi, nv, len(groups))), 1.0, 'REPLACE')
mod = m.modifiers.new("Armature", 'ARMATURE')
mod.object = o
_result = nv
`

// TestSpringBakePerf times a bake the size of the character's (16 chains
// x 8 bones, 15 ellipsoid colliders, 168 frames, 4 substeps), split into
// the read, sim and write phases. Set BLENDER_MCP_SPRING_PERF=1.
func TestSpringBakePerf(t *testing.T) {
	if os.Getenv("BLENDER_MCP_SPRING_PERF") == "" {
		t.Skip("set BLENDER_MCP_SPRING_PERF=1 (with BLENDER_MCP_INTEGRATION=1) to time a character-sized bake")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_execute_python", map[string]any{"code": springPerfPy})
	if os.Getenv("BLENDER_MCP_SPRING_PERF") == "heavy" {
		s.must("blender_execute_python", map[string]any{"code": springPerfHeavyPy})
	}
	var cols []any
	for k := 0; k < 15; k++ {
		a := 2 * math.Pi * float64(k) / 15
		cols = append(cols, map[string]any{"bone": fmt.Sprintf("col%d", k), "center": []float64{0.3 * math.Cos(a), 0.3 * math.Sin(a), 1.35}, "radii": []float64{0.08, 0.05, 0.12}})
	}
	var roots []string
	for c := 0; c < 16; c++ {
		roots = append(roots, fmt.Sprintf("h%d_0", c))
	}
	args := map[string]any{"armature": "PerfRig", "bones": roots, "colliders": cols, "frame_start": 1, "frame_end": 168, "substeps": 4}
	marks := map[string]time.Time{}
	springBakeHook = func(p string, _ context.CancelFunc) { marks[p] = time.Now() }
	defer func() { springBakeHook = nil }()
	for run := 0; run < 2; run++ { // the second replaces the first's keys
		t0 := time.Now()
		r := s.must("blender_spring_bake", args)
		t1 := time.Now()
		t.Logf("run %d: total %v = prep %v + read %v + sim %v + write %v", run+1, t1.Sub(t0).Round(time.Millisecond),
			marks["read"].Sub(t0).Round(time.Millisecond), marks["simstart"].Sub(marks["read"]).Round(time.Millisecond),
			marks["sim"].Sub(marks["simstart"]).Round(time.Millisecond), t1.Sub(marks["sim"]).Round(time.Millisecond))
		if run == 1 {
			b, _ := json.Marshal(r.json["chains"])
			t.Logf("chains %.600s", b)
			t.Logf("unresolved %v", r.json["collider_unresolved"])
		}
	}
}
