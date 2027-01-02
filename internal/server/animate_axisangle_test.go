package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"
)

// TestAnimateAxisAngleBone: a bone in AXIS_ANGLE mode, posed 60 degrees
// about a tilted axis on a tilted bone of a moved, turned armature, is keyed
// with blender_animate bone=. The result must report the switch from
// AXIS_ANGLE to XYZ, and the Euler rotation it reports must put the bone at
// the same world matrix it had before the switch (within 1e-5).
func TestAnimateAxisAngleBone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_create_armature", map[string]any{"name": "AARig", "location": []float64{1, 2, 3}, "bones": []map[string]any{
		{"name": "arm", "head": []float64{0, 0, 0}, "tail": []float64{0.3, 0.5, 0.8}}}})
	s.must("blender_set_transform", map[string]any{"name": "AARig", "rotation": []float64{20, -35, 50}})

	type mat struct {
		M    [][]float64 `json:"m"`
		Mode string      `json:"mode"`
	}
	var before mat
	py(s, `import math, mathutils
rig = bpy.data.objects["AARig"]
pb = rig.pose.bones["arm"]
pb.rotation_mode = "AXIS_ANGLE"
ax = mathutils.Vector((1, 2, -0.5)).normalized()
pb.rotation_axis_angle = (math.radians(60), ax.x, ax.y, ax.z)
bpy.context.view_layer.update()
_result = {"m": [list(r) for r in rig.matrix_world @ pb.matrix], "mode": pb.rotation_mode}`, &before)
	if before.Mode != "AXIS_ANGLE" {
		t.Fatalf("setup: mode %s", before.Mode)
	}

	r := s.must("blender_animate", map[string]any{"object": "AARig", "bone": "arm", "keyframes": []map[string]any{
		{"frame": 1, "value": []float64{0, 0, 0}}, {"frame": 11, "value": []float64{0, 90, 0}}}})
	ch, _ := r.json["rotation_mode_changed"].(map[string]any)
	if ch == nil || ch["from"] != "AXIS_ANGLE" || ch["to"] != "XYZ" {
		t.Fatalf("want the axis-angle bone's switch to XYZ reported: %s", r.text)
	}
	rot := asVec(ch["rotation_at_switch"])
	if len(rot) != 3 || math.Abs(rot[0])+math.Abs(rot[1])+math.Abs(rot[2]) < 1 {
		t.Fatalf("rotation_at_switch %v: want the 60 degree turn as Euler degrees", rot)
	}

	// Put the reported Euler back on the (now XYZ) bone with the keys
	// removed and compare the world matrix with the one before the switch.
	var after mat
	rj, _ := json.Marshal(rot)
	py(s, fmt.Sprintf(`import math
rig = bpy.data.objects["AARig"]
pb = rig.pose.bones["arm"]
mode = pb.rotation_mode
rig.animation_data_clear()
pb.rotation_euler = [math.radians(a) for a in %s]
bpy.context.view_layer.update()
_result = {"m": [list(r) for r in rig.matrix_world @ pb.matrix], "mode": mode}`, rj), &after)
	if after.Mode != "XYZ" {
		t.Errorf("after animate the bone is in %s mode, want XYZ", after.Mode)
	}
	var worst float64
	for i := range 4 {
		for j := range 4 {
			worst = math.Max(worst, math.Abs(after.M[i][j]-before.M[i][j]))
		}
	}
	if worst > 1e-5 {
		t.Errorf("world matrix changed by %.2g at the switch (rotation_at_switch %v)\nbefore %v\nafter  %v", worst, rot, before.M, after.M)
	}
	t.Logf("axis-angle 60 deg -> XYZ %v deg; world matrix max difference %.2g", rot, worst)
}
