package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

const activePath = "bpy.context.view_layer.objects.active"

type objectIn struct {
	Name string `json:"name" jsonschema:"object name"`
}

type createObjectIn struct {
	Type       string         `json:"type,omitempty" jsonschema:"CUBE (default), UV_SPHERE (or SPHERE), ICO_SPHERE, CYLINDER, CONE, TORUS, PLANE, CIRCLE, GRID, MONKEY, EMPTY, TEXT or BEZIER_CURVE"`
	Name       string         `json:"name,omitempty"`
	Location   []float64      `json:"location,omitempty" jsonschema:"[x, y, z]"`
	Rotation   []float64      `json:"rotation,omitempty" jsonschema:"[x, y, z] in degrees"`
	Scale      []float64      `json:"scale,omitempty" jsonschema:"[x, y, z]"`
	Size       float64        `json:"size,omitempty" jsonschema:"full edge length for CUBE, PLANE, GRID, MONKEY; RADIUS, not diameter, for SPHERE, UV_SPHERE, ICO_SPHERE, CYLINDER, CONE (base), CIRCLE, TORUS (major), EMPTY, TEXT, BEZIER_CURVE. A 1 m ball is size 0.5"`
	Collection string         `json:"collection,omitempty" jsonschema:"put it in this collection (created if missing)"`
	Options    map[string]any `json:"options,omitempty" jsonschema:"extra operator settings, e.g. {\"segments\": 64, \"ring_count\": 32} for a sphere, {\"vertices\": 6, \"depth\": 0.2} for a cylinder, {\"x_subdivisions\": 10} for a grid"`
}

var primitives = map[string]struct{ op, size string }{
	"CUBE":         {"mesh.primitive_cube_add", "size"},
	"UV_SPHERE":    {"mesh.primitive_uv_sphere_add", "radius"},
	"SPHERE":       {"mesh.primitive_uv_sphere_add", "radius"},
	"ICO_SPHERE":   {"mesh.primitive_ico_sphere_add", "radius"},
	"CYLINDER":     {"mesh.primitive_cylinder_add", "radius"},
	"CONE":         {"mesh.primitive_cone_add", "radius1"},
	"TORUS":        {"mesh.primitive_torus_add", "major_radius"},
	"PLANE":        {"mesh.primitive_plane_add", "size"},
	"CIRCLE":       {"mesh.primitive_circle_add", "radius"},
	"GRID":         {"mesh.primitive_grid_add", "size"},
	"MONKEY":       {"mesh.primitive_monkey_add", "size"},
	"EMPTY":        {"object.empty_add", "radius"},
	"TEXT":         {"object.text_add", "radius"},
	"BEZIER_CURVE": {"curve.primitive_bezier_curve_add", "radius"},
}

type createMeshIn struct {
	Name     string      `json:"name"`
	Vertices [][]float64 `json:"vertices" jsonschema:"[[x, y, z], ...]"`
	Faces    [][]int     `json:"faces,omitempty" jsonschema:"each face a list of vertex indices, counter-clockwise seen from outside"`
	Edges    [][]int     `json:"edges,omitempty" jsonschema:"loose edges as vertex index pairs"`
	Location []float64   `json:"location,omitempty"`
	Smooth   bool        `json:"smooth,omitempty" jsonschema:"smooth shading"`
}

type deleteIn struct {
	Name  string   `json:"name,omitempty"`
	Names []string `json:"names,omitempty" jsonschema:"several objects at once"`
}

type duplicateIn struct {
	Name     string    `json:"name"`
	NewName  string    `json:"new_name,omitempty"`
	Linked   bool      `json:"linked,omitempty" jsonschema:"share the mesh data (an instance) instead of copying it"`
	Location []float64 `json:"location,omitempty" jsonschema:"where to put the copy; default on top of the original"`
}

