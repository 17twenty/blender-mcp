package server

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/deform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type shapeKeyFrame struct {
	Frame int     `json:"frame"`
	Value float64 `json:"value" jsonschema:"the key's value (influence) at this frame, usually 0-1"`
}

type shapeKeyIn struct {
	Op            string          `json:"op" jsonschema:"create, set, keyframe, list or remove"`
	Object        string          `json:"object" jsonschema:"the mesh object"`
	Name          string          `json:"name,omitempty" jsonschema:"the shape key (not needed for list)"`
	Ops           []deform.Op     `json:"ops,omitempty" jsonschema:"create: soft_deform edits (world space) that shape the new key from its relative key; the edits go into the key only, never into Basis"`
	FromObject    string          `json:"from_object,omitempty" jsonschema:"create: take the key's positions from this object's mesh (same vertex count and order, its local coordinates), like Join as Shapes; ops then apply on top"`
	RelativeKey   string          `json:"relative_key,omitempty" jsonschema:"create, set: the key this one is relative to (default the Basis); create starts from its positions"`
	VertexGroup   *string         `json:"vertex_group,omitempty" jsonschema:"create, set: limit the key's effect to this vertex group (\"\" clears)"`
	Value         *float64        `json:"value,omitempty" jsonschema:"set (or create; default 0): the key's value"`
	SliderMin     *float64        `json:"slider_min,omitempty" jsonschema:"set (or create): the value slider's minimum (default 0)"`
	SliderMax     *float64        `json:"slider_max,omitempty" jsonschema:"set (or create): the value slider's maximum (default 1)"`
	Mute          *bool           `json:"mute,omitempty" jsonschema:"set (or create): mute the key"`
	Keyframes     []shapeKeyFrame `json:"keyframes,omitempty" jsonschema:"keyframe: [{frame, value}, ...]"`
	Interpolation string          `json:"interpolation,omitempty" jsonschema:"keyframe: BEZIER (default), LINEAR or CONSTANT"`
}

// shapeKeyState is what every op first reads about the object.
type shapeKeyState struct {
	Type    string      `json:"type"`
	MW      [][]float64 `json:"matrix_world"`
	Keys    []string    `json:"-"`
	Groups  []string    `json:"-"`
	HasKeys bool        `json:"-"`
}

func (st *shapeKeyState) has(name string) bool {
	return slices.Contains(st.Keys, name)
}

func (s *Server) shapeKeyRead(ctx context.Context, req *mcp.CallToolRequest, in shapeKeyIn) (*shapeKeyState, error) {
	obj := bridge.Obj(in.Object)
	res, err := s.batch(ctx, req, "", bridge.Get(obj, "type", "matrix_world").Depth(3))
	if err != nil {
		return nil, err
	}
	st, err := decode[shapeKeyState](res[0])
	if err != nil {
		return nil, err
	}
	if st.Type != "MESH" {
		return nil, fmt.Errorf("%q is a %s; shape keys are on meshes", in.Object, st.Type)
	}
	if res, err = s.batch(ctx, req, "", bridge.Get(obj+".data.shape_keys"), bridge.List(obj+".vertex_groups", "name")); err != nil {
		return nil, err
	}
	if st.Groups, err = names(res[1]); err != nil {
		return nil, err
	}
	if string(res[0]) != "null" {
		st.HasKeys = true
		r, err := s.batch(ctx, req, "", bridge.List(obj+".data.shape_keys.key_blocks", "name"))
		if err != nil {
			return nil, err
		}
		if st.Keys, err = names(r[0]); err != nil {
			return nil, err
		}
	}
	return &st, nil
}

// shapeKeyProps are the key-block settings create and set share.
func (s *Server) shapeKeyProps(in shapeKeyIn, st *shapeKeyState, keys string) (map[string]any, error) {
	v := map[string]any{}
	if in.RelativeKey != "" {
		if !st.has(in.RelativeKey) {
			return nil, fmt.Errorf("relative_key: %q has no shape key %q", in.Object, in.RelativeKey)
		}
		v["relative_key"] = bridge.Ref(bridge.Item(keys+".key_blocks", in.RelativeKey))
	}
	if in.VertexGroup != nil {
		if *in.VertexGroup != "" && !slices.Contains(st.Groups, *in.VertexGroup) {
			return nil, fmt.Errorf("vertex_group: %q has no vertex group %q (it has %v)", in.Object, *in.VertexGroup, st.Groups)
		}
		v["vertex_group"] = *in.VertexGroup
	}
	// Slider range before value: Blender clamps value to it.
	if in.SliderMin != nil {
		v["slider_min"] = *in.SliderMin
	}
	if in.SliderMax != nil {
		v["slider_max"] = *in.SliderMax
	}
	if in.Mute != nil {
		v["mute"] = *in.Mute
	}
	return v, nil
}

