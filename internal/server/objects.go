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
	Type       string         `json:"type" jsonschema:"CUBE, UV_SPHERE (or SPHERE), ICO_SPHERE, CYLINDER, CONE, TORUS, PLANE, CIRCLE, GRID, MONKEY, EMPTY, TEXT or BEZIER_CURVE"`
	Name       string         `json:"name,omitempty"`
	Location   []float64      `json:"location,omitempty" jsonschema:"[x, y, z]"`
	Rotation   []float64      `json:"rotation,omitempty" jsonschema:"[x, y, z] in degrees"`
	Scale      []float64      `json:"scale,omitempty" jsonschema:"[x, y, z]"`
	Size       float64        `json:"size,omitempty" jsonschema:"overall size: edge length for cubes, planes and grids, radius for round shapes"`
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
		kind := strings.ToUpper(strings.TrimSpace(in.Type))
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
		edges, faces := in.Edges, in.Faces
		if edges == nil {
			edges = [][]int{}
		}
		if faces == nil {
			faces = [][]int{}
		}
		steps := []bridge.Step{
			bridge.Call("bpy.data.meshes.new", in.Name),
			bridge.Call("$0.from_pydata", in.Vertices, edges, faces),
			bridge.Call("$0.validate"),
			bridge.Call("bpy.data.objects.new", in.Name, bridge.Ref("$0")),
			bridge.Call("bpy.context.collection.objects.link", bridge.Ref("$3")),
		}
		if in.Location != nil {
			steps = append(steps, bridge.Set("$3", map[string]any{"location": in.Location}))
		}
		if in.Smooth {
			steps = append(steps, bridge.Call("$0.shade_smooth"))
		}
		steps = append(steps, bridge.Get("$3", "name"))
		res, err := s.batch(ctx, req, "create mesh", steps...)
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
		steps := []bridge.Step{
			bridge.Get(bridge.Obj(in.Name)),
			bridge.Call("$0.copy"),
		}
		if !in.Linked {
			steps = append(steps, bridge.Set("$1", map[string]any{"data": bridge.Ref("$0.data.copy() if $0.data else None")}))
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
		res, err := s.batch(ctx, req, "duplicate", steps...)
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
		return json.RawMessage(res[len(res)-1]), nil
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
		Description: "Parent one object to another (or clear its parent), keeping it where it is in the world by default.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in parentIn) (any, error) {
		keep := in.KeepTransform == nil || *in.KeepTransform
		steps := []bridge.Step{bridge.Get(bridge.Obj(in.Child)), bridge.Call("$0.matrix_world.copy")}
		if in.Parent == "" {
			steps = append(steps, bridge.Set("$0", map[string]any{"parent": nil}))
		} else {
			steps = append(steps, bridge.Set("$0", map[string]any{"parent": bridge.Ref(bridge.Obj(in.Parent))}))
			// Without the inverse, the child jumps by the parent's transform.
			steps = append(steps, bridge.Set("$0", map[string]any{"matrix_parent_inverse": bridge.Ref("$0.parent.matrix_world.inverted()")}))
		}
		if keep {
			steps = append(steps, bridge.Set("$0", map[string]any{"matrix_world": bridge.Ref("$1")}))
		}
		_, err := s.batch(ctx, req, "parent", steps...)
		return map[string]any{"child": in.Child, "parent": in.Parent}, err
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
			steps = append(steps, deselectAll())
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
		sel := append([]string{in.Into}, in.Objects...)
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
	"rotation":       "=[round(a * 57.29577951308232, 4) for a in _o.rotation_euler]",
	"scale":          "scale",
	"dimensions":     "dimensions",
}