type transformIn struct {
	Name          string    `json:"name"`
	Location      []float64 `json:"location,omitempty" jsonschema:"[x, y, z]"`
	Rotation      []float64 `json:"rotation,omitempty" jsonschema:"[x, y, z] in degrees"`
	RotationEuler []float64 `json:"rotation_euler,omitempty" jsonschema:"[x, y, z] in radians"`
	Scale         []float64 `json:"scale,omitempty" jsonschema:"[x, y, z]"`
}

type renameIn struct {
	Name    string `json:"name"`
	NewName string `json:"new_name"`
}

type parentIn struct {
	Child         string `json:"child"`
	Parent        string `json:"parent,omitempty" jsonschema:"omit to clear the parent"`
	Bone          string `json:"bone,omitempty" jsonschema:"with an armature parent: follow this bone rigidly (eyes, teeth, props in a hand) instead of the whole armature"`
	KeepTransform *bool  `json:"keep_transform,omitempty" jsonschema:"keep the child where it is in the world (default true)"`
}

type selectIn struct {
	Names  []string `json:"names"`
	Active string   `json:"active,omitempty" jsonschema:"make this the active object; default the first name"`
	Extend bool     `json:"extend,omitempty" jsonschema:"add to the selection instead of replacing it"`
}

type joinIn struct {
	Objects []string `json:"objects" jsonschema:"meshes to merge"`
	Into    string   `json:"into" jsonschema:"the object they merge into (keeps its name and origin)"`
}

type applyTransformIn struct {
	Name     string `json:"name"`
	Location *bool  `json:"location,omitempty"`
	Rotation *bool  `json:"rotation,omitempty"`
	Scale    *bool  `json:"scale,omitempty"`
}

type originIn struct {
	Name string `json:"name"`
	To   string `json:"to" jsonschema:"GEOMETRY (centre of the mesh), BOTTOM (centre of the base, the usual choice for game props), CURSOR, CENTER_OF_MASS, or GEOMETRY_TO_ORIGIN (move the mesh instead)"`
}

type shadeIn struct {
	Names []string `json:"names"`
	Mode  string   `json:"mode" jsonschema:"SMOOTH, FLAT, or AUTO (smooth, keeping edges sharper than angle)"`
	Angle float64  `json:"angle,omitempty" jsonschema:"degrees, for AUTO (default 30)"`
}

type visibilityIn struct {
	Name         string `json:"name"`
	Hidden       *bool  `json:"hidden,omitempty" jsonschema:"hide in the viewport"`
	HideRender   *bool  `json:"hide_render,omitempty" jsonschema:"leave out of renders"`
	HideViewport *bool  `json:"hide_viewport,omitempty" jsonschema:"disable in viewports entirely"`
}

type collectionIn struct {
	Name   string `json:"name"`
	Parent string `json:"parent,omitempty" jsonschema:"parent collection; default the scene's root"`
}

type moveCollectionIn struct {
	Objects    []string `json:"objects"`
	Collection string   `json:"collection" jsonschema:"created if missing"`
}

