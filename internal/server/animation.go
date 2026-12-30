package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type bone struct {
	Name      string    `json:"name"`
	Head      []float64 `json:"head" jsonschema:"[x, y, z] in the armature's space"`
	Tail      []float64 `json:"tail"`
	Parent    string    `json:"parent,omitempty"`
	Connected bool      `json:"connected,omitempty" jsonschema:"head snaps to the parent's tail"`
}

type createArmatureIn struct {
	Name     string    `json:"name,omitempty"`
	Location []float64 `json:"location,omitempty"`
	Bones    []bone    `json:"bones,omitempty" jsonschema:"bones to build, replacing the default single bone"`
}

type addBonesIn struct {
	Armature string `json:"armature"`
	Bones    []bone `json:"bones"`
}

type keyframeIn struct {
	Object   string `json:"object"`
	Frame    int    `json:"frame"`
	DataPath string `json:"data_path,omitempty" jsonschema:"location (default), rotation_euler, scale, or any animatable property path"`
	Value    any    `json:"value,omitempty" jsonschema:"set the property to this first (rotation_euler in radians)"`
	Index    *int   `json:"index,omitempty" jsonschema:"one component only (0=x, 1=y, 2=z); default all"`
}

type key struct {
	Frame int `json:"frame"`
	Value any `json:"value"`
}

type animateIn struct {
	Object        string `json:"object"`
	DataPath      string `json:"data_path" jsonschema:"location, rotation_euler (radians), scale, or any animatable path such as data.energy"`
	Keyframes     []key  `json:"keyframes" jsonschema:"[{\"frame\": 1, \"value\": [0,0,0]}, {\"frame\": 48, \"value\": [0,0,6.2832]}]"`
	Interpolation string `json:"interpolation,omitempty" jsonschema:"BEZIER (default, eases in and out), LINEAR (constant speed: turntables, loops) or CONSTANT (steps)"`
}

type godotPropsIn struct {
	Object     string         `json:"object"`
	Properties map[string]any `json:"properties" jsonschema:"custom properties; exported as glTF extras, which Godot imports as node metadata"`
}

type gltfIn struct {
	Path           string   `json:"path,omitempty" jsonschema:"output file (default //export.glb, next to the .blend)"`
	Format         string   `json:"format,omitempty" jsonschema:"GLB (default, one file) or GLTF_SEPARATE (.gltf + .bin + textures)"`
	ApplyModifiers *bool    `json:"apply_modifiers,omitempty" jsonschema:"default true"`
	Animations     *bool    `json:"animations,omitempty" jsonschema:"default true"`
	Skins          *bool    `json:"skins,omitempty" jsonschema:"default true"`
	ShapeKeys      *bool    `json:"shape_keys,omitempty" jsonschema:"default true"`
	Tangents       *bool    `json:"tangents,omitempty" jsonschema:"default true (needed for normal maps)"`
	VertexColors   *bool    `json:"vertex_colors,omitempty" jsonschema:"default true"`
	Cameras        bool     `json:"cameras,omitempty"`
	Lights         bool     `json:"lights,omitempty"`
	Extras         *bool    `json:"extras,omitempty" jsonschema:"custom properties as glTF extras (Godot metadata); default true"`
	Objects        []string `json:"objects,omitempty" jsonschema:"for export_selected_gltf: select exactly these first"`
}

type exportIn struct {
	Path         string `json:"path" jsonschema:"output file; the extension picks the format: .fbx, .obj, .stl, .ply, .usd/.usdc/.usda, .abc"`
	SelectedOnly bool   `json:"selected_only,omitempty"`
}

type importIn struct {
	Path string `json:"path" jsonschema:"a .glb, .gltf, .fbx, .obj, .stl, .ply, .usd/.usdc/.usda, .abc or .svg file"`
}

