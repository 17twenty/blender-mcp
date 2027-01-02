package server

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/deform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type paintRegionIn struct {
	Object   string          `json:"object" jsonschema:"the mesh to paint (skinned or not)"`
	Name     string          `json:"name,omitempty" jsonschema:"the mask's colour attribute name (default \"Paint Mask\"); rerunning with the same name replaces that mask and reuses its material nodes"`
	Regions  []deform.Region `json:"regions" jsonschema:"soft regions in REST-pose world space, as in blender_soft_deform: [{center, radius or radii, falloff, mirror_x, strength}]"`
	Combine  string          `json:"combine,omitempty" jsonschema:"MAX (default): overlapping regions keep the larger weight; ADD: weights sum, clamped to 1"`
	DataType string          `json:"data_type,omitempty" jsonschema:"FLOAT_COLOR (default, a float colour attribute) or BYTE_COLOR (8-bit vertex colours)"`

	Material string    `json:"material,omitempty" jsonschema:"also wire the mask into this material: a Color Attribute node and a Mix (RGBA) node are put in front of the Principled BSDF's input, keeping what fed it outside the mask"`
	Input    string    `json:"input,omitempty" jsonschema:"the Principled BSDF input to paint (default \"Base Color\"); any input, e.g. Roughness"`
	Color    []float64 `json:"color,omitempty" jsonschema:"[r, g, b] or [r, g, b, a] linear colour painted at full mask"`
	Value    *float64  `json:"value,omitempty" jsonschema:"a plain value painted at full mask instead of color, for a float input like Roughness"`
	Blend    string    `json:"blend,omitempty" jsonschema:"the Mix node's blend_type: MIX (default, replace), MULTIPLY (darken by the colour), DARKEN, OVERLAY, SCREEN, ADD, ..."`
}

// paintPrefix names the nodes a paint mask adds, so a rerun finds them.
const paintPrefix = "Paint "