func (s *Server) registerObjects() {
	add(s, &mcp.Tool{
		Name:        "blender_get_object_info",
		Description: "One object in detail: transform, dimensions, parent and children, collections, materials, modifiers, constraints, custom properties, and mesh/armature/camera/light data.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in objectIn) (any, error) {
		return s.objectInfo(ctx, req, in.Name)
	})

	add(s, &mcp.Tool{
		Name:        "blender_create_object",
		Description: "Add a primitive (cube, sphere, cylinder, cone, torus, plane, grid, monkey...), an empty, text or a curve. Returns the new object's details.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in createObjectIn) (any, error) {
		// CUBE when omitted, as the original server did: its calls left type
		// out and were refused here while type was required.
		kind := strings.ToUpper(strings.TrimSpace(or(in.Type, "CUBE")))
		p, ok := primitives[kind]
		if !ok {
			return nil, fmt.Errorf("type %q: want one of %s", in.Type, strings.Join(sortedKeys(primitives), ", "))
		}
		kwargs := map[string]any{}
		for k, v := range in.Options {
			kwargs[k] = v
		}
		if in.Location != nil {
			kwargs["location"] = in.Location
		}
		if in.Rotation != nil {
			kwargs["rotation"] = deg(in.Rotation)
		}
		if in.Size > 0 {
			kwargs[p.size] = in.Size
		}
		set := map[string]any{}
		if in.Name != "" {
			set["name"] = in.Name
		}
		if in.Scale != nil {
			set["scale"] = in.Scale
		}
		res, err := s.batch(ctx, req, "create "+kind,
			bridge.Op(p.op, kwargs),
			bridge.Set(activePath, set),
			bridge.Get(activePath, "name"),
		)
		if err != nil {
			return nil, err
		}
		name, err := nameOf(res[2])
		if err != nil {
			return nil, err
		}
		if in.Collection != "" {
			if err := s.moveToCollection(ctx, req, []string{name}, in.Collection); err != nil {
				return nil, err
			}
		}
		return s.objectInfo(ctx, req, name)
	})

	add(s, &mcp.Tool{
		Name:        "blender_create_mesh",
		Description: "Build a mesh object from vertices and faces: the precise way to model a shape no primitive gives you.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in createMeshIn) (any, error) {
		if in.Name == "" || len(in.Vertices) == 0 {
			return nil, fmt.Errorf("name and vertices are required")
		}
		return s.buildMesh(ctx, req, "create mesh", in)
	})

	add(s, &mcp.Tool{
		Name:        "blender_delete_object",
		Description: "Delete one or more objects.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in deleteIn) (any, error) {
		names := in.Names
		if in.Name != "" {
			names = append([]string{in.Name}, names...)
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("name or names is required")
		}
		steps := make([]bridge.Step, len(names))
		for i, n := range names {
			steps[i] = bridge.Call("bpy.data.objects.remove", bridge.Ref(bridge.Obj(n))).KW(map[string]any{"do_unlink": true})
		}
		_, err := s.batch(ctx, req, "delete", steps...)
		return map[string]any{"deleted": names}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_duplicate_object",
		Description: "Copy an object, with its own mesh or (linked) sharing the original's.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in duplicateIn) (any, error) {
		// An empty has no data to copy; find out here, not in a Python
		// conditional.
		res, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(in.Name), "data.name"))
		if err != nil {
			return nil, err
		}
		hasData, _ := decode[map[string]*string](res[0])
		steps := []bridge.Step{
			bridge.Get(bridge.Obj(in.Name)),
			bridge.Call("$0.copy"),
		}
		if !in.Linked && hasData["data.name"] != nil {
			steps = append(steps, bridge.Set("$1", map[string]any{"data": bridge.Ref("$0.data.copy()")}))
		}
		set := map[string]any{}
		if in.NewName != "" {
			set["name"] = in.NewName
		}
		if in.Location != nil {
			set["location"] = in.Location
		}
		steps = append(steps,
			bridge.Set("$1", set),
			bridge.Call("$0.users_collection[0].objects.link", bridge.Ref("$1")),
			bridge.Get("$1", "name"),
		)
		res, err = s.batch(ctx, req, "duplicate", steps...)
		if err != nil {
			return nil, err
		}
		name, err := nameOf(res[len(res)-1])
		if err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, name)
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_transform",
		Description: "Set an object's location, rotation and/or scale.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in transformIn) (any, error) {
		vals := map[string]any{}
		var steps []bridge.Step
		if in.Location != nil {
			vals["location"] = in.Location
		}
		if in.Rotation != nil {
			steps = setRotation(bridge.Obj(in.Name), deg(in.Rotation))
		} else if in.RotationEuler != nil {
			steps = setRotation(bridge.Obj(in.Name), in.RotationEuler)
		}
		if in.Scale != nil {
			vals["scale"] = in.Scale
		}
		steps = append(steps,
			bridge.Set(bridge.Obj(in.Name), vals),
			bridge.Get(bridge.Obj(in.Name)).Props(transformProps),
		)
		res, err := s.batch(ctx, req, "transform "+in.Name, steps...)
		if err != nil {
			return nil, err
		}
		return withDegrees(res[len(res)-1])
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_name",
		Description: "Rename an object. Blender may add a .001 suffix if the name is taken; the name it got is returned.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in renameIn) (any, error) {
		res, err := s.batch(ctx, req, "rename",
			bridge.Get(bridge.Obj(in.Name)),
			bridge.Set("$0", map[string]any{"name": in.NewName}),
			bridge.Get("$0", "name"),
		)
		if err != nil {
			return nil, err
		}
		got, err := nameOf(res[2])
		return map[string]any{"old_name": in.Name, "new_name": got}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_parent",
		Description: "Parent one object to another (or clear its parent), keeping it where it is in the world by default. Give bone to attach rigidly to one bone of an armature.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in parentIn) (any, error) {
		keep := in.KeepTransform == nil || *in.KeepTransform
		if in.Bone != "" && in.Parent == "" {
			return nil, fmt.Errorf("bone needs parent: the armature that has it")
		}
		steps := []bridge.Step{bridge.Get(bridge.Obj(in.Child)), bridge.Call("$0.matrix_world.copy")}
		switch {
		case in.Parent == "":
			steps = append(steps, bridge.Set("$0", map[string]any{"parent": nil, "parent_type": "OBJECT"}))
		case in.Bone != "":
			// Look the bone up first so a wrong name fails with Blender's
			// KeyError rather than silently parenting to the armature.
			steps = append(steps, bridge.Get(bridge.Item(bridge.Obj(in.Parent)+".data.bones", in.Bone)),
				bridge.Set("$0", map[string]any{"parent": bridge.Ref(bridge.Obj(in.Parent)), "parent_type": "BONE", "parent_bone": in.Bone}),
				// Setting matrix_world below solves the local transform
				// against the bone, so no inverse is needed.
				bridge.Call("$0.matrix_parent_inverse.identity"))
		default:
			steps = append(steps, bridge.Set("$0", map[string]any{"parent": bridge.Ref(bridge.Obj(in.Parent)), "parent_type": "OBJECT"}))
			// Without the inverse, the child jumps by the parent's transform.
			steps = append(steps, bridge.Set("$0", map[string]any{"matrix_parent_inverse": bridge.Ref("$0.parent.matrix_world.inverted()")}))
		}
		if keep {
			steps = append(steps, bridge.Set("$0", map[string]any{"matrix_world": bridge.Ref("$1")}))
		}
		_, err := s.batch(ctx, req, "parent", steps...)
		out := map[string]any{"child": in.Child, "parent": in.Parent}
		if in.Bone != "" {
			out["bone"] = in.Bone
		}
		return out, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_select_objects",
		Description: "Select objects and set the active one (what export_selected_gltf and many operators act on).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in selectIn) (any, error) {
		if len(in.Names) == 0 {
			return nil, fmt.Errorf("names is required")
		}
		var steps []bridge.Step
		if !in.Extend {
			clear, err := s.deselectAll(ctx, req)
			if err != nil {
				return nil, err
			}
			steps = append(steps, clear...)
		}
		for _, n := range in.Names {
			steps = append(steps, bridge.Call(bridge.Obj(n)+".select_set", true))
		}
		active := in.Active
		if active == "" {
			active = in.Names[0]
		}
		steps = append(steps, bridge.Set("bpy.context.view_layer.objects", map[string]any{"active": bridge.Ref(bridge.Obj(active))}))
		_, err := s.batch(ctx, req, "select", steps...)
		return map[string]any{"selected": in.Names, "active": active}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_join_objects",
		Description: "Merge several mesh objects into one.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in joinIn) (any, error) {
		if in.Into == "" {
			return nil, fmt.Errorf("into is required: the object the others merge into")
		}
		sel := dedupe(append([]string{in.Into}, in.Objects...))
		if len(sel) < 2 {
			return nil, fmt.Errorf("nothing to join: objects must name at least one object other than into %q", in.Into)
		}
		if _, err := s.batch(ctx, req, "join", bridge.Op("object.join", nil).Ctx(selection(in.Into, sel))); err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, in.Into)
	})

	add(s, &mcp.Tool{
		Name:        "blender_apply_transform",
		Description: "Bake an object's location/rotation/scale into its mesh, so the transform reads identity. Do this before export so Godot sees scale 1.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in applyTransformIn) (any, error) {
		kw := map[string]any{"location": orTrue(in.Location), "rotation": orTrue(in.Rotation), "scale": orTrue(in.Scale)}
		if _, err := s.batch(ctx, req, "apply transform", bridge.Op("object.transform_apply", kw).Ctx(selection(in.Name, nil))); err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, in.Name)
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_origin",
		Description: "Move an object's origin (its pivot), e.g. to the centre of its base so it sits on the floor in Godot.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in originIn) (any, error) {
		return s.setOrigin(ctx, req, in)
	})

	add(s, &mcp.Tool{
		Name:        "blender_shade",
		Description: "Smooth, flat or auto-smooth shading on mesh objects.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in shadeIn) (any, error) {
		if len(in.Names) == 0 {
			return nil, fmt.Errorf("names is required")
		}
		var step bridge.Step
		switch strings.ToUpper(in.Mode) {
		case "SMOOTH":
			step = bridge.Op("object.shade_smooth", nil)
		case "FLAT":
			step = bridge.Op("object.shade_flat", nil)
		case "AUTO":
			angle := in.Angle
			if angle == 0 {
				angle = 30
			}
			step = bridge.Op("object.shade_smooth_by_angle", map[string]any{"angle": angle * math.Pi / 180})
		default:
			return nil, fmt.Errorf("mode %q: want SMOOTH, FLAT or AUTO", in.Mode)
		}
		_, err := s.batch(ctx, req, "shade", step.Ctx(selection(in.Names[0], in.Names)))
		return map[string]any{"shaded": in.Names, "mode": strings.ToUpper(in.Mode)}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_visibility",
		Description: "Hide or show an object in the viewport and/or renders.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in visibilityIn) (any, error) {
		var steps []bridge.Step
		if in.Hidden != nil {
			steps = append(steps, bridge.Call(bridge.Obj(in.Name)+".hide_set", *in.Hidden))
		}
		vals := map[string]any{}
		if in.HideRender != nil {
			vals["hide_render"] = *in.HideRender
		}
		if in.HideViewport != nil {
			vals["hide_viewport"] = *in.HideViewport
		}
		steps = append(steps, bridge.Set(bridge.Obj(in.Name), vals),
			bridge.Get(bridge.Obj(in.Name)).Props(map[string]string{
				"hidden": "=_o.hide_get()", "hide_render": "hide_render", "hide_viewport": "hide_viewport",
			}))
		res, err := s.batch(ctx, req, "visibility", steps...)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(res[len(res)-1]), nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_create_collection",
		Description: "Create a collection (Blender's folders for objects; they become nodes in the Godot scene tree on export).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in collectionIn) (any, error) {
		parent := "bpy.context.scene.collection"
		if in.Parent != "" {
			parent = bridge.Item("bpy.data.collections", in.Parent)
		}
		res, err := s.batch(ctx, req, "create collection",
			bridge.Call("bpy.data.collections.new", in.Name),
			bridge.Call(parent+".children.link", bridge.Ref("$0")),
			bridge.Get("$0", "name"),
		)
		if err != nil {
			return nil, err
		}
		name, err := nameOf(res[2])
		return map[string]any{"created": name}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_move_to_collection",
		Description: "Move objects into a collection (out of every other one), creating it if needed.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in moveCollectionIn) (any, error) {
		err := s.moveToCollection(ctx, req, in.Objects, in.Collection)
		return map[string]any{"moved": in.Objects, "collection": in.Collection}, err
	})
}