func (s *Server) registerShapeKey() {
	add(s, &mcp.Tool{
		Name: "blender_shape_key",
		Description: "Create, set, keyframe, list or remove a mesh's shape keys (blend shapes): blinks, squints, smiles, an open mouth, pose correctives. " +
			"op create adds a key (and the Basis first if the mesh has none) from the current Basis, reshaped by soft_deform-style ops " +
			"(world-space center, radius/radii, falloff, offset, scale, rotate with pivot, smooth, mirror_x), or from a same-topology from_object; " +
			"e.g. a blink is the upper lid rotated down about the eyeball's centre (rotate {axis: [1, 0, 0], angle: 40}, pivot: the eye's centre, SMOOTH falloff), " +
			"so it slides over the eyeball instead of cutting into it as a straight offset would; a jaw opens about its hinge the same way. The edit goes into the new key only, never into Basis. " +
			"op set changes value, slider_min/max, mute, relative_key or vertex_group; op keyframe keys the value over frames (on the mesh's shape-key datablock, " +
			"which blender_animate cannot reach); op list gives every key's value and settings; op remove deletes a key. " +
			"Keys are applied before modifiers, so an armature-skinned mesh still follows its rig. One Ctrl-Z undoes the call.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in shapeKeyIn) (any, error) {
		op := strings.ToLower(in.Op)
		if !slices.Contains([]string{"create", "set", "keyframe", "list", "remove"}, op) {
			return nil, fmt.Errorf("op: %q is not one of create, set, keyframe, list, remove", in.Op)
		}
		if op != "list" && in.Name == "" {
			return nil, fmt.Errorf("name: op %s needs the shape key's name", op)
		}
		if op == "keyframe" && len(in.Keyframes) == 0 {
			return nil, fmt.Errorf("keyframes: give at least one {frame, value}")
		}
		st, err := s.shapeKeyRead(ctx, req, in)
		if err != nil {
			return nil, err
		}
		obj := bridge.Obj(in.Object)
		keys := obj + ".data.shape_keys"
		kb := bridge.Item(keys+".key_blocks", in.Name)
		if op != "create" && op != "list" && !st.has(in.Name) {
			return nil, fmt.Errorf("%q has no shape key %q (it has %d keys; op list names them)", in.Object, in.Name, len(st.Keys))
		}
		switch op {
		case "list":
			out := map[string]any{"object": in.Object, "keys": []any{}}
			if !st.HasKeys {
				return out, nil
			}
			res, err := s.batch(ctx, req, "", bridge.List(keys+".key_blocks").Props(map[string]string{
				"name": "name", "value": "value", "slider_min": "slider_min", "slider_max": "slider_max",
				"mute": "mute", "relative_key": "relative_key.name", "vertex_group": "vertex_group"}),
				bridge.Get(keys, "use_relative"))
			if err != nil {
				return nil, err
			}
			ks, err := decode[[]map[string]any](res[0])
			if err != nil {
				return nil, err
			}
			out["keys"] = ks
			if len(ks) > 0 {
				out["basis"] = ks[0]["name"]
			}
			return out, nil
		case "set":
			v, err := s.shapeKeyProps(in, st, keys)
			if err != nil {
				return nil, err
			}
			if in.Value != nil {
				v["value"] = *in.Value
			}
			if len(v) == 0 {
				return nil, fmt.Errorf("set: give value, slider_min, slider_max, mute, relative_key or vertex_group")
			}
			if _, err := s.batch(ctx, req, "shape key", bridge.Set(kb, v)); err != nil {
				return nil, err
			}
			res, err := s.batch(ctx, req, "", bridge.Get(kb, "value", "slider_min", "slider_max", "mute"))
			if err != nil {
				return nil, err
			}
			out, err := decode[map[string]any](res[0])
			if err != nil {
				return nil, err
			}
			out["object"], out["name"] = in.Object, in.Name
			return out, nil
		case "remove":
			if len(st.Keys) > 1 && st.Keys[0] == in.Name {
				return nil, fmt.Errorf("%q is %q's Basis (reference key); removing it while %d other keys exist would make the next key the mesh's rest shape. Remove the others first", in.Name, in.Object, len(st.Keys)-1)
			}
			if _, err := s.batch(ctx, req, "shape key", bridge.Call(obj+".shape_key_remove", bridge.Ref(kb))); err != nil {
				return nil, err
			}
			return map[string]any{"object": in.Object, "removed": in.Name, "remaining": len(st.Keys) - 1}, nil
		case "keyframe":
			return s.shapeKeyKeyframe(ctx, req, in, keys, kb)
		}
		return s.shapeKeyCreate(ctx, req, in, st, keys, kb)
	})
}

