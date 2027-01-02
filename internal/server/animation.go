package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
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
	DataPath      string `json:"data_path,omitempty" jsonschema:"location, rotation_euler (radians), scale, or any animatable path such as data.energy. With bone: the pose bone's own path, rotation_euler (default, in degrees), location or scale"`
	Bone          string `json:"bone,omitempty" jsonschema:"a pose bone of the armature object to key instead of the object: rotation is then in degrees, like blender_pose_bone, and may spin past 180 between keys (0 to 360 is a full turn)"`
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
	VertexColors   *bool    `json:"vertex_colors,omitempty" jsonschema:"default true: export the colour attributes a material reads, or a mesh without material its render colour; no others"`
	Cameras        bool     `json:"cameras,omitempty"`
	Lights         bool     `json:"lights,omitempty"`
	Extras         *bool    `json:"extras,omitempty" jsonschema:"custom properties as glTF extras (Godot metadata); default true"`
	Objects        []string `json:"objects,omitempty" jsonschema:"export exactly these objects (they become the selection); omit for the whole scene, or the current selection with export_selected_gltf"`
}

type exportIn struct {
	Path         string `json:"path" jsonschema:"output file; the extension picks the format: .fbx, .obj, .stl, .ply, .usd/.usdc/.usda, .abc"`
	SelectedOnly bool   `json:"selected_only,omitempty"`
}

type importIn struct {
	Path       string  `json:"path" jsonschema:"a .glb, .gltf, .fbx, .obj, .stl, .ply, .usd/.usdc/.usda, .abc or .svg file"`
	TargetSize float64 `json:"target_size,omitempty" jsonschema:"scale the import so its largest dimension is this many metres (assets come in centimetres, inches or anything)"`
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
		Description: "Keyframe a property through several values in one call: a turntable, a bob, a door swing. Extends the frame range to cover the keys. Give bone to key a pose bone of an armature: its rotation_euler is in degrees and a bone in quaternion or axis-angle mode is switched to XYZ Euler (its pose kept), so 0 to 360 spins a full turn.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in animateIn) (any, error) {
		if len(in.Keyframes) == 0 {
			return nil, fmt.Errorf("keyframes is required")
		}
		interp := strings.ToUpper(or(in.Interpolation, "BEZIER"))
		id := bridge.Obj(in.Object)
		obj := id
		dataPath := in.DataPath
		var modeSteps []bridge.Step
		var wasMode string
		if in.Bone != "" {
			var err error
			if obj, dataPath, wasMode, err = s.animateBone(ctx, req, in); err != nil {
				return nil, err
			}
			if wasMode != "" {
				// Keys on rotation_euler do nothing to a bone in quaternion
				// or axis-angle mode; switching the mode through RNA
				// converts the bone's current rotation to the Euler one.
				modeSteps = []bridge.Step{bridge.Set(obj, map[string]any{"rotation_mode": "XYZ"}), bridge.Get(obj, "rotation_euler")}
			}
		}
		if dataPath == "" {
			return nil, fmt.Errorf("data_path is required")
		}
		steps := modeSteps
		boneRotation := in.Bone != "" && dataPath == "rotation_euler"
		first, last := in.Keyframes[0].Frame, in.Keyframes[0].Frame
		for _, k := range in.Keyframes {
			first, last = min(first, k.Frame), max(last, k.Frame)
			v := k.Value
			if boneRotation {
				r, ok := floats(v)
				if !ok || len(r) != 3 {
					return nil, fmt.Errorf("frame %d: a bone rotation value is [x, y, z] in degrees, got %v", k.Frame, v)
				}
				v = deg(r)
			}
			steps = append(steps,
				bridge.Set(obj, map[string]any{dataPath: v}),
				bridge.Call(obj+".keyframe_insert").KW(map[string]any{"data_path": dataPath, "frame": k.Frame}))
		}
		steps = append(steps,
			bridge.Set(scenePath, map[string]any{"frame_start": bridge.Ref(fmt.Sprintf("min(bpy.context.scene.frame_start, %d)", first)),
				"frame_end": bridge.Ref(fmt.Sprintf("max(bpy.context.scene.frame_end, %d)", last))}))
		res, err := s.batch(ctx, req, "", steps...)
		if err != nil {
			return nil, err
		}
		// keyframe_insert gives new keys the user preference's
		// interpolation (and in Blender 5 ignores a preference changed
		// around it), so set each inserted key's own, then move to the
		// first frame so the pose is evaluated with it. This batch carries
		// the tool's undo step.
		fcPath := strings.TrimPrefix(obj, id+".")
		if obj == id {
			fcPath = dataPath
		} else {
			fcPath += "." + dataPath
		}
		frames := make([]int, len(in.Keyframes))
		for i, k := range in.Keyframes {
			frames[i] = k.Frame
		}
		interpSteps, set, err := s.keyInterpolation(ctx, req, id, fcPath, frames, interp)
		if err != nil {
			return nil, err
		}
		if _, err := s.batch(ctx, req, "animate", append(interpSteps, bridge.Call(scenePath+".frame_set", first))...); err != nil {
			return nil, err
		}
		out := map[string]any{"object": in.Object, "data_path": dataPath, "keys": len(in.Keyframes), "frames": []int{first, last}, "interpolation": interp}
		if set == 0 {
			out["note"] = "the keys were inserted, but no F-curve for " + fcPath + " was found on " + in.Object + "'s action to set their interpolation on"
		}
		if in.Bone != "" {
			out["bone"] = in.Bone
			if boneRotation {
				out["units"] = "degrees"
			}
		}
		if wasMode != "" {
			var r struct {
				RotationEuler []float64 `json:"rotation_euler"`
			}
			_ = json.Unmarshal(res[1], &r)
			out["rotation_mode_changed"] = map[string]any{"from": wasMode, "to": "XYZ", "rotation_at_switch": degrees(r.RotationEuler),
				"note": "the bone was in " + wasMode + " mode, where Euler keys do nothing; it is now XYZ Euler with its rotation converted"}
		}
		return out, nil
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
	s.registerSpringBake()
}