func (s *Server) registerPaintRegion() {
	add(s, &mcp.Tool{
		Name: "blender_paint_region",
		Description: "Paint a soft per-vertex mask on a mesh from blender_soft_deform-style regions (center, radius or radii, falloff, mirror_x, strength), " +
			"measured in REST-pose world space (any armature deforming or parenting the mesh is put in rest while the positions are read, then restored). " +
			"The weights are computed per vertex and stored as a POINT colour attribute (grey = weight), so the mask rides on the vertices and follows the rig in every pose: " +
			"unlike a shader mask in world or object coordinates, it cannot slide. With material, it is wired in front of a Principled BSDF input (Base Color by default): " +
			"a Color Attribute node reads the mask into the Factor of a Mix (RGBA) node whose A keeps whatever fed that input before (its node link or plain value) " +
			"and whose B is color (or value), blended by blend (MIX, MULTIPLY, ...). Rerunning with the same name replaces the mask and updates those nodes instead of stacking new ones. " +
			"Uses: scalp colour under a parting, blush, freckle density, dirt, a garment tint. To make it permanent, run blender_bake_texture afterwards: " +
			"baking the albedo folds the mix into the image and relinks Base Color to it. " +
			"The mask is never made the mesh's active or render colour attribute (those stay as they were, or none), so a default glTF export (vertex_colors true) leaves it out: " +
			"it exports only the colour attributes a material reads, or the render one on a mesh without material. " +
			"glTF: the Mix node does not export, and the mask is not written even when wired into it, so bake first to keep the paint.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in paintRegionIn) (any, error) {
		if in.Object == "" {
			return nil, fmt.Errorf("object is required")
		}
		name := or(in.Name, "Paint Mask")
		dataType := strings.ToUpper(or(in.DataType, "FLOAT_COLOR"))
		if dataType != "FLOAT_COLOR" && dataType != "BYTE_COLOR" {
			return nil, fmt.Errorf("data_type %q: want FLOAT_COLOR or BYTE_COLOR", in.DataType)
		}
		var paint []float64
		if in.Material != "" {
			switch {
			case in.Color != nil && in.Value != nil:
				return nil, fmt.Errorf("give color or value, not both")
			case in.Color != nil:
				c, err := rgba(in.Color)
				if err != nil {
					return nil, err
				}
				paint = c
			case in.Value != nil:
				paint = []float64{*in.Value, *in.Value, *in.Value, 1}
			default:
				return nil, fmt.Errorf("material needs color (or value) to paint")
			}
		}
		// Validate the regions before touching the scene.
		if _, err := deform.Mask(nil, in.Regions, in.Combine); err != nil {
			return nil, err
		}

		obj := bridge.Obj(in.Object)
		res, err := s.batch(ctx, req, "", bridge.Get(obj, "type", "parent"))
		if err != nil {
			return nil, err
		}
		type ref struct{ Name, Type string }
		info, err := decode[struct {
			Type   string `json:"type"`
			Parent *ref   `json:"parent"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		if info.Type != "MESH" {
			return nil, fmt.Errorf("%q is a %s, not a mesh", in.Object, info.Type)
		}
		mods, err := s.modifiersOf(ctx, req, obj)
		if err != nil {
			return nil, err
		}
		if res, err = s.batch(ctx, req, "", bridge.List(obj+".data.color_attributes", "name", "data_type", "domain"),
			bridge.Get(obj+".data.color_attributes", "active_color_name", "default_color_name")); err != nil {
			return nil, err
		}
		attrs, err := decode[[]struct {
			Name     string `json:"name"`
			DataType string `json:"data_type"`
			Domain   string `json:"domain"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		// The mesh's own active and render (default) colours: a new colour
		// attribute on a mesh without one becomes both, and glTF exports the
		// render colour as COLOR_0 on a mesh without material, which viewers
		// multiply into base colour. The mask is never left as either.
		cur, err := decode[struct {
			Active  string `json:"active_color_name"`
			Default string `json:"default_color_name"`
		}](res[1])
		if err != nil {
			return nil, err
		}
		keep := func(n string) string {
			if n == name {
				return ""
			}
			return n
		}
		colorNames := map[string]any{"active_color_name": keep(cur.Active), "default_color_name": keep(cur.Default)}

		// Every armature that moves the mesh: its Armature modifiers' and a
		// bone or armature parent's.
		var arms []string
		seen := map[string]bool{}
		addArm := func(n string) {
			if n != "" && !seen[n] {
				seen[n] = true
				arms = append(arms, n)
			}
		}
		for _, m := range mods {
			if m.Type == "ARMATURE" && m.Object != nil {
				addArm(m.Object.Name)
			}
		}
		if info.Parent != nil && info.Parent.Type == "ARMATURE" {
			addArm(info.Parent.Name)
		}
		var steps []bridge.Step
		for _, a := range arms {
			steps = append(steps, bridge.Get(bridge.Obj(a)+".data", "pose_position"))
		}
		var poses []string
		if len(steps) > 0 {
			if res, err = s.batch(ctx, req, "", steps...); err != nil {
				return nil, err
			}
			for _, r := range res {
				p, err := decode[struct {
					PosePosition string `json:"pose_position"`
				}](r)
				if err != nil {
					return nil, err
				}
				poses = append(poses, p.PosePosition)
			}
		}

		// Rest-pose positions: the evaluated mesh with every armature in
		// REST (shape keys and other modifiers included), or the base mesh
		// when a modifier changes the vertex count.
		dg := "bpy.context.evaluated_depsgraph_get()"
		steps = nil
		for _, a := range arms {
			steps = append(steps, bridge.Set(bridge.Obj(a)+".data", map[string]any{"pose_position": "REST"}))
		}
		n := len(steps)
		steps = append(steps, bridge.Call("bpy.context.view_layer.update"),
			bridge.Get(obj, "matrix_world").Depth(3),
			bridge.Array(obj+".data.vertices", "co", 3, "float"),
			bridge.Array(obj+".evaluated_get("+dg+").data.vertices", "co", 3, "float"))
		for i, a := range arms {
			steps = append(steps, bridge.Set(bridge.Obj(a)+".data", map[string]any{"pose_position": or(poses[i], "POSE")}))
		}
		steps = append(steps, bridge.Call("bpy.context.view_layer.update"))
		if res, err = s.batch(ctx, req, "", steps...); err != nil {
			return nil, err
		}
		mwv, err := decode[struct {
			MW [][]float64 `json:"matrix_world"`
		}](res[n+1])
		if err != nil {
			return nil, err
		}
		base, err := decodeFloats(res[n+2])
		if err != nil {
			return nil, err
		}
		evald, err := decodeFloats(res[n+3])
		if err != nil {
			return nil, err
		}
		src := evald
		if len(evald) != len(base) {
			src = base
		}
		mw := rowsToMat4(mwv.MW)
		co := make([]float64, len(src))
		for i := 0; i+2 < len(src); i += 3 {
			p := transformPoint(mw, [3]float64{float64(src[i]), float64(src[i+1]), float64(src[i+2])})
			copy(co[i:i+3], p[:])
		}
		w, err := deform.Mask(co, in.Regions, in.Combine)
		if err != nil {
			return nil, err
		}

		colors := make([]float32, 4*len(w))
		painted, full, sum := 0, 0, 0.0
		for i, x := range w {
			v := float32(x)
			colors[4*i], colors[4*i+1], colors[4*i+2], colors[4*i+3] = v, v, v, 1
			if x > 0 {
				painted++
			}
			if x >= 0.999 {
				full++
			}
			sum += x
		}

		// Replace the attribute: reuse it when it already matches, else
		// remove and recreate it.
		ca := obj + ".data.color_attributes"
		steps = nil
		reuse, replaced := false, false
		for _, a := range attrs {
			if a.Name == name {
				replaced = true
				if a.DataType == dataType && a.Domain == "POINT" {
					reuse = true
				} else {
					steps = append(steps, bridge.Call(ca+".remove", bridge.Ref(bridge.Item(ca, name))))
				}
			}
		}
		if !reuse {
			steps = append(steps, bridge.Call(ca+".new", name, dataType, "POINT"))
		}
		steps = append(steps, bridge.Call(bridge.Item(ca, name)+".data.foreach_set", "color", colors),
			bridge.Set(ca, colorNames), bridge.Call(obj+".data.update"))
		if _, err := s.batch(ctx, req, "paint region", steps...); err != nil {
			return nil, err
		}

		out := map[string]any{
			"object": in.Object, "attribute": name, "data_type": dataType, "vertices": len(w),
			"painted": painted, "full": full, "mean": round5(sum / math.Max(1, float64(len(w)))),
			"rest_armatures": arms, "replaced": replaced,
		}
		if in.Material != "" {
			wiring, err := s.paintWire(ctx, req, in.Material, or(in.Input, "Base Color"), name, paint, strings.ToUpper(or(in.Blend, "MIX")))
			if err != nil {
				return nil, err
			}
			out["material"] = wiring
		}
		return out, nil
	})
}

// paintWire puts "Paint <name> Mask" (Color Attribute) and "Paint <name>
// Mix" (Mix RGBA) in front of the Principled input, or updates them on a
// rerun. The Mix's A is whatever fed the input before.
func (s *Server) paintWire(ctx context.Context, req *mcp.CallToolRequest, material, input, name string, paint []float64, blend string) (map[string]any, error) {
	bsdf, err := s.principled(ctx, req, material)
	if err != nil {
		return nil, err
	}
	tree := matPath(material) + ".node_tree"
	maskName, mixName := paintPrefix+name+" Mask", paintPrefix+name+" Mix"
	mask, mix := bridge.Item(tree+".nodes", maskName), bridge.Item(tree+".nodes", mixName)
	in := bridge.Item(bsdf+".inputs", input)
	res, err := s.batch(ctx, req, "", bridge.List(tree+".nodes", "name", "location"),
		bridge.Get(in, "default_value", "type"),
		bridge.List(in+".links").Props(map[string]string{"node": "from_node.name", "socket": "from_socket.identifier"}))
	if err != nil {
		return nil, fmt.Errorf("material %q: input %q: %w", material, input, err)
	}
	nodes, err := decode[[]struct {
		Name     string    `json:"name"`
		Location []float64 `json:"location"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	var bsdfLoc []float64
	exists := false
	for _, n := range nodes {
		if n.Name == mixName {
			exists = true
		}
		if bridge.Item(tree+".nodes", n.Name) == bsdf {
			bsdfLoc = n.Location
		}
	}
	if len(bsdfLoc) < 2 {
		bsdfLoc = []float64{0, 0}
	}
	val, err := decode[struct {
		Value any    `json:"default_value"`
		Type  string `json:"type"`
	}](res[1])
	if err != nil {
		return nil, err
	}
	links, err := decode[[]struct{ Node, Socket string }](res[2])
	if err != nil {
		return nil, err
	}
	mixVals := map[string]any{"blend_type": blend, "inputs[" + mixB + "].default_value": paint, "inputs[" + mixFac + "].default_value": 0.0}
	out := map[string]any{"material": material, "input": input, "mask_node": maskName, "mix_node": mixName, "blend": blend}
	if exists {
		// A rerun: the nodes stay, with the new colour and blend, and A keeps
		// its original source.
		if _, err := s.batch(ctx, req, "paint region", bridge.Set(mix, mixVals),
			bridge.Set(mask, map[string]any{"layer_name": name})); err != nil {
			return nil, err
		}
		out["reused"] = true
		return out, nil
	}

	var prev []float64
	var prevSock string
	if len(links) > 0 {
		node := bridge.Item(tree+".nodes", links[0].Node)
		socks, err := s.nodeSockets(ctx, req, node, "outputs")
		if err != nil {
			return nil, err
		}
		i, err := pickSocket(socks, links[0].Socket, "outputs", links[0].Node)
		if err != nil {
			return nil, err
		}
		prevSock = socket(node, "outputs", fmt.Sprint(i))
		out["previous"] = links[0].Node
	} else {
		switch v := val.Value.(type) {
		case float64:
			prev = []float64{v, v, v, 1}
		case []any:
			for _, x := range v {
				f, _ := x.(float64)
				prev = append(prev, f)
			}
			for len(prev) < 4 {
				prev = append(prev, 1)
			}
			prev = prev[:4]
		default:
			return nil, fmt.Errorf("input %q has no plain value to keep (%T)", input, val.Value)
		}
		out["previous"] = prev
	}
	x, y := bsdfLoc[0], bsdfLoc[1]
	steps := []bridge.Step{
		bridge.Call(tree+".nodes.new", "ShaderNodeVertexColor"),
		bridge.Set("$0", map[string]any{"name": maskName, "label": maskName, "layer_name": name, "location": []float64{x - 600, y - 250}}),
		bridge.Call(tree+".nodes.new", "ShaderNodeMix"),
		// data_type first: it decides which sockets the inputs set.
		bridge.Set("$2", map[string]any{"data_type": "RGBA"}),
		bridge.Set("$2", map[string]any{"name": mixName, "label": mixName, "location": []float64{x - 300, y - 100}}),
		bridge.Set("$2", mixVals),
		bridge.Call(tree+".links.new", bridge.Ref(`$0.outputs["Color"]`), bridge.Ref("$2.inputs["+mixFac+"]")),
		bridge.Call(tree+".links.new", bridge.Ref("$2.outputs["+mixResult+"]"), bridge.Ref(in)),
	}
	if prevSock != "" {
		steps = append(steps, bridge.Call(tree+".links.new", bridge.Ref(prevSock), bridge.Ref("$2.inputs["+mixA+"]")))
	} else {
		steps = append(steps, bridge.Set("$2", map[string]any{"inputs[" + mixA + "].default_value": prev}))
	}
	if _, err := s.batch(ctx, req, "paint region", steps...); err != nil {
		return nil, err
	}
	out["reused"] = false
	return out, nil
}