func (s *Server) shapeKeyKeyframe(ctx context.Context, req *mcp.CallToolRequest, in shapeKeyIn, keys, kb string) (any, error) {
	interp := strings.ToUpper(or(in.Interpolation, "BEZIER"))
	if !slices.Contains([]string{"BEZIER", "LINEAR", "CONSTANT"}, interp) {
		return nil, fmt.Errorf("interpolation: %q is not BEZIER, LINEAR or CONSTANT", in.Interpolation)
	}
	var steps []bridge.Step
	first, last := in.Keyframes[0].Frame, in.Keyframes[0].Frame
	frames := make([]int, len(in.Keyframes))
	for i, k := range in.Keyframes {
		first, last = min(first, k.Frame), max(last, k.Frame)
		frames[i] = k.Frame
		steps = append(steps,
			bridge.Set(kb, map[string]any{"value": k.Value}),
			bridge.Call(kb+".keyframe_insert").KW(map[string]any{"data_path": "value", "frame": k.Frame}))
	}
	steps = append(steps,
		bridge.Set(scenePath, map[string]any{"frame_start": bridge.Ref(fmt.Sprintf("min(bpy.context.scene.frame_start, %d)", first)),
			"frame_end": bridge.Ref(fmt.Sprintf("max(bpy.context.scene.frame_end, %d)", last))}))
	if _, err := s.batch(ctx, req, "", steps...); err != nil {
		return nil, err
	}
	// The F-curve is on the Key datablock's action (mesh.shape_keys),
	// not the object's: data path key_blocks["Name"].value.
	fcPath := strings.TrimPrefix(kb, keys+".") + ".value"
	interpSteps, set, err := s.keyInterpolation(ctx, req, keys, fcPath, frames, interp)
	if err != nil {
		return nil, err
	}
	if _, err := s.batch(ctx, req, "shape key", append(interpSteps, bridge.Call(scenePath+".frame_set", first))...); err != nil {
		return nil, err
	}
	out := map[string]any{"object": in.Object, "name": in.Name, "data_path": fcPath, "keys": len(in.Keyframes),
		"frames": []int{first, last}, "interpolation": interp, "interpolation_set": set}
	if set == 0 {
		out["note"] = "the keys were inserted, but no F-curve for " + fcPath + " was found on the shape keys' action to set their interpolation on"
	}
	return out, nil
}