func (s *Server) gltf(ctx context.Context, req *mcp.CallToolRequest, in gltfIn, selected bool) (any, error) {
	// objects on the whole-scene export was ignored: the file held every
	// object, and a caller naming two got the default Cube as well.
	selected = selected || len(in.Objects) > 0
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
		// Its default (true) also writes every other colour attribute, and on
		// a mesh without material all of them from COLOR_0: a paint_region
		// mask would darken the base colour in viewers. Only the colours a
		// material reads (or a material-less mesh's render colour) export.
		"export_all_vertex_colors": false,
		"export_cameras":           in.Cameras,
		"export_lights":            in.Lights,
		"export_extras":            orTrue(in.Extras),
		"use_selection":            selected,
	}
	var steps []bridge.Step
	if selected && len(in.Objects) > 0 {
		clear, err := s.deselectAll(ctx, req)
		if err != nil {
			return nil, err
		}
		steps = append(steps, clear...)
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
		out := map[string]any{"imported": path, "objects": added}
		if in.TargetSize != 0 {
			size, err := s.scaleTo(ctx, req, added, in.TargetSize)
			if err != nil {
				return nil, err
			}
			out["size"] = size
		}
		return out, nil
	})
}

// scaleTo scales the roots of objects (those whose parent is not among
// them) about the world origin, so the group's largest world-space
// dimension is target metres, and returns the new [x, y, z] size.
func (s *Server) scaleTo(ctx context.Context, req *mcp.CallToolRequest, objects []string, target float64) ([]float64, error) {
	if target <= 0 {
		return nil, fmt.Errorf("target_size is %g; it must be positive", target)
	}
	roots, geometry, err := s.rootsAndGeometry(ctx, req, objects)
	if err != nil {
		return nil, err
	}
	if len(geometry) == 0 {
		return nil, fmt.Errorf("the import has no geometry to measure (empties, lights or cameras only)")
	}
	lo, hi, err := s.worldBounds(ctx, req, geometry)
	if err != nil {
		return nil, err
	}
	largest := math.Max(hi[0]-lo[0], math.Max(hi[1]-lo[1], hi[2]-lo[2]))
	if largest <= 0 {
		return nil, fmt.Errorf("the import has no extent to scale")
	}
	f := target / largest
	var steps []bridge.Step
	for _, r := range roots {
		steps = append(steps, bridge.Set(bridge.Obj(r.name), map[string]any{
			"scale":    []float64{r.scale[0] * f, r.scale[1] * f, r.scale[2] * f},
			"location": []float64{r.location[0] * f, r.location[1] * f, r.location[2] * f},
		}))
	}
	if _, err := s.batch(ctx, req, "scale import", steps...); err != nil {
		return nil, err
	}
	return []float64{round6((hi[0] - lo[0]) * f), round6((hi[1] - lo[1]) * f), round6((hi[2] - lo[2]) * f)}, nil
}