func boneSteps(armature string, bones []bone, replace bool) []bridge.Step {
	eb := bridge.Obj(armature) + ".data.edit_bones"
	sel := selection(armature, nil)
	steps := []bridge.Step{bridge.Op("object.mode_set", map[string]any{"mode": "EDIT"}).Ctx(sel)}
	if replace {
		// A new armature has exactly one bone, "Bone"; edit_bones has no clear().
		steps = append(steps, bridge.Call(eb+".remove", bridge.Ref(bridge.Item(eb, "Bone"))))
	}
	for _, b := range bones {
		n := len(steps)
		ref := fmt.Sprintf("$%d", n)
		steps = append(steps, bridge.Call(eb+".new", b.Name))
		vals := map[string]any{"head": b.Head, "tail": b.Tail}
		if b.Parent != "" {
			vals["parent"] = bridge.Ref(bridge.Item(eb, b.Parent))
			vals["use_connect"] = b.Connected
		}
		steps = append(steps, bridge.Set(ref, vals))
	}
	return append(steps, bridge.Op("object.mode_set", map[string]any{"mode": "OBJECT"}).Ctx(sel))
}

// titleCase is "Subsurf" from "SUBSURF": a default name from an enum.
func titleCase(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, "_", " "))
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (s *Server) registerAnimation() {
	add(s, &mcp.Tool{
		Name:        "blender_create_armature",
		Description: "Add an armature (skeleton), optionally with a bone hierarchy, for rigging and Godot Skeleton3D export.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in createArmatureIn) (any, error) {
		kw := map[string]any{}
		if in.Location != nil {
			kw["location"] = in.Location
		}
		res, err := s.batch(ctx, req, "create armature",
			bridge.Op("object.armature_add", kw),
			bridge.Set(activePath, map[string]any{"name": or(in.Name, "Armature")}),
			bridge.Get(activePath, "name"))
		if err != nil {
			return nil, err
		}
		name, err := nameOf(res[2])
		if err != nil {
			return nil, err
		}
		if len(in.Bones) > 0 {
			if _, err := s.batch(ctx, req, "add bones", boneSteps(name, in.Bones, true)...); err != nil {
				return nil, err
			}
		}
		return s.objectInfo(ctx, req, name)
	})

	add(s, &mcp.Tool{
		Name:        "blender_add_bones",
		Description: "Add bones to an armature, each with a head, tail and optional parent.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in addBonesIn) (any, error) {
		if _, err := s.batch(ctx, req, "add bones", boneSteps(in.Armature, in.Bones, false)...); err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, in.Armature)
	})

	add(s, &mcp.Tool{
		Name:        "blender_list_actions",
		Description: "Every animation action and its frame range (each becomes a Godot animation on glTF export).",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (any, error) {
		res, err := s.batch(ctx, req, "", bridge.List("bpy.data.actions").Props(map[string]string{"name": "name", "frame_range": "frame_range"}))
		if err != nil {
			return nil, err
		}
		return json.RawMessage(res[0]), nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_keyframe",
		Description: "Insert a keyframe on an object property at a frame, optionally setting the value first.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in keyframeIn) (any, error) {
		path := or(in.DataPath, "location")
		obj := bridge.Obj(in.Object)
		steps := []bridge.Step{bridge.Call(scenePath+".frame_set", in.Frame)}
		if in.Value != nil {
			steps = append(steps, bridge.Set(obj, map[string]any{path: in.Value}))
		}
		kw := map[string]any{"data_path": path, "frame": in.Frame}
		if in.Index != nil {
			kw["index"] = *in.Index
		}
		steps = append(steps, bridge.Call(obj+".keyframe_insert").KW(kw))
		_, err := s.batch(ctx, req, "keyframe", steps...)
		return map[string]any{"object": in.Object, "frame": in.Frame, "data_path": path}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_animate",
		Description: "Keyframe a property through several values in one call: a turntable, a bob, a door swing. Extends the frame range to cover the keys.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in animateIn) (any, error) {
		if len(in.Keyframes) == 0 {
			return nil, fmt.Errorf("keyframes is required")
		}
		interp := strings.ToUpper(or(in.Interpolation, "BEZIER"))
		pref := "bpy.context.preferences.edit"
		obj := bridge.Obj(in.Object)
		// New keys take the preference's interpolation. Setting it around
		// the inserts avoids walking F-curves, whose API Blender 5 moved
		// into action slots.
		steps := []bridge.Step{
			bridge.Get(pref + ".keyframe_new_interpolation_type"),
			bridge.Set(pref, map[string]any{"keyframe_new_interpolation_type": interp}),
		}
		first, last := in.Keyframes[0].Frame, in.Keyframes[0].Frame
		for _, k := range in.Keyframes {
			first, last = min(first, k.Frame), max(last, k.Frame)
			steps = append(steps,
				bridge.Set(obj, map[string]any{in.DataPath: k.Value}),
				bridge.Call(obj+".keyframe_insert").KW(map[string]any{"data_path": in.DataPath, "frame": k.Frame}))
		}
		steps = append(steps,
			bridge.Set(pref, map[string]any{"keyframe_new_interpolation_type": bridge.Ref("$0")}),
			bridge.Set(scenePath, map[string]any{"frame_start": bridge.Ref(fmt.Sprintf("min(bpy.context.scene.frame_start, %d)", first)),
				"frame_end": bridge.Ref(fmt.Sprintf("max(bpy.context.scene.frame_end, %d)", last))}),
			bridge.Call(scenePath+".frame_set", first),
		)
		_, err := s.batch(ctx, req, "animate", steps...)
		return map[string]any{"object": in.Object, "data_path": in.DataPath, "keys": len(in.Keyframes), "frames": []int{first, last}, "interpolation": interp}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_godot_custom_properties",
		Description: "Set custom properties on an object. glTF export writes them as extras, which Godot imports as node metadata (collision layers, node-type hints, gameplay tags). Name suffixes such as -col, -colonly, -rigid, -navmesh and -noimp are Godot's other import hints: set those with blender_set_name.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in godotPropsIn) (any, error) {
		vals := map[string]any{}
		keys := make([]string, 0, len(in.Properties))
		for k, v := range in.Properties {
			vals["["+bridge.Py(k)+"]"] = v
			keys = append(keys, k)
		}
		_, err := s.batch(ctx, req, "custom properties", bridge.Set(bridge.Obj(in.Object), vals))
		return map[string]any{"object": in.Object, "properties_set": keys}, err
	})
}