var transformProps = map[string]string{
	"name":           "name",
	"location":       "location",
	"rotation_euler": "rotation_euler",
	"scale":          "scale",
	"dimensions":     "dimensions",
}

// withDegrees decodes a transformProps read and adds "rotation" in degrees.
func withDegrees(raw json.RawMessage) (map[string]any, error) {
	m, err := decode[map[string]any](raw)
	if err != nil {
		return nil, err
	}
	var r struct {
		R []float64 `json:"rotation_euler"`
	}
	_ = json.Unmarshal(raw, &r)
	m["rotation"] = degrees(r.R)
	return m, nil
}

func (s *Server) objectInfo(ctx context.Context, req *mcp.CallToolRequest, name string) (map[string]any, error) {
	obj := bridge.Obj(name)
	res, err := s.batch(ctx, req, "",
		bridge.Get(obj).Props(map[string]string{
			"name":           "name",
			"type":           "type",
			"location":       "location",
			"rotation_euler": "rotation_euler",
			"scale":          "scale",
			"dimensions":     "dimensions",
			"world_location": "matrix_world.translation",
			"visible":        "=_o.visible_get()",
			"hide_render":    "hide_render",
			"parent":         "parent.name",
			"parent_bone":    "parent_bone",
			"data":           "data.name",
		}).Depth(3),
		bridge.List(obj+".children", "name"),
		bridge.List(obj+".users_collection", "name"),
		bridge.List(obj+".material_slots").Props(map[string]string{"name": "material.name"}),
		bridge.List(obj+".modifiers", "name", "type", "show_viewport"),
		bridge.List(obj+".constraints", "name", "type"),
		bridge.Get(obj+".keys()"),
	)
	if err != nil {
		return nil, err
	}
	info, err := decode[map[string]any](res[0])
	if err != nil {
		return nil, err
	}
	var rot struct {
		R []float64 `json:"rotation_euler"`
	}
	_ = json.Unmarshal(res[0], &rot)
	info["rotation_degrees"] = degrees(rot.R)
	for i, key := range []string{"children", "collections"} {
		if info[key], err = names(res[1+i]); err != nil {
			return nil, err
		}
	}
	// A slot with no material reads as null, as before.
	slots, err := decode[[]struct {
		Name *string `json:"name"`
	}](res[3])
	if err != nil {
		return nil, err
	}
	mats := make([]any, len(slots))
	for i, sl := range slots {
		if sl.Name != nil {
			mats[i] = *sl.Name
		}
	}
	info["materials"] = mats
	info["modifiers"] = json.RawMessage(res[4])
	info["constraints"] = json.RawMessage(res[5])

	// Custom properties: the keys, then their values, minus the
	// underscore-prefixed ones Blender and add-ons keep for themselves.
	keys, _ := decode[[]string](res[6])
	custom := map[string]any{}
	props := map[string]string{}
	for _, k := range keys {
		if !strings.HasPrefix(k, "_") {
			props[k] = "[" + bridge.Py(k) + "]"
		}
	}
	if len(props) > 0 {
		r, err := s.batch(ctx, req, "", bridge.Get(obj).Props(props).Depth(3))
		if err != nil {
			return nil, err
		}
		if custom, err = decode[map[string]any](r[0]); err != nil {
			return nil, err
		}
	}
	info["custom_properties"] = custom

	var steps []bridge.Step
	switch info["type"] {
	case "MESH":
		steps = []bridge.Step{
			bridge.Get(obj + ".data").Props(map[string]string{
				"vertex_count": "=len(_o.vertices)", "edge_count": "=len(_o.edges)", "polygon_count": "=len(_o.polygons)",
			}),
			bridge.List(obj+".data.uv_layers", "name"),
			bridge.Get(obj + ".data.shape_keys"),
		}
	case "ARMATURE":
		steps = []bridge.Step{bridge.List(obj + ".data.bones").Props(map[string]string{"name": "name", "parent": "parent.name"})}
	case "CAMERA":
		steps = []bridge.Step{bridge.Get(obj).Props(map[string]string{"lens": "data.lens", "camera_type": "data.type", "clip_start": "data.clip_start", "clip_end": "data.clip_end"})}
	case "LIGHT":
		steps = []bridge.Step{bridge.Get(obj).Props(map[string]string{"light_type": "data.type", "energy": "data.energy", "color": "data.color"})}
	}
	if len(steps) == 0 {
		return info, nil
	}
	res, err = s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, err
	}
	switch info["type"] {
	case "MESH":
		counts, err := decode[map[string]any](res[0])
		if err != nil {
			return nil, err
		}
		for k, v := range counts {
			info[k] = v
		}
		if info["uv_layers"], err = names(res[1]); err != nil {
			return nil, err
		}
		info["shape_keys"] = []string{}
		if string(res[2]) != "null" {
			r, err := s.batch(ctx, req, "", bridge.List(obj+".data.shape_keys.key_blocks", "name"))
			if err != nil {
				return nil, err
			}
			if info["shape_keys"], err = names(r[0]); err != nil {
				return nil, err
			}
		}
	case "ARMATURE":
		info["bones"] = json.RawMessage(res[0])
	case "CAMERA":
		m, err := decode[map[string]any](res[0])
		if err != nil {
			return nil, err
		}
		info["lens"], info["camera_type"] = m["lens"], m["camera_type"]
		info["clip"] = []any{m["clip_start"], m["clip_end"]}
	case "LIGHT":
		m, err := decode[map[string]any](res[0])
		if err != nil {
			return nil, err
		}
		for k, v := range m {
			info[k] = v
		}
	}
	return info, nil
}