func (s *Server) objectInfo(ctx context.Context, req *mcp.CallToolRequest, name string) (map[string]any, error) {
	obj := bridge.Obj(name)
	props := map[string]string{
		"name":              "name",
		"type":              "type",
		"location":          "location",
		"rotation_euler":    "rotation_euler",
		"rotation_degrees":  "=[round(a * 57.29577951308232, 4) for a in _o.rotation_euler]",
		"scale":             "scale",
		"dimensions":        "dimensions",
		"world_location":    "matrix_world.translation",
		"visible":           "=_o.visible_get()",
		"hide_render":       "hide_render",
		"parent":            "=_o.parent.name if _o.parent else None",
		"children":          "=[c.name for c in _o.children]",
		"collections":       "=[c.name for c in _o.users_collection]",
		"materials":         "=[s.material.name if s.material else None for s in _o.material_slots]",
		"modifiers":         "=[{'name': m.name, 'type': m.type, 'show_viewport': m.show_viewport} for m in _o.modifiers]",
		"constraints":       "=[{'name': c.name, 'type': c.type} for c in _o.constraints]",
		"custom_properties": "=dict((k, _o[k]) for k in _o.keys() if not k.startswith('_'))",
		"data":              "=_o.data.name if _o.data else None",
	}
	res, err := s.batch(ctx, req, "", bridge.Get(obj).Props(props).Depth(3))
	if err != nil {
		return nil, err
	}
	info, err := decode[map[string]any](res[0])
	if err != nil {
		return nil, err
	}
	var extra map[string]string
	switch info["type"] {
	case "MESH":
		extra = map[string]string{
			"vertex_count":  "=len(_o.data.vertices)",
			"edge_count":    "=len(_o.data.edges)",
			"polygon_count": "=len(_o.data.polygons)",
			"uv_layers":     "=[u.name for u in _o.data.uv_layers]",
			"shape_keys":    "=[k.name for k in _o.data.shape_keys.key_blocks] if _o.data.shape_keys else []",
		}
	case "ARMATURE":
		extra = map[string]string{"bones": "=[{'name': b.name, 'parent': b.parent.name if b.parent else None} for b in _o.data.bones]"}
	case "CAMERA":
		extra = map[string]string{"lens": "data.lens", "camera_type": "data.type", "clip": "=[_o.data.clip_start, _o.data.clip_end]"}
	case "LIGHT":
		extra = map[string]string{"light_type": "data.type", "energy": "data.energy", "color": "data.color"}
	}
	if extra != nil {
		res, err := s.batch(ctx, req, "", bridge.Get(obj).Props(extra).Depth(3))
		if err != nil {
			return nil, err
		}
		more, err := decode[map[string]any](res[0])
		if err != nil {
			return nil, err
		}
		for k, v := range more {
			info[k] = v
		}
	}
	return info, nil
}

// moveToCollection is a read batch then a write batch: the step vocabulary
// has no loop, so Go reads which collections each object is in and writes
// one unlink per (object, old collection).
func (s *Server) moveToCollection(ctx context.Context, req *mcp.CallToolRequest, objects []string, collection string) error {
	coll := bridge.Py(collection)
	reads := []bridge.Step{bridge.Get("bpy.data").Props(map[string]string{"exists": "=" + coll + " in _o.collections"})}
	for _, o := range objects {
		reads = append(reads, bridge.Get(bridge.Obj(o)).Props(map[string]string{
			"in_target": "=any(c.name == " + coll + " for c in _o.users_collection)",
			"others":    "=[c.name for c in _o.users_collection if c.name != " + coll + " and c != bpy.context.scene.collection]",
			"in_root":   "=_o.name in bpy.context.scene.collection.objects",
		}))
	}
	res, err := s.batch(ctx, req, "", reads...)
	if err != nil {
		return err
	}
	exists, err := decode[map[string]bool](res[0])
	if err != nil {
		return err
	}
	target := bridge.Item("bpy.data.collections", collection)
	var steps []bridge.Step
	if !exists["exists"] {
		steps = append(steps,
			bridge.Call("bpy.data.collections.new", collection),
			bridge.Call("bpy.context.scene.collection.children.link", bridge.Ref("$0")))
		target = "$0"
	}
	for i, o := range objects {
		got, err := decode[struct {
			InTarget bool     `json:"in_target"`
			Others   []string `json:"others"`
			InRoot   bool     `json:"in_root"`
		}](res[i+1])
		if err != nil {
			return err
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
		res, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(in.Name)).Props(map[string]string{
			"corners": "=[list(_o.matrix_world @ mathutils.Vector(c)) for c in _o.bound_box]",
		}).Depth(3))
		if err != nil {
			return nil, err
		}
		got, err := decode[struct {
			Corners [][]float64 `json:"corners"`
		}](res[0])
		if err != nil || len(got.Corners) == 0 {
			return nil, fmt.Errorf("no bounding box for %q: %v", in.Name, err)
		}
		lo, hi := vec3{math.Inf(1), math.Inf(1), math.Inf(1)}, vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
		for _, c := range got.Corners {
			for i := range 3 {
				lo[i], hi[i] = math.Min(lo[i], c[i]), math.Max(hi[i], c[i])
			}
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

// deselectAll clears the selection through the data API. The operator
// (object.select_all) reports CANCELLED when nothing was selected, which
// reads as a failure.
func deselectAll() bridge.Step {
	return bridge.Get("[o.select_set(False) for o in bpy.context.view_layer.objects]")
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