func (s *Server) gltf(ctx context.Context, req *mcp.CallToolRequest, in gltfIn, selected bool) (any, error) {
	path := absPath(or(in.Path, "//export.glb"))
	if !strings.HasPrefix(path, "//") {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
	}
	format := strings.ToUpper(or(in.Format, "GLB"))
	vc := "NONE"
	if orTrue(in.VertexColors) {
		vc = "MATERIAL"
	}
	kw := map[string]any{
		"filepath":            path,
		"export_format":       format,
		"export_apply":        orTrue(in.ApplyModifiers),
		"export_animations":   orTrue(in.Animations),
		"export_skins":        orTrue(in.Skins),
		"export_morph":        orTrue(in.ShapeKeys),
		"export_materials":    "EXPORT",
		"export_yup":          true, // Godot is Y-up
		"export_texcoords":    true,
		"export_normals":      true,
		"export_tangents":     orTrue(in.Tangents),
		"export_vertex_color": vc, // Blender 4.2 replaced export_colors with this
		"export_cameras":      in.Cameras,
		"export_lights":       in.Lights,
		"export_extras":       orTrue(in.Extras),
		"use_selection":       selected,
	}
	var steps []bridge.Step
	if selected && len(in.Objects) > 0 {
		steps = append(steps, deselectAll())
		for _, o := range in.Objects {
			steps = append(steps, bridge.Call(bridge.Obj(o)+".select_set", true))
		}
	}
	steps = append(steps, bridge.Op("export_scene.gltf", kw), bridge.Call("bpy.path.abspath", path))
	res, err := s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, err
	}
	var out string
	_ = json.Unmarshal(res[len(res)-1], &out)
	info := map[string]any{"exported": out, "format": format, "selection_only": selected}
	if st, err := os.Stat(out); err == nil {
		info["bytes"] = st.Size()
	}
	return info, nil
}