// moveToCollection is a read batch then a write batch: the step vocabulary
// has no loop, so Go reads which collections each object is in and writes
// one unlink per (object, old collection).
func (s *Server) moveToCollection(ctx context.Context, req *mcp.CallToolRequest, objects []string, collection string) error {
	// Reads are plain lists; which collections an object leaves is
	// decided here. The scene's master collection is not in
	// bpy.data.collections, so it is never among the "others".
	reads := []bridge.Step{
		bridge.List("bpy.data.collections", "name"),
		bridge.List("bpy.context.scene.collection.objects", "name"),
	}
	for _, o := range objects {
		reads = append(reads, bridge.List(bridge.Obj(o)+".users_collection", "name"))
	}
	res, err := s.batch(ctx, req, "", reads...)
	if err != nil {
		return err
	}
	all, err := names(res[0])
	if err != nil {
		return err
	}
	root, err := names(res[1])
	if err != nil {
		return err
	}
	dataColl := map[string]bool{}
	for _, c := range all {
		dataColl[c] = true
	}
	inRoot := map[string]bool{}
	for _, n := range root {
		inRoot[n] = true
	}
	target := bridge.Item("bpy.data.collections", collection)
	var steps []bridge.Step
	if !dataColl[collection] {
		steps = append(steps,
			bridge.Call("bpy.data.collections.new", collection),
			bridge.Call("bpy.context.scene.collection.children.link", bridge.Ref("$0")))
		target = "$0"
	}
	for i, o := range objects {
		users, err := names(res[i+2])
		if err != nil {
			return err
		}
		var got struct {
			InTarget bool
			Others   []string
			InRoot   bool
		}
		got.InRoot = inRoot[o]
		for _, c := range users {
			switch {
			case c == collection && dataColl[c]:
				got.InTarget = true
			case dataColl[c]:
				got.Others = append(got.Others, c)
			}
		}
		// Link before unlinking: an object in no collection is orphaned,
		// and would be lost if the batch stopped between the two.
		if !got.InTarget {
			steps = append(steps, bridge.Call(target+".objects.link", bridge.Ref(bridge.Obj(o))))
		}
		for _, c := range got.Others {
			steps = append(steps, bridge.Call(bridge.Item("bpy.data.collections", c)+".objects.unlink", bridge.Ref(bridge.Obj(o))))
		}
		if got.InRoot {
			steps = append(steps, bridge.Call("bpy.context.scene.collection.objects.unlink", bridge.Ref(bridge.Obj(o))))
		}
	}
	if len(steps) == 0 {
		return nil
	}
	_, err = s.batch(ctx, req, "move to collection", steps...)
	return err
}

