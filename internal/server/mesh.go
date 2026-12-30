package server

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type meshOp struct {
	Operator string         `json:"operator" jsonschema:"a mesh.* or uv.* operator, e.g. mesh.subdivide, mesh.extrude_region_move, mesh.inset, mesh.bevel, mesh.remove_doubles, mesh.flip_normals, mesh.normals_make_consistent"`
	Kwargs   map[string]any `json:"kwargs,omitempty" jsonschema:"its settings, e.g. {\"number_cuts\": 2} for subdivide, {\"thickness\": 0.1} for inset, {\"offset\": 0.05, \"segments\": 3} for bevel"`
}

type editMeshIn struct {
	Object     string   `json:"object"`
	Select     string   `json:"select,omitempty" jsonschema:"what to select first: ALL (default), NONE, or KEEP the current selection"`
	Operations []meshOp `json:"operations" jsonschema:"edit-mode operators, run in order"`
}

type uvIn struct {
	Object       string  `json:"object"`
	Method       string  `json:"method,omitempty" jsonschema:"SMART (default; good for hard-surface props), UNWRAP (uses seams), CUBE, SPHERE or CYLINDER projection"`
	AngleLimit   float64 `json:"angle_limit,omitempty" jsonschema:"degrees, for SMART (default 66)"`
	IslandMargin float64 `json:"island_margin,omitempty" jsonschema:"gap between UV islands, 0-1 (default 0.02)"`
}

type booleanIn struct {
	Object       string `json:"object"`
	Cutter       string `json:"cutter" jsonschema:"the object to cut with, add or intersect"`
	Operation    string `json:"operation,omitempty" jsonschema:"DIFFERENCE (default), UNION or INTERSECT"`
	Apply        *bool  `json:"apply,omitempty" jsonschema:"apply the modifier now (default true)"`
	HideCutter   *bool  `json:"hide_cutter,omitempty" jsonschema:"hide the cutter afterwards (default true)"`
	DeleteCutter bool   `json:"delete_cutter,omitempty" jsonschema:"delete the cutter once applied"`
}

type addModifierIn struct {
	Object   string         `json:"object"`
	Type     string         `json:"type" jsonschema:"SUBSURF, BEVEL, MIRROR, ARRAY, SOLIDIFY, BOOLEAN, DECIMATE, WEIGHTED_NORMAL, SCREW, SIMPLE_DEFORM, CURVE, WIREFRAME, SKIN, REMESH, TRIANGULATE, DISPLACE, SHRINKWRAP, NODES, ..."`
	Name     string         `json:"name,omitempty"`
	Settings map[string]any `json:"settings,omitempty" jsonschema:"modifier properties, e.g. SUBSURF {\"levels\": 2, \"render_levels\": 3}; BEVEL {\"width\": 0.02, \"segments\": 3}; ARRAY {\"count\": 5, \"relative_offset_displace\": [1.1, 0, 0]}; MIRROR {\"use_axis\": [true, false, false]}; SOLIDIFY {\"thickness\": 0.05}; NODES {\"node_group\": {\"$node_group\": \"Name\"}}"`
}

type modifierIn struct {
	Object   string `json:"object"`
	Modifier string `json:"modifier" jsonschema:"modifier name (see blender_get_object_info)"`
}

type setModifierIn struct {
	Object   string         `json:"object"`
	Modifier string         `json:"modifier"`
	Settings map[string]any `json:"settings"`
}

func modPath(object, modifier string) string {
	return bridge.Item(bridge.Obj(object)+".modifiers", modifier)
}

