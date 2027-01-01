package server

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"
)

// TestFitCollidersCapsule: a capsule-like tube (radius 0.2 m, z 0..2 m)
// skinned to two stacked bones of an armature that is moved off the origin
// and posed away from rest, plus a cube bone-parented to a third bone. Each
// bone must get one ellipsoid holding at least 95% of its group's rest-pose
// vertices, centred near the bone's midpoint; per_bone 2 must split a bone
// into two ellipsoids along it; and the output must be accepted verbatim by
// blender_spring_bake's colliders argument.
func TestFitCollidersCapsule(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)

	s.must("blender_create_armature", map[string]any{"name": "FitRig", "location": []float64{3, 0, 0}, "bones": []map[string]any{
		{"name": "b0", "head": []float64{0, 0, 0}, "tail": []float64{0, 0, 1}},
		{"name": "b1", "head": []float64{0, 0, 1}, "tail": []float64{0, 0, 2}, "parent": "b0", "connected": true},
		{"name": "hatb", "head": []float64{0, 0, 2}, "tail": []float64{0, 0, 2.3}, "parent": "b1", "connected": true},
		{"name": "tail", "head": []float64{0, 0.2, 1.5}, "tail": []float64{0, 0.6, 1.5}, "parent": "b1"},
	}})
	// The tube: rings every 0.1 m, 16 vertices each, at radius 0.2 about the
	// rig's axis (parented without an inverse, so it sits at the rig's x 3); b0 holds the bottom, b1 the top, blended over z 0.9..1.1.
	s.must("blender_execute_python", map[string]any{"code": `import math
rig = bpy.data.objects["FitRig"]
vs, fs = [], []
for r in range(21):
    for k in range(16):
        a = 2*math.pi*k/16
        vs.append((0.2*math.cos(a), 0.2*math.sin(a), 0.1*r))
for r in range(20):
    for k in range(16):
        fs.append((r*16+k, r*16+(k+1)%16, (r+1)*16+(k+1)%16, (r+1)*16+k))
me = bpy.data.meshes.new("FitTube")
me.from_pydata(vs, [], fs)
o = bpy.data.objects.new("FitTube", me)
bpy.context.scene.collection.objects.link(o)
g0, g1 = o.vertex_groups.new(name="b0"), o.vertex_groups.new(name="b1")
for i, v in enumerate(vs):
    w = min(1, max(0, (1.1 - v[2]) / 0.2))
    if w > 0: g0.add([i], w, "REPLACE")
    if w < 1: g1.add([i], 1 - w, "REPLACE")
o.parent = rig
o.modifiers.new("Armature", "ARMATURE").object = rig
bpy.ops.mesh.primitive_cube_add(size=0.2, location=(3, 0, 2.15))
hat = bpy.context.active_object
hat.name = "FitHat"
mw = hat.matrix_world.copy()
hat.parent, hat.parent_type, hat.parent_bone = rig, "BONE", "hatb"
bpy.context.view_layer.update()
hat.matrix_world = mw
rig.pose.bones["b0"].rotation_mode = "XYZ"
rig.pose.bones["b0"].rotation_euler = (1.2, 0, 0)
bpy.context.view_layer.update()`})

	type collider struct {
		Bone   string    `json:"bone"`
		Center []float64 `json:"center"`
		Radii  []float64 `json:"radii"`
	}
	type fitReply struct {
		Colliders     []collider       `json:"colliders"`
		HairColliders []map[string]any `json:"hair_colliders"`
		Fits          []struct {
			Bone     string  `json:"bone"`
			Vertices int     `json:"vertices"`
			Inside   float64 `json:"inside"`
		} `json:"fits"`
	}
	fit := func(args map[string]any) (fitReply, reply) {
		r := s.must("blender_fit_colliders", args)
		var out fitReply
		if err := json.Unmarshal([]byte(r.text), &out); err != nil {
			t.Fatalf("%v: %s", err, r.text)
		}
		return out, r
	}

	// The rest-pose tube vertices, as built above, and each bone's group
	// at the default weight threshold 0.5.
	var tube [][3]float64
	for r := range 21 {
		for k := range 16 {
			a := 2 * math.Pi * float64(k) / 16
			tube = append(tube, [3]float64{3 + 0.2*math.Cos(a), 0.2 * math.Sin(a), 0.1 * float64(r)})
		}
	}
	group := func(bone string) [][3]float64 {
		var out [][3]float64
		for _, p := range tube {
			w := math.Min(1, math.Max(0, (1.1-p[2])/0.2))
			if bone == "b1" {
				w = 1 - w
			}
			if w >= 0.5-1e-6 {
				out = append(out, p)
			}
		}
		return out
	}
	inside := func(c collider, pts [][3]float64) float64 {
		n := 0
		for _, p := range pts {
			q := 0.0
			for a := range 3 {
				d := (p[a] - c.Center[a]) / c.Radii[a]
				q += d * d
			}
			if q <= 1+1e-9 {
				n++
			}
		}
		return float64(n) / float64(len(pts))
	}

	out, r := fit(map[string]any{"mesh": []string{"FitTube", "FitHat"}, "armature": "FitRig", "bones": []string{"b0", "b1", "hatb"}})
	if len(out.Colliders) != 3 || len(out.HairColliders) != 3 {
		t.Fatalf("want one collider per bone (3): %s", r.text)
	}
	mids := map[string][3]float64{"b0": {3, 0, 0.5}, "b1": {3, 0, 1.5}, "hatb": {3, 0, 2.15}}
	for _, c := range out.Colliders {
		m, ok := mids[c.Bone]
		if !ok || len(c.Center) != 3 || len(c.Radii) != 3 {
			t.Fatalf("unexpected collider %+v: %s", c, r.text)
		}
		if d := math.Hypot(math.Hypot(c.Center[0]-m[0], c.Center[1]-m[1]), c.Center[2]-m[2]); d > 0.1 {
			t.Errorf("%s: centre %v is %.3f m from the rest midpoint %v (the pose must not count)", c.Bone, c.Center, d, m)
		}
		if c.Bone == "hatb" {
			corner := collider{Center: c.Center, Radii: c.Radii}
			if f := inside(corner, [][3]float64{{3.1, 0.1, 2.25}, {2.9, -0.1, 2.05}}); f < 1 {
				t.Errorf("the bone-parented cube's corners should be inside its ellipsoid %+v", c)
			}
			continue
		}
		pts := group(c.Bone)
		if f := inside(c, pts); f < 0.95 {
			t.Errorf("%s: only %.1f%% of its %d vertices are inside %+v", c.Bone, 100*f, len(pts), c)
		}
		// margin only adds: no radius should reach twice the tube's size
		if c.Radii[0] < 0.2 || c.Radii[0] > 0.4 || c.Radii[1] < 0.2 || c.Radii[1] > 0.4 {
			t.Errorf("%s: radii %v should hug the 0.2 m tube", c.Bone, c.Radii)
		}
	}

	// per_bone 2 splits b0 into two ellipsoids, lower then upper.
	split, r := fit(map[string]any{"mesh": "FitTube", "armature": "FitRig", "bones": []string{"b0"}, "per_bone": 2, "margin": 0.01})
	if len(split.Colliders) != 2 || split.Colliders[0].Bone != "b0" || split.Colliders[1].Bone != "b0" {
		t.Fatalf("want two b0 ellipsoids: %s", r.text)
	}
	lo, hi := split.Colliders[0], split.Colliders[1]
	if math.Abs(lo.Center[2]-0.25) > 0.1 || math.Abs(hi.Center[2]-0.75) > 0.1 {
		t.Errorf("the halves should be centred near z 0.25 and 0.75: %v, %v", lo.Center, hi.Center)
	}
	if lo.Radii[2] >= out.Colliders[0].Radii[2] {
		t.Errorf("a half should be shorter than the whole bone's ellipsoid: %v vs %v", lo.Radii, out.Colliders[0].Radii)
	}
	both := append(append([]collider{}, lo), hi)
	n := 0
	for _, p := range group("b0") {
		for _, c := range both {
			if inside(c, [][3]float64{p}) == 1 {
				n++
				break
			}
		}
	}
	if f := float64(n) / float64(len(group("b0"))); f < 0.95 {
		t.Errorf("the two halves together hold only %.1f%% of b0's vertices", 100*f)
	}

	// max_weight_only: the joint ring (0.5/0.5) goes to one bone only.
	mw, r := fit(map[string]any{"mesh": "FitTube", "armature": "FitRig", "bones": []string{"b0", "b1"}, "max_weight_only": true})
	if len(mw.Fits) != 2 || mw.Fits[0].Vertices+mw.Fits[1].Vertices != len(tube) {
		t.Errorf("max_weight_only should give every vertex to exactly one bone (%d): %s", len(tube), r.text)
	}

	// The output goes straight into spring_bake.
	var raw map[string]any
	_, r = fit(map[string]any{"mesh": []string{"FitTube", "FitHat"}, "armature": "FitRig", "bones": []string{"b0", "b1", "hatb"}})
	_ = json.Unmarshal([]byte(r.text), &raw)
	sb := s.must("blender_spring_bake", map[string]any{"armature": "FitRig", "bones": []string{"tail"}, "frame_start": 1, "frame_end": 3, "colliders": raw["colliders"]})
	if sb.json["frames_baked"] != float64(3) {
		t.Errorf("spring_bake should bake 3 frames with the fitted colliders: %s", sb.text)
	}
	// and the hair form into hair_strands' colliders schema
	if _, ok := out.HairColliders[0]["bone"]; ok {
		t.Errorf("hair_colliders must not carry a bone: %v", out.HairColliders[0])
	}

	if pp := s.must("blender_get", map[string]any{"path": `bpy.data.objects["FitRig"].data`, "props": []string{"pose_position"}}); pp.json["pose_position"] != "POSE" {
		t.Errorf("the rig should be back in its pose: %s", pp.text)
	}
	if r := s.call("blender_fit_colliders", map[string]any{"mesh": "FitTube", "armature": "FitRig", "bones": []string{"nope"}}); !r.isErr {
		t.Errorf("an unknown bone should be an error: %s", r.text)
	}
}