var exporters = map[string]string{
	".fbx": "export_scene.fbx", ".obj": "wm.obj_export", ".stl": "wm.stl_export", ".ply": "wm.ply_export",
	".usd": "wm.usd_export", ".usdc": "wm.usd_export", ".usda": "wm.usd_export", ".abc": "wm.alembic_export",
}

var importers = map[string]string{
	".glb": "import_scene.gltf", ".gltf": "import_scene.gltf", ".fbx": "import_scene.fbx", ".obj": "wm.obj_import",
	".stl": "wm.stl_import", ".ply": "wm.ply_import", ".usd": "wm.usd_import", ".usdc": "wm.usd_import",
	".usda": "wm.usd_import", ".usdz": "wm.usd_import", ".abc": "wm.alembic_import", ".svg": "import_curve.svg",
}

func (s *Server) registerIO() {
	add(s, &mcp.Tool{
		Name:        "blender_export_gltf",
		Description: "Export the whole scene as GLB/glTF with settings suited to Godot (Y-up, modifiers applied, animations, skins, shape keys, tangents, custom properties as extras).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in gltfIn) (any, error) {
		return s.gltf(ctx, req, in, false)
	})

	add(s, &mcp.Tool{
		Name:        "blender_export_selected_gltf",
		Description: "Export only the selected objects (or exactly the named ones) as GLB/glTF for Godot: one asset per file.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in gltfIn) (any, error) {
		return s.gltf(ctx, req, in, true)
	})

	add(s, &mcp.Tool{
		Name:        "blender_export",
		Description: "Export to FBX, OBJ, STL, PLY, USD or Alembic (the extension picks the format). For Godot, prefer blender_export_gltf.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in exportIn) (any, error) {
		path := absPath(in.Path)
		ext := strings.ToLower(filepath.Ext(path))
		op, ok := exporters[ext]
		if !ok {
			return nil, fmt.Errorf("no exporter for %q: want one of %s (or blender_export_gltf)", ext, strings.Join(sortedKeys(exporters), ", "))
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		kw := map[string]any{"filepath": path}
		if in.SelectedOnly {
			if op == "export_scene.fbx" {
				kw["use_selection"] = true
			} else {
				kw["export_selected_objects"] = true
			}
		}
		_, err := s.batch(ctx, req, "", bridge.Op(op, kw))
		return map[string]any{"exported": path}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_import",
		Description: "Import a model (glTF/GLB, FBX, OBJ, STL, PLY, USD, Alembic, SVG). Returns the objects it added.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in importIn) (any, error) {
		path := absPath(in.Path)
		added, err := s.importFile(ctx, req, path)
		if err != nil {
			return nil, err
		}
		return map[string]any{"imported": path, "objects": added}, nil
	})
}

// importFile imports a model and returns the objects it added.
func (s *Server) importFile(ctx context.Context, req *mcp.CallToolRequest, path string) ([]string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	op, ok := importers[ext]
	if !ok {
		return nil, fmt.Errorf("no importer for %q: want one of %s", ext, strings.Join(sortedKeys(importers), ", "))
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	names := bridge.Get("bpy.data").Props(map[string]string{"objects": "=[o.name for o in _o.objects]"})
	res, err := s.batch(ctx, req, "import "+filepath.Base(path), names, bridge.Op(op, map[string]any{"filepath": path}), names)
	if err != nil {
		return nil, err
	}
	before, err := decode[struct{ Objects []string }](res[0])
	if err != nil {
		return nil, err
	}
	after, err := decode[struct{ Objects []string }](res[2])
	if err != nil {
		return nil, err
	}
	had := map[string]bool{}
	for _, n := range before.Objects {
		had[n] = true
	}
	added := []string{}
	for _, n := range after.Objects {
		if !had[n] {
			added = append(added, n)
		}
	}
	return added, nil
}