func (s *Server) registerMesh() {
	add(s, &mcp.Tool{
		Name:        "blender_edit_mesh",
		Description: "Run edit-mode mesh operators (extrude, inset, bevel, subdivide, loop cut, merge, ...) on an object, on all of it by default. The object is put back in object mode after.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in editMeshIn) (any, error) {
		if len(in.Operations) == 0 {
			return nil, fmt.Errorf("operations is required")
		}
		sel := selection(in.Object, nil)
		var steps []bridge.Step
		switch strings.ToUpper(in.Select) {
		case "", "ALL":
			steps = append(steps, bridge.Op("mesh.select_all", map[string]any{"action": "SELECT"}).Ctx(sel).Mode("EDIT"))
		case "NONE":
			steps = append(steps, bridge.Op("mesh.select_all", map[string]any{"action": "DESELECT"}).Ctx(sel).Mode("EDIT"))
		case "KEEP":
		default:
			return nil, fmt.Errorf("select %q: want ALL, NONE or KEEP", in.Select)
		}
		for _, op := range in.Operations {
			if !strings.HasPrefix(op.Operator, "mesh.") && !strings.HasPrefix(op.Operator, "uv.") {
				return nil, fmt.Errorf("%q is not a mesh.* or uv.* operator; use blender_call_operator for others", op.Operator)
			}
			if err := s.opts.checkOperator(op.Operator); err != nil {
				return nil, err
			}
			kw, _ := resolveRefs(orEmpty(op.Kwargs)).(map[string]any)
			steps = append(steps, bridge.Op(op.Operator, kw).Ctx(sel).Mode("EDIT"))
		}
		if _, err := s.batch(ctx, req, "edit mesh", steps...); err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, in.Object)
	})

	add(s, &mcp.Tool{
		Name:        "blender_uv_unwrap",
		Description: "UV-unwrap a mesh so textures map onto it (Godot needs UVs for any textured material).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in uvIn) (any, error) {
		margin := in.IslandMargin
		if margin == 0 {
			margin = 0.02
		}
		var op bridge.Step
		switch strings.ToUpper(in.Method) {
		case "", "SMART":
			angle := in.AngleLimit
			if angle == 0 {
				angle = 66
			}
			op = bridge.Op("uv.smart_project", map[string]any{"angle_limit": angle * math.Pi / 180, "island_margin": margin})
		case "UNWRAP":
			op = bridge.Op("uv.unwrap", map[string]any{"margin": margin})
		case "CUBE":
			op = bridge.Op("uv.cube_project", nil)
		case "SPHERE":
			op = bridge.Op("uv.sphere_project", nil)
		case "CYLINDER":
			op = bridge.Op("uv.cylinder_project", nil)
		default:
			return nil, fmt.Errorf("method %q: want SMART, UNWRAP, CUBE, SPHERE or CYLINDER", in.Method)
		}
		sel := selection(in.Object, nil)
		_, err := s.batch(ctx, req, "uv unwrap",
			bridge.Op("mesh.select_all", map[string]any{"action": "SELECT"}).Ctx(sel).Mode("EDIT"),
			op.Ctx(sel).Mode("EDIT"),
		)
		return map[string]any{"object": in.Object, "method": strings.ToUpper(in.Method)}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_boolean",
		Description: "Cut one object with another (or union/intersect them): the quick way to make holes, slots and combined shapes.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in booleanIn) (any, error) {
		op := strings.ToUpper(in.Operation)
		if op == "" {
			op = "DIFFERENCE"
		}
		steps := []bridge.Step{
			bridge.Call(bridge.Obj(in.Object)+".modifiers.new", "Boolean", "BOOLEAN"),
			bridge.Set("$0", map[string]any{"operation": op, "object": bridge.Ref(bridge.Obj(in.Cutter))}),
		}
		apply := orTrue(in.Apply)
		if apply {
			steps = append(steps, bridge.Op("object.modifier_apply", map[string]any{"modifier": bridge.Ref("$0.name")}).Ctx(selection(in.Object, nil)))
		}
		if in.DeleteCutter && apply {
			steps = append(steps, bridge.Call("bpy.data.objects.remove", bridge.Ref(bridge.Obj(in.Cutter))).KW(map[string]any{"do_unlink": true}))
		} else if in.HideCutter == nil || *in.HideCutter {
			steps = append(steps, bridge.Call(bridge.Obj(in.Cutter)+".hide_set", true),
				bridge.Set(bridge.Obj(in.Cutter), map[string]any{"hide_render": true}))
		}
		if _, err := s.batch(ctx, req, "boolean "+op, steps...); err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, in.Object)
	})
}