type root struct {
	name            string
	scale, location []float64
}

// rootsAndGeometry splits objects into the roots of their hierarchy (whose
// parent is not among them) and those with geometry to measure: an empty's
// bound_box is a unit cube whatever its size, which would skew the scale.
func (s *Server) rootsAndGeometry(ctx context.Context, req *mcp.CallToolRequest, objects []string) (roots []root, geometry []string, err error) {
	in := map[string]bool{}
	for _, o := range objects {
		in[o] = true
	}
	var steps []bridge.Step
	for _, o := range objects {
		steps = append(steps, bridge.Get(bridge.Obj(o)).Props(map[string]string{
			"type": "type", "parent": "parent.name", "scale": "scale", "location": "location",
		}))
	}
	res, err := s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, nil, err
	}
	for i, raw := range res {
		st, err := decode[struct {
			Type     string    `json:"type"`
			Parent   *string   `json:"parent"`
			Scale    []float64 `json:"scale"`
			Location []float64 `json:"location"`
		}](raw)
		if err != nil {
			return nil, nil, err
		}
		if st.Parent == nil || !in[*st.Parent] {
			roots = append(roots, root{objects[i], st.Scale, st.Location})
		}
		switch st.Type {
		case "MESH", "CURVE", "SURFACE", "FONT", "META":
			geometry = append(geometry, objects[i])
		}
	}
	return roots, geometry, nil
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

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
	list := bridge.List("bpy.data.objects", "name")
	res, err := s.batch(ctx, req, "import "+filepath.Base(path), list, bridge.Op(op, map[string]any{"filepath": path}), list)
	if err != nil {
		return nil, err
	}
	before, err := names(res[0])
	if err != nil {
		return nil, err
	}
	after, err := names(res[2])
	if err != nil {
		return nil, err
	}
	had := map[string]bool{}
	for _, n := range before {
		had[n] = true
	}
	added := []string{}
	for _, n := range after {
		if !had[n] {
			added = append(added, n)
		}
	}
	return added, nil
}

// animateBone checks that bone is a pose bone of an armature and returns
// its path, the data path to key on it, and its rotation mode if that is
// one Euler keys cannot drive (else "").
func (s *Server) animateBone(ctx context.Context, req *mcp.CallToolRequest, in animateIn) (pb, dataPath, wasMode string, err error) {
	obj := bridge.Obj(in.Object)
	res, err := s.batch(ctx, req, "", bridge.Get(obj, "type"))
	if err != nil {
		return "", "", "", err
	}
	var info struct{ Type string }
	_ = json.Unmarshal(res[0], &info)
	if info.Type != "ARMATURE" {
		return "", "", "", fmt.Errorf("bone needs an armature object; %s is a %s", in.Object, info.Type)
	}
	dataPath = or(in.DataPath, "rotation_euler")
	if strings.Contains(dataPath, "pose.bones") {
		return "", "", "", fmt.Errorf("with bone, data_path is the bone's own path (rotation_euler, location, scale), not %s", dataPath)
	}
	pb = bridge.Item(obj+".pose.bones", in.Bone)
	res, err = s.batch(ctx, req, "", bridge.Get(pb, "rotation_mode"))
	if err != nil {
		return "", "", "", fmt.Errorf("armature %s has no bone %q: %w", in.Object, in.Bone, err)
	}
	var mode struct {
		RotationMode string `json:"rotation_mode"`
	}
	_ = json.Unmarshal(res[0], &mode)
	if dataPath == "rotation_euler" && (mode.RotationMode == "QUATERNION" || mode.RotationMode == "AXIS_ANGLE") {
		wasMode = mode.RotationMode
	}
	return pb, dataPath, wasMode, nil
}