func (s *Server) shapeKeyCreate(ctx context.Context, req *mcp.CallToolRequest, in shapeKeyIn, st *shapeKeyState, keys, kb string) (any, error) {
	obj := bridge.Obj(in.Object)
	if st.has(in.Name) {
		return nil, fmt.Errorf("%q already has a shape key %q; use op set, or remove it first", in.Object, in.Name)
	}
	props, err := s.shapeKeyProps(in, st, keys)
	if err != nil {
		return nil, err
	}
	// The key starts from its relative key's positions (the Basis; with no
	// keys yet, the mesh itself, which becomes the Basis).
	rel := "Basis"
	src := obj + ".data.vertices"
	if st.HasKeys {
		rel = or(in.RelativeKey, st.Keys[0])
		src = bridge.Item(keys+".key_blocks", rel) + ".data"
	} else if in.RelativeKey != "" {
		return nil, fmt.Errorf("relative_key: %q has no shape keys yet", in.Object)
	}
	smoothing := false
	for _, op := range in.Ops {
		smoothing = smoothing || op.Smooth != 0
	}
	cmds := []bridge.Step{bridge.Array(src, "co", 3, "float")}
	if in.FromObject != "" {
		cmds = append(cmds, bridge.Array(bridge.Obj(in.FromObject)+".data.vertices", "co", 3, "float"))
	}
	if smoothing {
		cmds = append(cmds,
			bridge.Array(obj+".data.edges", "vertices", 2, "int"),
			bridge.Array(obj+".data.vertices", "normal", 3, "float"))
	}
	res, err := s.batch(ctx, req, "", cmds...)
	if err != nil {
		if in.FromObject != "" && strings.Contains(err.Error(), in.FromObject) {
			return nil, fmt.Errorf("from_object %q: %w", in.FromObject, err)
		}
		return nil, err
	}
	base, err := decodeFloats(res[0])
	if err != nil {
		return nil, err
	}
	f32 := base
	next := 1
	if in.FromObject != "" {
		if f32, err = decodeFloats(res[1]); err != nil {
			return nil, err
		}
		if len(f32) != len(base) {
			return nil, fmt.Errorf("from_object: %q has %d vertices and %q %d; a shape key needs the same topology", in.FromObject, len(f32)/3, in.Object, len(base)/3)
		}
		next = 2
	}
	out := append([]float32(nil), f32...)
	moved, most := 0, 0.0
	if len(in.Ops) > 0 {
		var mw [4][4]float64
		for i := 0; i < 4 && i < len(st.MW); i++ {
			copy(mw[i][:], st.MW[i])
		}
		inv, err := affineInverse(mw)
		if err != nil {
			return nil, err
		}
		co := make([]float64, len(f32))
		for i, v := range f32 {
			co[i] = float64(v)
		}
		for i := 0; i < len(co); i += 3 {
			xform(mw, co[i:i+3])
		}
		var topo *deform.Topology
		if smoothing {
			topo = &deform.Topology{}
			if topo.Edges, err = decodeInts(res[next]); err != nil {
				return nil, err
			}
			n32, err := decodeFloats(res[next+1])
			if err != nil {
				return nil, err
			}
			topo.Normals = worldNormals(inv, n32)
		}
		world := append([]float64(nil), co...)
		if _, _, err = deform.Apply(co, topo, in.Ops); err != nil {
			return nil, err
		}
		// Unmoved vertices keep their exact float32 coordinates.
		for i := 0; i < len(co); i += 3 {
			p := co[i : i+3]
			if p[0] == world[i] && p[1] == world[i+1] && p[2] == world[i+2] {
				continue
			}
			xform(inv, p)
			for k := range 3 {
				out[i+k] = float32(p[k])
			}
		}
	}
	// Moved is measured against the relative key, in local units.
	for i := 0; i < len(out); i += 3 {
		d := math.Sqrt(sq(float64(out[i]-base[i])) + sq(float64(out[i+1]-base[i+1])) + sq(float64(out[i+2]-base[i+2])))
		if d > 0 {
			moved++
			most = max(most, d)
		}
	}
	var steps []bridge.Step
	if !st.HasKeys {
		steps = append(steps, bridge.Call(obj+".shape_key_add").KW(map[string]any{"name": "Basis", "from_mix": false}))
	}
	steps = append(steps, bridge.Call(obj+".shape_key_add").KW(map[string]any{"name": in.Name, "from_mix": false}))
	// Object.shape_key_add gives the new key value 1 (measured, Blender
	// 5.3); a new key starts at 0, as the UI's + does, unless asked.
	props["value"] = 0.0
	if in.Value != nil {
		props["value"] = *in.Value
	}
	steps = append(steps, bridge.Set(kb, props))
	steps = append(steps, bridge.Call(kb+".data.foreach_set", "co", out), bridge.Call(obj+".data.update"))
	if _, err := s.batch(ctx, req, "shape key", steps...); err != nil {
		return nil, err
	}
	return map[string]any{"object": in.Object, "name": in.Name, "relative_key": rel, "vertices": len(out) / 3,
		"moved": moved, "largest_move": math.Round(most*1e6) / 1e6, "basis_created": !st.HasKeys}, nil
}

func sq(x float64) float64 { return x * x }