func (s *Server) registerModifiers() {
	add(s, &mcp.Tool{
		Name:        "blender_add_modifier",
		Description: "Add a modifier (subdivision, bevel, mirror, array, solidify, boolean, geometry nodes, ...) and set its properties. Modifiers are non-destructive until applied; glTF export applies them by default." + refsHelp,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in addModifierIn) (any, error) {
		name := in.Name
		if name == "" {
			name = titleCase(in.Type)
		}
		steps := []bridge.Step{bridge.Call(bridge.Obj(in.Object)+".modifiers.new", name, strings.ToUpper(in.Type))}
		if len(in.Settings) > 0 {
			vals, _ := resolveRefs(in.Settings).(map[string]any)
			steps = append(steps, bridge.Set("$0", vals))
		}
		steps = append(steps, bridge.Get("$0", "name", "type"))
		res, err := s.batch(ctx, req, "add modifier", steps...)
		if err != nil {
			return nil, err
		}
		got, err := decode[map[string]any](res[len(res)-1])
		if err != nil {
			return nil, err
		}
		return s.modifierInfo(ctx, req, in.Object, fmt.Sprint(got["name"]))
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_modifier",
		Description: "Change a modifier's properties." + refsHelp,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in setModifierIn) (any, error) {
		vals, _ := resolveRefs(in.Settings).(map[string]any)
		if _, err := s.batch(ctx, req, "set modifier", bridge.Set(modPath(in.Object, in.Modifier), vals)); err != nil {
			return nil, err
		}
		return s.modifierInfo(ctx, req, in.Object, in.Modifier)
	})

	add(s, &mcp.Tool{
		Name:        "blender_get_modifier",
		Description: "Every property of one modifier.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in modifierIn) (any, error) {
		return s.modifierInfo(ctx, req, in.Object, in.Modifier)
	})

	add(s, &mcp.Tool{
		Name:        "blender_apply_modifier",
		Description: "Apply a modifier, baking its effect into the mesh.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in modifierIn) (any, error) {
		if _, err := s.batch(ctx, req, "apply modifier",
			bridge.Op("object.modifier_apply", map[string]any{"modifier": in.Modifier}).Ctx(selection(in.Object, nil))); err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, in.Object)
	})

	add(s, &mcp.Tool{
		Name:        "blender_remove_modifier",
		Description: "Remove a modifier without applying it.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in modifierIn) (any, error) {
		_, err := s.batch(ctx, req, "remove modifier",
			bridge.Call(bridge.Obj(in.Object)+".modifiers.remove", bridge.Ref(modPath(in.Object, in.Modifier))))
		return map[string]any{"removed": in.Modifier, "object": in.Object}, err
	})
}

// modifierInfo reads every RNA property of a modifier, so the model sees
// what it can set without a schema per modifier type.
func (s *Server) modifierInfo(ctx context.Context, req *mcp.CallToolRequest, object, modifier string) (any, error) {
	return s.rnaProps(ctx, req, modPath(object, modifier), "")
}

// rnaProps reads every visible RNA property of the struct at path, minus
// those its base type (a bpy.types path, or "") also has: the identifiers
// first, then their values.
func (s *Server) rnaProps(ctx context.Context, req *mcp.CallToolRequest, path, base string) (map[string]any, error) {
	steps := []bridge.Step{bridge.List(path+".bl_rna.properties", "identifier", "is_hidden")}
	if base != "" {
		steps = append(steps, bridge.List(base+".bl_rna.properties", "identifier"))
	}
	res, err := s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, err
	}
	all, err := decode[[]struct {
		ID     string `json:"identifier"`
		Hidden bool   `json:"is_hidden"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{"rna_type": true}
	if base != "" {
		inherited, err := decode[[]struct {
			ID string `json:"identifier"`
		}](res[1])
		if err != nil {
			return nil, err
		}
		for _, p := range inherited {
			skip[p.ID] = true
		}
	}
	var ids []string
	for _, p := range all {
		if !p.Hidden && !skip[p.ID] {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) == 0 {
		return map[string]any{}, nil
	}
	res, err = s.batch(ctx, req, "", bridge.Get(path, ids...).Depth(2))
	if err != nil {
		return nil, err
	}
	return decode[map[string]any](res[0])
}
