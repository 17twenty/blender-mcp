package server

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// TestPaintRegionFollowsRig: a unit sphere skinned to one bone, posed 90°
// before painting. The mask at the rest-pose top must land on the rest top
// vertices (weights 1 at the centre, the SMOOTH falloff between, 0 outside),
// stay on those vertices in the evaluated, posed mesh, replace itself on a
// rerun, and wire a Mix in front of Base Color that keeps the old source.
func TestPaintRegionFollowsRig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)

	s.must("blender_create_armature", map[string]any{"name": "PaintRig", "bones": []map[string]any{
		{"name": "b", "head": []float64{0, 0, 0}, "tail": []float64{0, 0, 1}}}})
	s.must("blender_execute_python", map[string]any{"code": `import math
bpy.ops.mesh.primitive_uv_sphere_add(radius=1, segments=32, ring_count=16, location=(0, 0, 0))
o = bpy.context.active_object
o.name = "PaintBall"
rig = bpy.data.objects["PaintRig"]
g = o.vertex_groups.new(name="b")
g.add(list(range(len(o.data.vertices))), 1.0, "REPLACE")
o.parent = rig
o.modifiers.new("Armature", "ARMATURE").object = rig
m = bpy.data.materials.new("PaintSkin")
m.use_nodes = True
t = m.node_tree
rgb = t.nodes.new("ShaderNodeRGB")
rgb.name = "Albedo"
rgb.outputs[0].default_value = (0, 0.8, 0, 1)
t.links.new(rgb.outputs[0], t.nodes["Principled BSDF"].inputs["Base Color"])
o.data.materials.append(m)
pb = rig.pose.bones["b"]
pb.rotation_mode = "XYZ"
pb.rotation_euler = (math.radians(90), 0, 0)
bpy.context.view_layer.update()`})

	type state struct {
		Rest  [][]float64 `json:"rest"`
		Posed [][]float64 `json:"posed"`
		Mask  []float64   `json:"mask"`
		Eval  []float64   `json:"eval"`
		Attrs []string    `json:"attrs"`
		Pose  string      `json:"pose"`
		Nodes []string    `json:"nodes"`
		A     string      `json:"a"`
		Fac   string      `json:"fac"`
		Base  string      `json:"base"`
		B     []float64   `json:"b"`
		Blend string      `json:"blend"`
	}
	read := func() state {
		var st state
		py(s, `o = bpy.data.objects["PaintBall"]
ev = o.evaluated_get(bpy.context.evaluated_depsgraph_get())
ca = o.data.color_attributes.get("Scalp")
eca = ev.data.color_attributes.get("Scalp")
t = bpy.data.materials["PaintSkin"].node_tree
mix = t.nodes.get("Paint Scalp Mix")
bc = t.nodes["Principled BSDF"].inputs["Base Color"]
_result = {"rest": [list(v.co) for v in o.data.vertices],
  "posed": [list(o.matrix_world @ v.co) for v in ev.data.vertices],
  "mask": [d.color[0] for d in ca.data] if ca else [],
  "eval": [d.color[0] for d in eca.data] if eca else [],
  "attrs": [a.name for a in o.data.color_attributes],
  "pose": o.parent.data.pose_position,
  "nodes": sorted(n.name for n in t.nodes),
  "base": bc.links[0].from_node.name if bc.links else "",
  "a": mix.inputs[6].links[0].from_node.name if mix and mix.inputs[6].links else "",
  "fac": mix.inputs[0].links[0].from_node.name if mix and mix.inputs[0].links else "",
  "b": list(mix.inputs[7].default_value) if mix else [],
  "blend": mix.blend_type if mix else ""}`, &st)
		return st
	}

	paint := func(args map[string]any) map[string]any {
		r := s.must("blender_paint_region", args)
		var out map[string]any
		if err := json.Unmarshal([]byte(r.text), &out); err != nil {
			t.Fatalf("%v: %s", err, r.text)
		}
		return out
	}
	out := paint(map[string]any{"object": "PaintBall", "name": "Scalp", "regions": []map[string]any{{"center": []float64{0, 0, 1}, "radius": 0.5}},
		"material": "PaintSkin", "color": []float64{0.1, 0.055, 0.03}})
	st := read()
	if len(st.Mask) != len(st.Rest) || len(st.Rest) == 0 {
		t.Fatalf("mask has %d values for %d vertices: %v", len(st.Mask), len(st.Rest), out)
	}
	if st.Pose != "POSE" {
		t.Errorf("pose_position left at %q", st.Pose)
	}
	// Weights follow the SMOOTH falloff of the rest-pose distance to the top.
	painted := 0
	for i, p := range st.Rest {
		d := math.Sqrt(p[0]*p[0]+p[1]*p[1]+(p[2]-1)*(p[2]-1)) / 0.5
		want := 0.0
		if d < 1 {
			want = 1 - d*d*(3-2*d)
			painted++
		}
		if math.Abs(st.Mask[i]-want) > 1e-3 {
			t.Fatalf("vertex %d at %v: mask %.4f, want %.4f (SMOOTH falloff)", i, p, st.Mask[i], want)
		}
	}
	if painted == 0 || int(out["painted"].(float64)) != painted {
		t.Errorf("painted %v, want %d", out["painted"], painted)
	}
	// The top vertex (z 1) gets 1 and, posed, has swung off the top while
	// keeping its colour: the evaluated mesh carries the same mask.
	top := -1
	for i, p := range st.Rest {
		if p[2] > 0.999 {
			top = i
		}
	}
	if top < 0 || math.Abs(st.Mask[top]-1) > 1e-6 {
		t.Fatalf("top vertex mask %v", st.Mask)
	}
	if st.Posed[top][2] > 0.1 {
		t.Errorf("posed top vertex at %v: the bone did not swing it off the top", st.Posed[top])
	}
	if len(st.Eval) != len(st.Mask) {
		t.Fatalf("evaluated mesh has %d mask values, want %d", len(st.Eval), len(st.Mask))
	}
	for i := range st.Mask {
		if math.Abs(st.Eval[i]-st.Mask[i]) > 1e-6 {
			t.Fatalf("posed vertex %d: evaluated mask %.4f, painted %.4f", i, st.Eval[i], st.Mask[i])
		}
		// What is now the top of the posed sphere is not painted.
		if st.Posed[i][2] > 0.9 && st.Eval[i] != 0 {
			t.Fatalf("posed top vertex %d (%v) is painted %.3f: the mask slid", i, st.Posed[i], st.Eval[i])
		}
	}
	// Wiring: Albedo -> Mix A, mask -> Fac, Mix -> Base Color, B the colour.
	if st.Base != "Paint Scalp Mix" || st.A != "Albedo" || st.Fac != "Paint Scalp Mask" || math.Abs(st.B[0]-0.1) > 1e-6 || st.Blend != "MIX" {
		t.Errorf("wiring: base %q, a %q, fac %q, b %v, blend %q", st.Base, st.A, st.Fac, st.B, st.Blend)
	}

	// A rerun replaces the mask and reuses the nodes.
	nodes := len(st.Nodes)
	out = paint(map[string]any{"object": "PaintBall", "name": "Scalp", "regions": []map[string]any{{"center": []float64{0, 0, -1}, "radius": 0.5, "falloff": "CONSTANT"}},
		"material": "PaintSkin", "color": []float64{0.05, 0.03, 0.02}, "blend": "MULTIPLY"})
	st = read()
	if len(st.Attrs) != 1 || len(st.Nodes) != nodes || out["replaced"] != true {
		t.Errorf("rerun: attributes %v, %d nodes (was %d), replaced %v", st.Attrs, len(st.Nodes), nodes, out["replaced"])
	}
	if st.Mask[top] != 0 {
		t.Errorf("rerun stacked: top still painted %.3f", st.Mask[top])
	}
	for i, p := range st.Rest {
		if p[2] < -0.999 && st.Mask[i] != 1 {
			t.Errorf("rerun: bottom vertex %d mask %.3f, want 1", i, st.Mask[i])
		}
	}
	if st.A != "Albedo" || st.Base != "Paint Scalp Mix" || st.Blend != "MULTIPLY" || math.Abs(st.B[0]-0.05) > 1e-6 {
		t.Errorf("rerun wiring: base %q, a %q, b %v, blend %q", st.Base, st.A, st.B, st.Blend)
	}

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"object": "PaintBall", "regions": []map[string]any{}}, "at least one region"},
		{map[string]any{"object": "PaintBall", "regions": []map[string]any{{"center": []float64{0, 0, 1}, "radius": 1, "falloff": "WOBBLY"}}}, "want SMOOTH"},
		{map[string]any{"object": "PaintBall", "regions": []map[string]any{{"center": []float64{0, 0, 1}, "radius": 1}}, "material": "PaintSkin"}, "color"},
		{map[string]any{"object": "PaintRig", "regions": []map[string]any{{"center": []float64{0, 0, 1}, "radius": 1}}}, "not a mesh"},
	} {
		if r := s.call("blender_paint_region", c.args); !r.isErr || !strings.Contains(r.text, c.want) {
			t.Errorf("%v: got %s, want an error with %q", c.args, r.text, c.want)
		}
	}
}