func (s *Server) setOrigin(ctx context.Context, req *mcp.CallToolRequest, in originIn) (any, error) {
	to := strings.ToUpper(in.To)
	sel := selection(in.Name, nil)
	switch to {
	case "GEOMETRY", "CURSOR", "CENTER_OF_MASS", "GEOMETRY_TO_ORIGIN":
		typ := map[string]string{
			"GEOMETRY": "ORIGIN_GEOMETRY", "CURSOR": "ORIGIN_CURSOR",
			"CENTER_OF_MASS": "ORIGIN_CENTER_OF_MASS", "GEOMETRY_TO_ORIGIN": "GEOMETRY_ORIGIN",
		}[to]
		kw := map[string]any{"type": typ}
		if to == "GEOMETRY" {
			kw["center"] = "BOUNDS"
		}
		if _, err := s.batch(ctx, req, "set origin", bridge.Op("object.origin_set", kw).Ctx(sel)); err != nil {
			return nil, err
		}
	case "BOTTOM":
		// No operator does this: find the base centre in world space, park
		// the 3D cursor there, set the origin to the cursor, put it back.
		lo, hi, err := s.worldBounds(ctx, req, []string{in.Name})
		if err != nil {
			return nil, err
		}
		base := []float64{(lo[0] + hi[0]) / 2, (lo[1] + hi[1]) / 2, lo[2]}
		cursor := "bpy.context.scene.cursor"
		if _, err := s.batch(ctx, req, "set origin",
			bridge.Call(cursor+".location.copy"),
			bridge.Set(cursor, map[string]any{"location": base}),
			bridge.Op("object.origin_set", map[string]any{"type": "ORIGIN_CURSOR"}).Ctx(sel),
			bridge.Set(cursor, map[string]any{"location": bridge.Ref("$0")}),
		); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("to %q: want GEOMETRY, BOTTOM, CURSOR, CENTER_OF_MASS or GEOMETRY_TO_ORIGIN", in.To)
	}
	return s.objectInfo(ctx, req, in.Name)
}

func nameOf(raw json.RawMessage) (string, error) {
	var v struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	return v.Name, nil
}

func orTrue(b *bool) bool { return b == nil || *b }

// deselectAll returns the steps that clear the selection through the data
// API: one select_set(False) per selected object, found here. The
// operator (object.select_all) reports CANCELLED when nothing was
// selected, which reads as a failure.
func (s *Server) deselectAll(ctx context.Context, req *mcp.CallToolRequest) ([]bridge.Step, error) {
	res, err := s.batch(ctx, req, "", bridge.List("bpy.context.view_layer.objects").Props(map[string]string{
		"name": "name", "selected": "=_o.select_get()",
	}))
	if err != nil {
		return nil, err
	}
	objs, err := decode[[]struct {
		Name     string `json:"name"`
		Selected bool   `json:"selected"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	var steps []bridge.Step
	for _, o := range objs {
		if o.Selected {
			steps = append(steps, bridge.Call(bridge.Obj(o.Name)+".select_set", false))
		}
	}
	return steps, nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