// keyInterpolation returns the steps that set interpolation on the keys at
// frames of every F-curve for fcPath (all its array indices) on the action
// of the ID at id, and how many keys that is. Blender 5 actions are
// layered: the F-curves are in the channelbag of the ID's slot, on the
// first layer's keyframe strip. Blender 4.2 and 4.3 actions hold them
// directly, and 4.4 and 4.5 have both kinds (is_action_layered).
func (s *Server) keyInterpolation(ctx context.Context, req *mcp.CallToolRequest, id, fcPath string, frames []int, interp string) ([]bridge.Step, int, error) {
	action := id + ".animation_data.action"
	res, err := s.batch(ctx, req, "", bridge.Dir(action))
	if err != nil {
		return nil, 0, err
	}
	var names []string
	_ = json.Unmarshal(res[0], &names)
	layered := !slices.Contains(names, "fcurves")
	if slices.Contains(names, "is_action_layered") && !layered {
		if res, err = s.batch(ctx, req, "", bridge.Get(action, "is_action_layered")); err != nil {
			return nil, 0, err
		}
		var a struct {
			Layered bool `json:"is_action_layered"`
		}
		_ = json.Unmarshal(res[0], &a)
		layered = a.Layered
	}
	owner := bridge.Get(action)
	if layered {
		owner = bridge.Call(action+".layers[0].strips[0].channelbag", bridge.Ref(id+".animation_data.action_slot"))
	}
	res, err = s.batch(ctx, req, "", owner, bridge.List("$0.fcurves", "data_path", "array_index"))
	if err != nil {
		return nil, 0, err
	}
	var curves []struct {
		DataPath string `json:"data_path"`
	}
	_ = json.Unmarshal(res[1], &curves)
	norm := func(p string) string { return strings.ReplaceAll(p, "'", `"`) }
	var idx []int
	lists := []bridge.Step{owner}
	for i, c := range curves {
		if norm(c.DataPath) == norm(fcPath) {
			idx = append(idx, i)
			lists = append(lists, bridge.List(fmt.Sprintf("$0.fcurves[%d].keyframe_points", i), "co"))
		}
	}
	if len(idx) == 0 {
		return nil, 0, nil
	}
	if res, err = s.batch(ctx, req, "", lists...); err != nil {
		return nil, 0, err
	}
	steps := []bridge.Step{owner}
	for n, i := range idx {
		var points []struct {
			Co []float64 `json:"co"`
		}
		_ = json.Unmarshal(res[n+1], &points)
		for j, p := range points {
			if len(p.Co) == 2 && slices.ContainsFunc(frames, func(f int) bool { return math.Abs(p.Co[0]-float64(f)) < 1e-3 }) {
				steps = append(steps, bridge.Set(fmt.Sprintf("$0.fcurves[%d].keyframe_points[%d]", i, j), map[string]any{"interpolation": interp}))
			}
		}
	}
	return steps, len(steps) - 1, nil
}

// floats reads a JSON number list.
func floats(v any) ([]float64, bool) {
	a, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]float64, len(a))
	for i, x := range a {
		f, ok := x.(float64)
		if !ok {
			return nil, false
		}
		out[i] = f
	}
	return out, true
}
