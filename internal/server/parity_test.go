package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestParityWithOriginal calls each of ricky-yosh/blender-mcp's 21 tools
// exactly as that server's clients did: arguments nested under "params"
// (each tool took one pydantic model), optional fields left out so its
// defaults apply. Each row checks what the original promised. Where we
// differ on purpose, the row asserts our documented behaviour instead, so
// a change shows up here. The README's "Coming from the original" has them.
func TestParityWithOriginal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()
	for _, o := range []string{"Cube", "Light", "Camera"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	p := func(args map[string]any) map[string]any { return map[string]any{"params": args} }
	glb := filepath.Join(dir, "parity.glb")
	sel := filepath.Join(dir, "selected.glb")

	for _, tc := range []struct {
		name    string
		tool    string
		args    map[string]any // nil: the tool took no arguments
		wantErr string
		check   func(t *testing.T, r reply)
	}{
		{name: "check_connection (unlisted alias of status)", tool: "blender_check_connection", check: func(t *testing.T, r reply) {
			if r.json["connected"] != true || r.json["blender"] == nil {
				t.Errorf("want connected plus status fields: %s", r.text)
			}
		}},
		{name: "get_scene_info", tool: "blender_get_scene_info", check: func(t *testing.T, r reply) {
			for _, k := range []string{"scene_name", "frame_start", "frame_end", "fps", "engine", "objects"} {
				if _, ok := r.json[k]; !ok {
					t.Errorf("missing %s: %s", k, r.text)
				}
			}
		}},
		{name: "create_object with only a name: CUBE at the origin", tool: "blender_create_object", args: p(map[string]any{"name": "PCube"}), check: func(t *testing.T, r reply) {
			if r.json["name"] != "PCube" || r.json["type"] != "MESH" || !near3(r.json["location"], 0, 0, 0) || !near3(r.json["dimensions"], 2, 2, 2) {
				t.Errorf("want a 2 m cube named PCube at the origin: %s", r.text)
			}
		}},
		{name: "create_object every field", tool: "blender_create_object", args: p(map[string]any{"name": "PSphere", "type": "SPHERE", "location": []float64{3, 0, 0}, "scale": []float64{1, 1, 2}}), check: func(t *testing.T, r reply) {
			if !near3(r.json["location"], 3, 0, 0) || !near3(r.json["scale"], 1, 1, 2) {
				t.Errorf("transform not applied: %s", r.text)
			}
		}},
		{name: "create_object each original type", tool: "blender_create_object", args: p(map[string]any{"name": "PEmpty", "type": "EMPTY"}), check: func(t *testing.T, r reply) {
			if r.json["type"] != "EMPTY" {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "list_objects, no filter", tool: "blender_list_objects", args: p(map[string]any{}), check: func(t *testing.T, r reply) {
			for _, n := range []string{"PCube", "PSphere", "PEmpty"} {
				if !strings.Contains(r.text, `"`+n+`"`) {
					t.Errorf("missing %s: %s", n, r.text)
				}
			}
		}},
		{name: "list_objects by type", tool: "blender_list_objects", args: p(map[string]any{"type": "MESH"}), check: func(t *testing.T, r reply) {
			if strings.Contains(r.text, "PEmpty") || !strings.Contains(r.text, "PCube") {
				t.Errorf("type filter: %s", r.text)
			}
		}},
		{name: "get_object_info", tool: "blender_get_object_info", args: p(map[string]any{"name": "PCube"}), check: func(t *testing.T, r reply) {
			for _, k := range []string{"name", "type", "location", "rotation_euler", "scale", "dimensions", "visible", "parent", "children", "materials", "custom_properties", "vertex_count", "polygon_count"} {
				if _, ok := r.json[k]; !ok {
					t.Errorf("missing the original's %s: %s", k, r.text)
				}
			}
		}},
		{name: "set_transform, radians", tool: "blender_set_transform", args: p(map[string]any{"name": "PCube", "location": []float64{1, 2, 3}, "rotation_euler": []float64{0, 0, math.Pi / 2}}), check: func(t *testing.T, r reply) {
			if !near3(r.json["location"], 1, 2, 3) || !near3(r.json["rotation_euler"], 0, 0, math.Pi/2) || !near3(r.json["scale"], 1, 1, 1) {
				t.Errorf("want location set, rotation in radians, scale untouched: %s", r.text)
			}
		}},
		{name: "set_name", tool: "blender_set_name", args: p(map[string]any{"name": "PSphere", "new_name": "PBall"}), check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, "PBall") {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "create_material", tool: "blender_create_material", args: p(map[string]any{"name": "PMat"})},
		{name: "assign_material", tool: "blender_assign_material", args: p(map[string]any{"object": "PCube", "material": "PMat"})},
		{name: "set_material_color, rgb", tool: "blender_set_material_color", args: p(map[string]any{"material": "PMat", "color": []float64{1, 0, 0}})},
		{name: "set_material_color, rgba", tool: "blender_set_material_color", args: p(map[string]any{"material": "PMat", "color": []float64{1, 0, 0, 1}})},
		{name: "set_material_pbr, all the original's fields", tool: "blender_set_material_pbr", args: p(map[string]any{"material": "PMat", "metallic": 0.5, "roughness": 0.2, "alpha": 1.0, "ior": 1.45, "emission": []float64{0, 0, 1}, "emission_strength": 2.0})},
		{name: "set_material_pbr refuses what pydantic refused", tool: "blender_set_material_pbr", args: p(map[string]any{"material": "PMat", "roughness": 7.0}), wantErr: "roughness is 7; it must be between 0 and 1"},
		{name: "set_material_pbr refuses negative strength", tool: "blender_set_material_pbr", args: p(map[string]any{"material": "PMat", "emission_strength": -1.0}), wantErr: "emission_strength is -1"},
		{name: "list_materials", tool: "blender_list_materials", check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, `"PMat"`) || !strings.Contains(r.text, `"users"`) {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "create_armature, all defaults", tool: "blender_create_armature", args: p(map[string]any{}), check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, "Armature") {
				t.Errorf("want the default name Armature: %s", r.text)
			}
		}},
		{name: "set_keyframe, default data_path", tool: "blender_set_keyframe", args: p(map[string]any{"object": "PCube", "frame": 10})},
		{name: "set_keyframe, explicit data_path", tool: "blender_set_keyframe", args: p(map[string]any{"object": "PCube", "frame": 20, "data_path": "rotation_euler"})},
		{name: "list_actions", tool: "blender_list_actions", check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, "PCube") {
				t.Errorf("want PCube's action: %s", r.text)
			}
		}},
		{name: "set_godot_custom_properties", tool: "blender_set_godot_custom_properties", args: p(map[string]any{"object": "PCube", "properties": map[string]any{"godot_type": "RigidBody3D", "mass": 2.5}})},
		{name: "export_gltf, only a path", tool: "blender_export_gltf", args: p(map[string]any{"path": glb}), check: func(t *testing.T, r reply) {
			doc := glbJSON(t, glb)
			// Fault 2 in the original: export_extras was never set, so the
			// properties the previous call wrote never reached Godot.
			if !strings.Contains(string(doc), `"godot_type":"RigidBody3D"`) {
				t.Errorf("custom properties missing from the GLB's extras: %.400s", doc)
			}
			if !strings.Contains(string(doc), `"animations"`) {
				t.Errorf("animations default to on: %.400s", doc)
			}
		}},
		{name: "export_gltf, every original field", tool: "blender_export_gltf", args: p(map[string]any{
			"path": filepath.Join(dir, "sep.gltf"), "format": "GLTF_SEPARATE", "apply_modifiers": true, "animations": false, "skins": true,
			"shape_keys": true, "tangents": true, "vertex_colors": true, "cameras": false, "lights": false,
		}), check: func(t *testing.T, r reply) {
			if _, err := os.Stat(filepath.Join(dir, "sep.gltf")); err != nil {
				t.Errorf("GLTF_SEPARATE: %v", err)
			}
		}},
		{name: "select PBall, as a user would before export_selected", tool: "blender_select_objects", args: map[string]any{"names": []string{"PBall"}}},
		{name: "export_selected_gltf exports the selection", tool: "blender_export_selected_gltf", args: p(map[string]any{"path": sel}), check: func(t *testing.T, r reply) {
			doc := string(glbJSON(t, sel))
			if !strings.Contains(doc, `"PBall"`) || strings.Contains(doc, `"PCube"`) {
				t.Errorf("want only the selected PBall: %.400s", doc)
			}
		}},
		// Different by design: we return {stdout, result} with result as
		// JSON, where the original returned {executed, output: str(_result)}.
		// Phase 3 decides on the compatibility keys.
		{name: "execute_python", tool: "blender_execute_python", args: p(map[string]any{"code": "import bpy\n_result = len(bpy.data.objects) * 0 + 42"}), check: func(t *testing.T, r reply) {
			if asNum(r.json["result"]) != 42 {
				t.Errorf("want result 42: %s", r.text)
			}
		}},
		{name: "set_render_settings", tool: "blender_set_render_settings", args: p(map[string]any{"engine": "CYCLES", "resolution_x": 320, "resolution_y": 240, "fps": 30})},
		{name: "set_render_settings refuses fps over 240", tool: "blender_set_render_settings", args: p(map[string]any{"fps": 500}), wantErr: "fps is 500"},
		{name: "get_scene_info reflects the settings", tool: "blender_get_scene_info", check: func(t *testing.T, r reply) {
			if r.json["engine"] != "CYCLES" || asNum(r.json["fps"]) != 30 {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "delete_object", tool: "blender_delete_object", args: p(map[string]any{"name": "PBall"})},
		{name: "deleted is gone", tool: "blender_get_object_info", args: p(map[string]any{"name": "PBall"}), wantErr: "PBall"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.call(tc.tool, tc.args)
			if tc.wantErr != "" {
				if !r.isErr || !strings.Contains(r.text, tc.wantErr) {
					t.Fatalf("want an error mentioning %q, got isError=%v: %s", tc.wantErr, r.isErr, r.text)
				}
				return
			}
			if r.isErr {
				t.Fatalf("%s", r.text)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

func near3(v any, x, y, z float64) bool {
	a := asVec(v)
	return len(a) == 3 && math.Abs(a[0]-x) < 1e-4 && math.Abs(a[1]-y) < 1e-4 && math.Abs(a[2]-z) < 1e-4
}

// glbJSON is a GLB's JSON chunk, compacted.
func glbJSON(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 20 || string(data[:4]) != "glTF" {
		t.Fatalf("%s is not a GLB", path)
	}
	n := binary.LittleEndian.Uint32(data[12:16])
	if string(data[16:20]) != "JSON" || int(20+n) > len(data) {
		t.Fatalf("%s: no JSON chunk", path)
	}
	var out bytes.Buffer
	if err := json.Compact(&out, data[20:20+n]); err != nil {
		t.Fatal(fmt.Errorf("%s: %w", path, err))
	}
	return out.Bytes()
}
