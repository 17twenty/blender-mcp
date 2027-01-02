package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// TestHeadlessIntegration drives a real headless Blender through every tool
// as one modelling session, each step building on the last. It needs
// Blender, so it runs only with BLENDER_MCP_INTEGRATION=1 (and BLENDER_PATH
// if Blender is not in the usual place).
func TestHeadlessIntegration(t *testing.T) {
	if os.Getenv("BLENDER_MCP_INTEGRATION") == "" {
		t.Skip("set BLENDER_MCP_INTEGRATION=1 to run against a real Blender")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dir := t.TempDir()
	texture := filepath.Join(dir, "checker.png")
	writeChecker(t, texture)

	m := bridge.NewManager(bridge.Config{Mode: bridge.ModeHeadless, Log: testLog{t}})
	defer m.Close()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := New(m, "test", Options{Python: true}).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	var progress atomic.Int32
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(context.Context, *mcp.ProgressNotificationClientRequest) { progress.Add(1) },
	})
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	type result struct {
		text  string
		json  map[string]any
		list  []any
		image *mcp.ImageContent
	}
	call := func(t *testing.T, name string, args map[string]any) (result, bool) {
		t.Helper()
		params := &mcp.CallToolParams{Name: name, Arguments: args}
		params.SetProgressToken(name)
		res, err := cs.CallTool(ctx, params)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var r result
		for _, c := range res.Content {
			switch c := c.(type) {
			case *mcp.TextContent:
				r.text += c.Text
			case *mcp.ImageContent:
				r.image = c
			}
		}
		_ = json.Unmarshal([]byte(r.text), &r.json)
		_ = json.Unmarshal([]byte(r.text), &r.list)
		return r, res.IsError
	}

	num := func(v any) float64 { f, _ := v.(float64); return f }
	vec := func(v any) []float64 {
		a, _ := v.([]any)
		out := make([]float64, len(a))
		for i, x := range a {
			out[i] = num(x)
		}
		return out
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

	// A blank reference for compare_to_reference: its first run's saved
	// output then gives an exact reference of the scene to compare against.
	blank := image.NewNRGBA(image.Rect(0, 0, 160, 120))
	draw.Draw(blank, blank.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	var blankPNG bytes.Buffer
	if err := png.Encode(&blankPNG, blank); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blank.png"), blankPNG.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	cmp := func(extra map[string]any) map[string]any {
		args := map[string]any{"camera": "Cam", "engine": "BLENDER_WORKBENCH"}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}
	var selfIoU float64
	// A two-view sheet for reference_image: 0.01 m/px, a 1.6 m figure.
	var sheetPNG bytes.Buffer
	if err := png.Encode(&sheetPNG, turnaround(260, 200, image.Rect(40, 20, 80, 180), image.Rect(160, 20, 185, 180))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sheet.png"), sheetPNG.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// The posed shape and bone-parented position before blender_unrig.
	var unrigDims, unrigHat []float64
	var unrigData string
	var unrigSkirtDims []float64
	var unrigSkirt []any
	// blender_hair_rig: the groom's world vertices before rigging, and the
	// chain root heads (armature space) after.
	var hairRest [][]float64
	hairRoots := map[string][]float64{}
	hairMoves := func(t *testing.T, r result) (pos [][]float64, groups []map[string]float64) {
		t.Helper()
		res, _ := r.json["result"].(map[string]any)
		ps, _ := res["pos"].([]any)
		gs, _ := res["groups"].([]any)
		if len(ps) != len(hairRest) || len(gs) != len(hairRest) {
			t.Fatalf("%d positions, %d weight lists, want %d: %.300s", len(ps), len(gs), len(hairRest), r.text)
		}
		for i := range ps {
			pos = append(pos, vec(ps[i]))
			m := map[string]float64{}
			for _, g := range gs[i].([]any) {
				pair := g.([]any)
				m[pair[0].(string)] = num(pair[1])
			}
			groups = append(groups, m)
		}
		return pos, groups
	}
	steps := []struct {
		tool    string
		args    map[string]any
		wantErr string // substring of a tool error; "" means it must succeed
		check   func(t *testing.T, r result)
	}{
		{tool: "blender_status", check: func(t *testing.T, r result) {
			if r.json["background"] != true {
				t.Errorf("want a background Blender, got %s", r.text)
			}
		}},
		{tool: "blender_check_connection", check: func(t *testing.T, r result) {
			if r.json["connected"] != true || r.json["background"] != true {
				t.Errorf("want connected plus the status fields, got %s", r.text)
			}
		}},
		{tool: "blender_new_file", args: map[string]any{"empty": true}},
		{tool: "blender_list_objects", check: func(t *testing.T, r result) {
			if len(r.list) != 0 {
				t.Errorf("empty file has objects: %s", r.text)
			}
		}},

		// Objects
		{tool: "blender_create_object", args: map[string]any{"type": "cube", "name": "Crate", "location": []float64{0, 0, 1}, "size": 2}, check: func(t *testing.T, r result) {
			if r.json["name"] != "Crate" || num(r.json["vertex_count"]) != 8 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_create_object", args: map[string]any{"type": "dodecahedron"}, wantErr: "want one of"},
		{tool: "blender_create_object", args: map[string]any{"type": "uv_sphere", "name": "Ball", "location": []float64{3, 0, 1}, "options": map[string]any{"segments": 16, "ring_count": 8}, "collection": "Props"}, check: func(t *testing.T, r result) {
			if cols := r.json["collections"].([]any); len(cols) != 1 || cols[0] != "Props" {
				t.Errorf("collections = %v, want [Props]", cols)
			}
		}},
		{tool: "blender_create_mesh", args: map[string]any{
			"name": "Pyramid", "location": []float64{-3, 0, 0},
			"vertices": [][]float64{{-1, -1, 0}, {1, -1, 0}, {1, 1, 0}, {-1, 1, 0}, {0, 0, 1.5}},
			"faces":    [][]int{{3, 2, 1, 0}, {0, 1, 4}, {1, 2, 4}, {2, 3, 4}, {3, 0, 4}},
		}, check: func(t *testing.T, r result) {
			if num(r.json["vertex_count"]) != 5 || num(r.json["polygon_count"]) != 5 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_set_transform", args: map[string]any{"name": "Pyramid", "rotation": []float64{0, 0, 45}, "scale": []float64{1, 1, 2}}, check: func(t *testing.T, r result) {
			if rot := vec(r.json["rotation"]); !near(rot[2], 45) {
				t.Errorf("rotation = %v, want z 45°", rot)
			}
		}},
		// glTF imports arrive in QUATERNION mode. Setting rotation_euler
		// before rotation_mode (JSON sorts the keys) let the mode switch
		// convert the old quaternion back over the new angle: measured in
		// the live demo as a rotation that silently stayed 0.
		{tool: "blender_set", args: map[string]any{"path": `bpy.data.objects["Pyramid"]`, "values": map[string]any{"rotation_mode": "QUATERNION"}}},
		{tool: "blender_set_transform", args: map[string]any{"name": "Pyramid", "rotation": []float64{0, 0, 30}}, check: func(t *testing.T, r result) {
			if rot := vec(r.json["rotation"]); !near(rot[2], 30) {
				t.Errorf("from quaternion mode: rotation = %v, want z 30°", rot)
			}
		}},
		{tool: "blender_set", args: map[string]any{"path": `bpy.data.objects["Ball"]`, "values": map[string]any{"rotation_mode": "QUATERNION"}}},
		{tool: "blender_look_at", args: map[string]any{"object": "Ball", "look_at": []float64{3, 0, 10}}, check: func(t *testing.T, r result) {
			// Looking straight up from below: -Z points up, so rotation x 180°.
			if rot := vec(r.json["rotation"]); !near(math.Abs(rot[0]), 180) {
				t.Errorf("from quaternion mode: rotation = %v, want x 180°", rot)
			}
		}},
		{tool: "blender_set_transform", args: map[string]any{"name": "Ball", "rotation": []float64{0, 0, 0}}},
		{tool: "blender_set_origin", args: map[string]any{"name": "Crate", "to": "BOTTOM"}, check: func(t *testing.T, r result) {
			// The crate spans z 0..2, so its base is at z 0.
			if loc := vec(r.json["location"]); !near(loc[2], 0) {
				t.Errorf("location = %v, want z 0", loc)
			}
		}},
		{tool: "blender_duplicate_object", args: map[string]any{"name": "Crate", "new_name": "Crate2", "location": []float64{0, 3, 0}}, check: func(t *testing.T, r result) {
			if r.json["name"] != "Crate2" || r.json["data"] == "Crate" {
				t.Errorf("want an unlinked copy named Crate2, got %s", r.text)
			}
		}},
		{tool: "blender_set_name", args: map[string]any{"name": "Crate2", "new_name": "Crate.Small"}},
		{tool: "blender_set_parent", args: map[string]any{"child": "Crate.Small", "parent": "Crate"}, check: func(t *testing.T, r result) {}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Crate.Small"}, check: func(t *testing.T, r result) {
			if r.json["parent"] != "Crate" || !near(vec(r.json["world_location"])[1], 3) {
				t.Errorf("want parented and still at y 3: %s", r.text)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Nope"}, wantErr: `no object "Nope" in this file`},
		// A near miss names the real object instead of a 40-line traceback.
		{tool: "blender_get_object_info", args: map[string]any{"name": "crate"}, wantErr: `did you mean "Crate"`},

		// Mesh editing and modifiers
		{tool: "blender_edit_mesh", args: map[string]any{"object": "Crate", "operations": []map[string]any{{"operator": "mesh.subdivide", "kwargs": map[string]any{"number_cuts": 1}}}}, check: func(t *testing.T, r result) {
			if num(r.json["vertex_count"]) <= 8 {
				t.Errorf("subdivide did not add vertices: %v", r.json["vertex_count"])
			}
		}},
		{tool: "blender_edit_mesh", args: map[string]any{"object": "Crate", "operations": []map[string]any{{"operator": "object.delete"}}}, wantErr: "not a mesh.* or uv.*"},
		{tool: "blender_add_modifier", args: map[string]any{"object": "Pyramid", "type": "BEVEL", "settings": map[string]any{"width": 0.1, "segments": 3}}, check: func(t *testing.T, r result) {
			if r.json["segments"] != 3.0 || !near(num(r.json["width"]), 0.1) {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_set_modifier", args: map[string]any{"object": "Pyramid", "modifier": "Bevel", "settings": map[string]any{"segments": 2}}, check: func(t *testing.T, r result) {
			if r.json["segments"] != 2.0 {
				t.Errorf("segments = %v", r.json["segments"])
			}
		}},
		{tool: "blender_apply_modifier", args: map[string]any{"object": "Pyramid", "modifier": "Bevel"}, check: func(t *testing.T, r result) {
			if num(r.json["vertex_count"]) <= 5 || len(r.json["modifiers"].([]any)) != 0 {
				t.Errorf("bevel not applied: %s", r.text)
			}
		}},
		{tool: "blender_add_modifier", args: map[string]any{"object": "Ball", "type": "SUBSURF", "settings": map[string]any{"levels": 1}}},
		{tool: "blender_get_modifier", args: map[string]any{"object": "Ball", "modifier": "Subsurf"}, check: func(t *testing.T, r result) {
			if r.json["levels"] != 1.0 || r.json["type"] != "SUBSURF" {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_remove_modifier", args: map[string]any{"object": "Ball", "modifier": "Subsurf"}},
		{tool: "blender_create_object", args: map[string]any{"type": "cylinder", "name": "Drill", "location": []float64{0, 0, 2}, "size": 0.4, "options": map[string]any{"depth": 3}}},
		{tool: "blender_boolean", args: map[string]any{"object": "Crate", "cutter": "Drill", "delete_cutter": true}, check: func(t *testing.T, r result) {
			if len(r.json["modifiers"].([]any)) != 0 {
				t.Errorf("boolean not applied: %s", r.text)
			}
		}},
		{tool: "blender_uv_unwrap", args: map[string]any{"object": "Crate"}},
		{tool: "blender_shade", args: map[string]any{"names": []string{"Ball"}, "mode": "auto", "angle": 40}},

		// Materials and nodes
		{tool: "blender_create_material", args: map[string]any{"name": "Wood", "color": []float64{0.6, 0.35, 0.15}, "roughness": 0.7}, check: func(t *testing.T, r result) {
			if r.json["created"] != "Wood" {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_assign_material", args: map[string]any{"object": "Crate", "material": "Wood"}},
		{tool: "blender_set_material_pbr", args: map[string]any{"material": "Wood", "metallic": 0.1, "emission": []float64{1, 0.5, 0}, "emission_strength": 0.2}},
		{tool: "blender_set_material_color", args: map[string]any{"material": "Wood", "color": []float64{0.5, 0.3, 0.1, 1}}},
		// Solid view and Workbench show the viewport colour, not the shader's.
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.materials["Wood"]`, "props": []string{"diffuse_color", "metallic"}}, check: func(t *testing.T, r result) {
			if c := vec(r.json["diffuse_color"]); len(c) != 4 || !near(c[0], 0.5) || !near(c[2], 0.1) || !near(num(r.json["metallic"]), 0.1) {
				t.Errorf("viewport colour does not follow the material: %s", r.text)
			}
		}},
		{tool: "blender_add_texture", args: map[string]any{"material": "Wood", "image": texture}},
		{tool: "blender_add_node", args: map[string]any{"material": "Wood", "type": "ShaderNodeTexNoise", "name": "Grain", "inputs": map[string]any{"Scale": 12.0}}},
		{tool: "blender_link_nodes", args: map[string]any{"material": "Wood", "from_node": "Grain", "from_socket": "Fac", "to_node": "Principled BSDF", "to_socket": "Roughness"}},
		{tool: "blender_set_node", args: map[string]any{"material": "Wood", "node": "Grain", "inputs": map[string]any{"Scale": 20.0, "Detail": 4.0}}},
		{tool: "blender_add_node", args: map[string]any{"material": "Wood", "type": "ShaderNodeBump", "name": "Spare"}},
		{tool: "blender_remove_node", args: map[string]any{"material": "Wood", "node": "Spare"}},
		{tool: "blender_list_nodes", args: map[string]any{"material": "Wood"}, check: func(t *testing.T, r result) {
			if !strings.Contains(r.text, `"from_node":"Grain"`) || !strings.Contains(r.text, "ShaderNodeTexImage") {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get_node", args: map[string]any{"material": "Wood", "node": "Grain"}, check: func(t *testing.T, r result) {
			if !strings.Contains(r.text, `"name":"Scale","type":"VALUE","value":20`) || strings.Contains(r.text, "Spare") {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_list_nodes", args: map[string]any{}, wantErr: "exactly one of"},
		// ShaderNodeMix has float, vector and colour sockets all named A
		// and B; in RGBA mode a name means the colour one, the only enabled.
		{tool: "blender_add_node", args: map[string]any{"material": "Wood", "type": "ShaderNodeMix", "name": "Tint", "properties": map[string]any{"data_type": "RGBA"},
			"inputs": map[string]any{"A": []float64{0.25, 0.5, 0.75, 1}, "Factor": 0.3}}},
		{tool: "blender_link_nodes", args: map[string]any{"material": "Wood", "from_node": "Grain", "from_socket": "Color", "to_node": "Tint", "to_socket": "B"}},
		{tool: "blender_link_nodes", args: map[string]any{"material": "Wood", "from_node": "Tint", "from_socket": "Result", "to_node": "Principled BSDF", "to_socket": "Base Color"}},
		// A socket index passed as a number, as agents do for shared names,
		// used to fail schema validation before the call ran.
		{tool: "blender_link_nodes", args: map[string]any{"material": "Wood", "from_node": "Grain", "from_socket": "Color", "to_node": "Tint", "to_socket": 7}},
		{tool: "blender_get_node", args: map[string]any{"material": "Wood", "node": "Tint"}, check: func(t *testing.T, r result) {
			ins, _ := r.json["inputs"].([]any)
			var gotA, gotB, gotF bool
			for _, x := range ins {
				m := x.(map[string]any)
				switch {
				case m["name"] == "A" && m["type"] == "RGBA":
					v, _ := m["value"].([]any)
					gotA = len(v) == 4 && near(num(v[0]), 0.25) && near(num(v[2]), 0.75)
				case m["name"] == "B" && m["type"] == "RGBA":
					gotB = m["linked"] == true
				case m["name"] == "Factor" && m["type"] == "VALUE":
					gotF = near(num(m["value"]), 0.3)
				}
			}
			if !gotA || !gotB || !gotF {
				t.Errorf("colour A set %v, colour B linked %v, factor %v: %s", gotA, gotB, gotF, r.text)
			}
		}},
		{tool: "blender_set_node", args: map[string]any{"material": "Wood", "node": "Tint", "inputs": map[string]any{"A_Color": []float64{1, 0, 0, 1}, "7": []float64{0, 1, 0, 1}}}},
		{tool: "blender_set_node", args: map[string]any{"material": "Wood", "node": "Tint", "inputs": map[string]any{"Colour": 1.0}}, wantErr: "no input socket \"Colour\""},
		{tool: "blender_set_node", args: map[string]any{"material": "Wood", "node": "Tint", "inputs": map[string]any{"99": 1.0}}, wantErr: "out of range"},
		{tool: "blender_list_materials", check: func(t *testing.T, r result) {
			if !strings.Contains(r.text, `"name":"Wood"`) {
				t.Errorf("got %s", r.text)
			}
		}},

		// Camera, lights, world
		{tool: "blender_create_camera", args: map[string]any{"name": "Cam", "location": []float64{0, -12, 4}, "look_at_object": "Crate", "lens": 40}, check: func(t *testing.T, r result) {
			// Aiming from straight in front: no yaw, pitched up from -Z.
			rot := vec(r.json["rotation_degrees"])
			if !near(rot[2], 0) || rot[0] < 60 || rot[0] > 90 {
				t.Errorf("rotation = %v", rot)
			}
		}},
		{tool: "blender_create_light", args: map[string]any{"type": "area", "name": "Key", "location": []float64{4, -4, 6}, "look_at": []float64{0, 0, 1}, "energy": 800, "size": 3}},
		{tool: "blender_create_light", args: map[string]any{"type": "sun", "name": "Sun", "energy": 3, "rotation": []float64{40, 0, 30}}},
		{tool: "blender_look_at", args: map[string]any{"object": "Key", "look_at_object": "Ball"}},
		{tool: "blender_create_light_probe", args: map[string]any{"type": "VOLUME", "name": "Irradiance", "location": []float64{0, 0, 1}, "size": []float64{3, 3, 1.5}}, check: func(t *testing.T, r result) {
			if r.json["type"] != "LIGHT_PROBE" || !near3(r.json["scale"], 3, 3, 1.5) {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_delete_object", args: map[string]any{"name": "Irradiance"}},
		{tool: "blender_set_world", args: map[string]any{"color": []float64{0.05, 0.06, 0.08}, "strength": 0.5}},
		{tool: "blender_set_render_settings", args: map[string]any{"engine": "BLENDER_EEVEE", "resolution_x": 640, "resolution_y": 360, "samples": 4}, check: func(t *testing.T, r result) {
			if r.json["resolution_x"] != 640.0 || r.json["samples"] != 4.0 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_set_camera", args: map[string]any{"camera": "Cam", "f_stop": 1.4, "focus_object": "Crate"}, check: func(t *testing.T, r result) {
			if r.json["dof"] != true || r.json["focus_object"] != "Crate" || r.json["f_stop"] != 1.4 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_add_constraint", args: map[string]any{"object": "Key", "type": "TRACK_TO", "target": "Crate", "name": "Aim"}, check: func(t *testing.T, r result) {
			if r.json["name"] != "Aim" || r.json["type"] != "TRACK_TO" {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_remove_constraint", args: map[string]any{"object": "Key", "constraint": "Aim"}},

		// Physics: a silk sheet drops over the crate and a die onto
		// passive ground, in one simulation; both are frozen.
		{tool: "blender_create_object", args: map[string]any{"type": "GRID", "name": "Sheet", "location": []float64{0, 0, 4}, "size": 4, "options": map[string]any{"x_subdivisions": 24, "y_subdivisions": 24}}},
		{tool: "blender_add_physics", args: map[string]any{"object": "Sheet", "type": "CLOTH", "preset": "SILK", "weld": true}, check: func(t *testing.T, r result) {
			if r.json["preset"] != "SILK" || num(r.json["vertices"]) != 625 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_add_physics", args: map[string]any{"object": "Crate", "type": "COLLISION"}},
		{tool: "blender_add_physics", args: map[string]any{"object": "Sheet", "type": "VAPOUR"}, wantErr: "want CLOTH"},
		{tool: "blender_add_physics", args: map[string]any{"object": "Sheet", "type": "CLOTH", "pin": map[string]any{"bones": []string{"Spine"}}}, wantErr: `no vertex group "Spine"`},
		{tool: "blender_add_physics", args: map[string]any{"object": "Sheet", "type": "CLOTH", "pin": map[string]any{"above_z": 9}, "pin_near": "Crate"}, wantErr: "not both"},
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "Die", "location": []float64{6, 0, 5}, "size": 0.5}},
		{tool: "blender_add_physics", args: map[string]any{"object": "Die", "type": "RIGID_ACTIVE", "mass": 2}},
		{tool: "blender_create_object", args: map[string]any{"type": "PLANE", "name": "Ground", "location": []float64{6, 0, 0}, "size": 6}},
		{tool: "blender_add_physics", args: map[string]any{"object": "Ground", "type": "RIGID_PASSIVE"}},
		{tool: "blender_simulate", args: map[string]any{"frame_end": 40, "freeze": []string{"Sheet", "Die"}}, check: func(t *testing.T, r result) {
			// Baked first (the sheet's cloth and the rigid-body world), so
			// an unfrozen one would replay any frame in any order.
			if frozen, _ := r.json["frozen"].([]any); len(frozen) != 2 || num(r.json["baked"]) != 2 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Sheet"}, check: func(t *testing.T, r result) {
			// It started flat at z 4; draped over a 2 m crate it has depth,
			// and with the cloth applied there is no modifier left.
			if d := vec(r.json["dimensions"]); d[2] < 0.5 || len(r.json["modifiers"].([]any)) != 0 {
				t.Errorf("sheet did not drape and freeze: dims %v, modifiers %v", d, r.json["modifiers"])
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Die"}, check: func(t *testing.T, r result) {
			// Fell from z 5 to rest on the ground (half its 0.5 m size up).
			if z := vec(r.json["world_location"])[2]; z > 0.5 {
				t.Errorf("die at z %.3f, want it landed", z)
			}
		}},
		{tool: "blender_simulate", args: map[string]any{"frame_end": 10}, wantErr: "nothing to simulate"},

		// Separate: two objects with different materials, joined, then
		// split again by material; the new part is named for its material.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "Body", "location": []float64{-6, 0, 1}}},
		{tool: "blender_assign_material", args: map[string]any{"object": "Body", "material": "Wood"}},
		{tool: "blender_create_material", args: map[string]any{"name": "Steel", "metallic": 1.0, "roughness": 0.2}},
		{tool: "blender_create_object", args: map[string]any{"type": "CYLINDER", "name": "Lens", "location": []float64{-6, -1.2, 1}, "rotation": []float64{90, 0, 0}, "size": 0.5}},
		{tool: "blender_assign_material", args: map[string]any{"object": "Lens", "material": "Steel"}},
		{tool: "blender_join_objects", args: map[string]any{"objects": []string{"Lens"}, "into": "Body"}},
		// `into` listed in `objects` too used to crash Blender outright
		// (the object was selected twice); it must just merge.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "JoinA", "location": []float64{-9, 0, 1}}},
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "JoinB", "location": []float64{-9, 2, 1}}},
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "JoinC", "location": []float64{-9, 4, 1}}},
		{tool: "blender_join_objects", args: map[string]any{"objects": []string{"JoinA", "JoinB", "JoinC"}, "into": "JoinA"}, check: func(t *testing.T, r result) {
			// Three cubes in a row along Y: the merged mesh spans all of them.
			if d := vec(r.json["dimensions"]); d[1] < 2.5*d[0] {
				t.Errorf("joined dimensions %v, want three cubes spanning Y", d)
			}
		}},
		{tool: "blender_join_objects", args: map[string]any{"objects": []string{"JoinA"}, "into": "JoinA"}, wantErr: "nothing to join"},
		{tool: "blender_delete_object", args: map[string]any{"name": "JoinA"}},
		{tool: "blender_separate", args: map[string]any{"object": "Body", "by": "MATERIAL"}, check: func(t *testing.T, r result) {
			// Blender decides which part keeps the original object; the
			// other is named for its material.
			parts, _ := r.json["parts"].([]any)
			names := map[string]string{}
			for _, p := range parts {
				m := p.(map[string]any)
				mats := m["materials"].([]any)
				if len(mats) == 1 {
					names[mats[0].(string)] = m["name"].(string)
				}
			}
			if len(parts) != 2 || names["Steel"] == "" || names["Wood"] == "" ||
				(names["Steel"] != "Body" && names["Steel"] != "Steel") || (names["Wood"] != "Body" && names["Wood"] != "Wood") {
				t.Errorf("want two parts, one per material, got %s", r.text)
			}
		}},
		{tool: "blender_separate", args: map[string]any{"object": "Body", "by": "VIBES"}, wantErr: "want MATERIAL or LOOSE"},
		// Pull one material off: the original object keeps its name and
		// its child, and only the named material moves.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "Duo", "location": []float64{-8, 4, 1}}},
		{tool: "blender_assign_material", args: map[string]any{"object": "Duo", "material": "Wood"}},
		{tool: "blender_create_object", args: map[string]any{"type": "CYLINDER", "name": "DuoLensSrc", "location": []float64{-8, 2.8, 1}, "rotation": []float64{90, 0, 0}, "size": 0.5}},
		{tool: "blender_assign_material", args: map[string]any{"object": "DuoLensSrc", "material": "Steel"}},
		{tool: "blender_join_objects", args: map[string]any{"objects": []string{"DuoLensSrc"}, "into": "Duo"}},
		{tool: "blender_create_object", args: map[string]any{"type": "EMPTY", "name": "DuoChild", "location": []float64{-8, 4, 3}}},
		{tool: "blender_set_parent", args: map[string]any{"child": "DuoChild", "parent": "Duo"}},
		{tool: "blender_separate", args: map[string]any{"object": "Duo", "materials": []string{"Steel"}, "name": "DuoLens"}, check: func(t *testing.T, r result) {
			parts, _ := r.json["parts"].([]any)
			if len(parts) != 2 {
				t.Fatalf("want 2 parts, got %s", r.text)
			}
			orig, lens := parts[0].(map[string]any), parts[1].(map[string]any)
			if orig["name"] != "Duo" || orig["original"] != true || strings.Join(toStrings(orig["materials"]), ",") != "Wood" {
				t.Errorf("original part: %v", orig)
			}
			if lens["name"] != "DuoLens" || lens["original"] != false || strings.Join(toStrings(lens["materials"]), ",") != "Steel" {
				t.Errorf("pulled-off part: %v", lens)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "DuoChild"}, check: func(t *testing.T, r result) {
			if r.json["parent"] != "Duo" {
				t.Errorf("the child lost its parent: %s", r.text)
			}
		}},
		{tool: "blender_separate", args: map[string]any{"object": "Duo", "materials": []string{"Unobtainium"}}, wantErr: `no material "Unobtainium"`},

		// Text
		// Loft: a capped torso from superellipse rings, listed shoulders
		// down (the reverse of the stacking axis) to prove the faces still
		// point out, then checked by Blender's own mesh analysis.
		{tool: "blender_loft", args: map[string]any{
			"name": "Torso", "segments": 48, "cap_start": true, "cap_end": true, "smooth": true,
			"rings": []map[string]any{
				{"center": []float64{-14, 0, 1.4}, "width": 0.36, "depth": 0.2, "squareness": 3},
				{"center": []float64{-14, 0, 1.1}, "width": 0.28, "depth": 0.18, "squareness": 2.5},
				{"center": []float64{-14, 0, 0.9}, "width": 0.34, "depth": 0.22, "squareness": 3},
			},
		}, check: func(t *testing.T, r result) {
			if d := vec(r.json["dimensions"]); math.Abs(d[0]-0.36) > 1e-3 || math.Abs(d[1]-0.22) > 1e-3 || math.Abs(d[2]-0.5) > 1e-3 {
				t.Errorf("torso dimensions %v, want [0.36 0.22 0.5]", d)
			}
		}},
		{tool: "blender_add_modifier", args: map[string]any{"object": "Torso", "type": "SUBSURF", "name": "Smooth", "settings": map[string]any{"levels": 1}}},
		// Measure reads the mesh as it renders, in world space, not its cage:
		// subdivision eases the 0.28 waist ring toward its 0.36 and 0.34
		// neighbours. A cut above the shoulders hits nothing.
		{tool: "blender_measure", args: map[string]any{"objects": []string{"Torso"}, "heights": []float64{1.1, 2}, "per_object": true}, check: func(t *testing.T, r result) {
			mn, mx := vec(r.json["min"]), vec(r.json["max"])
			if mx[2] > 1.4+1e-3 || mn[2] < 0.9-1e-3 || mx[0] > -14+0.18+1e-3 || mn[0] < -14-0.18-1e-3 {
				t.Errorf("world bounds %v..%v, want inside x -14±0.18, z 0.9..1.4", mn, mx)
			}
			cuts, _ := r.json["cuts"].([]any)
			if len(cuts) != 1 {
				t.Fatalf("want one cut (z=2 misses), got %s", r.text)
			}
			c := cuts[0].(map[string]any)
			if w := num(c["width"]); w <= 0.285 || w > 0.32 {
				t.Errorf("subdivided waist width %v, want about 0.30 (cage ring 0.28)", w)
			}
			if m, _ := r.json["missed_heights"].([]any); len(m) != 1 || num(m[0]) != 2 {
				t.Errorf("missed_heights %v, want [2]", r.json["missed_heights"])
			}
			objs, _ := r.json["objects"].([]any)
			if len(objs) != 1 || num(objs[0].(map[string]any)["vertices"]) <= 48*3 {
				t.Errorf("want the subdivided (evaluated) vertex count, got %v", r.json["objects"])
			}
		}},
		{tool: "blender_remove_modifier", args: map[string]any{"object": "Torso", "modifier": "Smooth"}},
		// A groom grown on a skull: every strand a ribbon of 2×segments
		// vertices, carrying root-to-tip and per-strand attributes, hanging
		// below the crown and never inside the skull.
		{tool: "blender_create_material", args: map[string]any{"name": "HairMat", "color": []float64{0.2, 0.12, 0.06}}},
		{tool: "blender_hair_strands", args: map[string]any{"name": "Groom", "material": "HairMat", "count": 60, "segments": 8, "length": 0.3,
			"skull":   map[string]any{"center": []float64{20, 0, 1.5}, "radii": []float64{0.08, 0.1, 0.09}},
			"front_z": 1.55, "side_z": 1.49, "back_z": 1.45, "part_width": 0.004, "clumps": 6, "clump": 0.3, "seed": 3}, check: func(t *testing.T, r result) {
			if num(r.json["strands"]) != 60 || num(r.json["vertices"]) != 60*8*2 || num(r.json["faces"]) != 60*7 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["Groom"].data.attributes["hair_root_tip"]`, "props": []string{"data_type", "domain"}}, check: func(t *testing.T, r result) {
			if r.json["data_type"] != "FLOAT" || r.json["domain"] != "POINT" {
				t.Errorf("hair_root_tip attribute: %s", r.text)
			}
		}},
		// HairUV runs across each ribbon (U) and root to tip (V): the first
		// face's corners are root-left, root-right, then a step up the strand.
		{tool: "blender_execute_python", args: map[string]any{"code": `me = bpy.data.objects["Groom"].data
uv = me.uv_layers["HairUV"].data
_result = [list(uv[i].uv) for i in range(4)] + [max(d.uv[1] for d in uv)]`}, check: func(t *testing.T, r result) {
			res, _ := r.json["result"].([]any)
			if len(res) != 5 {
				t.Fatalf("got %s", r.text)
			}
			c := func(i int) []float64 { return vec(res[i]) }
			if c(0)[0] != 0 || c(1)[0] != 1 || c(0)[1] != 0 || c(2)[1] <= 0 || math.Abs(num(res[4])-1) > 1e-6 {
				t.Errorf("HairUV corners %v %v %v, max V %v", c(0), c(1), c(2), res[4])
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["Groom"].data.attributes["hair_root_tip"]`, "props": []string{"data_type", "domain"}}, check: func(t *testing.T, r result) {
			if r.json["data_type"] != "FLOAT" || r.json["domain"] != "POINT" {
				t.Errorf("hair_root_tip attribute: %s", r.text)
			}
		}},
		{tool: "blender_measure", args: map[string]any{"objects": []string{"Groom"}, "heights": []float64{1.5}}, check: func(t *testing.T, r result) {
			mn, mx := vec(r.json["min"]), vec(r.json["max"])
			if mx[2] > 1.5+0.09+0.01 || mn[2] > 1.40 {
				t.Errorf("groom z %.3f..%.3f: want it to start at the crown and hang below the skull", mn[2], mx[2])
			}
			cuts, _ := r.json["cuts"].([]any)
			if len(cuts) != 1 || num(cuts[0].(map[string]any)["width"]) < 0.16 {
				t.Errorf("at the skull's equator the hair should be wider than the skull: %s", r.text)
			}
		}},
		{tool: "blender_hair_strands", args: map[string]any{"name": "Bad", "length": 0.3,
			"skull": map[string]any{"center": []float64{20, 0, 1.5}, "radii": []float64{0.08, 0.1, 0.09}}, "front_z": 3, "side_z": 3, "back_z": 3}, wantErr: "no roots"},
		// Shorter face-framing strands and a partial part cover go through
		// the schema; a share over 1 is refused.
		{tool: "blender_hair_strands", args: map[string]any{"name": "Groom2", "count": 60, "segments": 8, "length": 0.3, "front_length": 0.1, "side_length": 0.2,
			"skull":   map[string]any{"center": []float64{20, 0, 1.5}, "radii": []float64{0.08, 0.1, 0.09}},
			"front_z": 1.55, "side_z": 1.49, "back_z": 1.45, "part_cover": 0.008, "part_cover_fraction": 0.3}, check: func(t *testing.T, r result) {
			if num(r.json["strands"]) != 60 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_hair_strands", args: map[string]any{"name": "Bad", "length": 0.3, "part_cover": 0.008, "part_cover_fraction": 1.5,
			"skull": map[string]any{"center": []float64{20, 0, 1.5}, "radii": []float64{0.08, 0.1, 0.09}}, "front_z": 1.55, "side_z": 1.49, "back_z": 1.45}, wantErr: "part_cover_fraction"},
		{tool: "blender_delete_object", args: map[string]any{"name": "Groom2"}},
		{tool: "blender_delete_object", args: map[string]any{"name": "Groom"}},
		// blender_hair_rig: two grooms (base and top) bone-parented to a
		// two-bone armature's head share 6 chains of 3 bones.
		{tool: "blender_create_armature", args: map[string]any{"name": "HairArm", "location": []float64{40, 0, 0}, "bones": []map[string]any{
			{"name": "neck", "head": []float64{0, 0, 1.2}, "tail": []float64{0, 0, 1.4}},
			{"name": "head", "head": []float64{0, 0, 1.4}, "tail": []float64{0, 0, 1.7}, "parent": "neck", "connected": true},
		}}},
		{tool: "blender_create_object", args: map[string]any{"type": "UV_SPHERE", "name": "HairSkull", "size": 0.1, "location": []float64{40, 0, 1.5}}},
		{tool: "blender_hair_strands", args: map[string]any{"name": "HairRigGroom", "count": 60, "segments": 8, "length": 0.3,
			"skull":   map[string]any{"center": []float64{40, 0, 1.5}, "radii": []float64{0.1, 0.1, 0.1}},
			"front_z": 1.55, "side_z": 1.49, "back_z": 1.45, "seed": 3}},
		{tool: "blender_hair_strands", args: map[string]any{"name": "HairRigTop", "count": 30, "segments": 8, "length": 0.25,
			"skull":   map[string]any{"center": []float64{40, 0, 1.5}, "radii": []float64{0.102, 0.102, 0.102}},
			"front_z": 1.56, "side_z": 1.52, "back_z": 1.5, "seed": 5}},
		{tool: "blender_set_parent", args: map[string]any{"child": "HairRigGroom", "parent": "HairArm", "bone": "head"}},
		{tool: "blender_set_parent", args: map[string]any{"child": "HairRigTop", "parent": "HairArm", "bone": "head"}},
		{tool: "blender_execute_python", args: map[string]any{"code": `_result = [list(o.matrix_world @ v.co) for o in (bpy.data.objects["HairRigGroom"], bpy.data.objects["HairRigTop"]) for v in o.data.vertices]`}, check: func(t *testing.T, r result) {
			res, _ := r.json["result"].([]any)
			for _, p := range res {
				hairRest = append(hairRest, vec(p))
			}
			if len(hairRest) != 90*16 {
				t.Fatalf("%d vertices", len(hairRest))
			}
		}},
		{tool: "blender_hair_rig", args: map[string]any{"mesh": "HairRigGroom", "armature": "HairArm", "parent_bone": "nope"}, wantErr: "no bone"},
		{tool: "blender_hair_rig", args: map[string]any{"mesh": "HairSkull", "armature": "HairArm"}, wantErr: "hair_root_tip"},
		{tool: "blender_hair_rig", args: map[string]any{"mesh": []string{"HairRigGroom", "HairRigTop"}, "armature": "HairArm", "chains": 6, "bones_per_chain": 3}, check: func(t *testing.T, r result) {
			chains, _ := r.json["chains"].([]any)
			if len(chains) != 6 || num(r.json["bones"]) != 18 || num(r.json["strands"]) != 90 || num(r.json["vertices"]) != 1440 {
				t.Fatalf("got %.400s", r.text)
			}
			for i, c := range chains {
				names := toStrings(c)
				for j, n := range names {
					if want := fmt.Sprintf("hair_%d_%d", i, j); n != want || len(names) != 3 {
						t.Errorf("chain %d: %v", i, names)
					}
				}
			}
		}},
		{tool: "blender_hair_rig", args: map[string]any{"mesh": "HairRigGroom", "armature": "HairArm"}, wantErr: "already has an Armature modifier"},
		// Hierarchy: segment 0 hangs (unconnected) from head, each next
		// segment is parented and connected to the one before.
		{tool: "blender_execute_python", args: map[string]any{"code": `a = bpy.data.objects["HairArm"].data
_result = [[b.name, b.parent.name if b.parent else "", b.use_connect, list(b.head_local)] for b in a.bones if b.name.startswith("hair_")]`}, check: func(t *testing.T, r result) {
			res, _ := r.json["result"].([]any)
			if len(res) != 18 {
				t.Fatalf("%d hair bones: %.300s", len(res), r.text)
			}
			for _, b := range res {
				f := b.([]any)
				name, parent, conn := f[0].(string), f[1].(string), f[2].(bool)
				var c, j int
				fmt.Sscanf(name, "hair_%d_%d", &c, &j)
				want := "head"
				if j > 0 {
					want = fmt.Sprintf("hair_%d_%d", c, j-1)
				}
				if parent != want || conn != (j > 0) {
					t.Errorf("%s: parent %q connected %v, want %q %v", name, parent, conn, want, j > 0)
				}
				if j == 0 {
					hairRoots[name] = vec(f[3])
				}
			}
		}},
		// At rest the skinned hair is exactly where it was, it is now the
		// armature's child, and every vertex's weights sum to 1 over at
		// most 4 groups (the weights come back rounded to 6 digits), roots on
		// head only.
		{tool: "blender_execute_python", args: map[string]any{"code": `obs = (bpy.data.objects["HairRigGroom"], bpy.data.objects["HairRigTop"])
dg = bpy.context.evaluated_depsgraph_get()
_result = {"pos": [], "groups": [], "parent": [o.parent.name for o in obs], "parent_type": [o.parent_type for o in obs], "mods": [m.type for o in obs for m in o.modifiers]}
for o in obs:
    e = o.evaluated_get(dg)
    names = {g.index: g.name for g in o.vertex_groups}
    _result["pos"] += [list(e.matrix_world @ v.co) for v in e.data.vertices]
    _result["groups"] += [[[names[g.group], g.weight] for g in v.groups] for v in o.data.vertices]`}, check: func(t *testing.T, r result) {
			pos, groups := hairMoves(t, r)
			res := r.json["result"].(map[string]any)
			if p := toStrings(res["parent"]); len(p) != 2 || p[0] != "HairArm" || p[1] != "HairArm" || !slices.Equal(toStrings(res["parent_type"]), []string{"OBJECT", "OBJECT"}) || !slices.Equal(toStrings(res["mods"]), []string{"ARMATURE", "ARMATURE"}) {
				t.Errorf("parent %v %v, modifiers %v", res["parent"], res["parent_type"], res["mods"])
			}
			worst := 0.0
			for i, p := range pos {
				for k := range 3 {
					worst = math.Max(worst, math.Abs(p[k]-hairRest[i][k]))
				}
				sum := 0.0
				for _, w := range groups[i] {
					sum += w
				}
				if math.Abs(sum-1) > 1e-5 || len(groups[i]) > 4 || len(groups[i]) == 0 {
					t.Fatalf("vertex %d weights %v", i, groups[i])
				}
				if i%16 < 2 && (len(groups[i]) != 1 || groups[i]["head"] != 1) {
					t.Errorf("root vertex %d weights %v, want all head", i, groups[i])
				}
			}
			if worst > 1e-5 {
				t.Errorf("rest pose moved the hair by up to %.2g m", worst)
			}
			t.Logf("rest pose: hair within %.2g m of the original", worst)
		}},
		// Swinging chain 0's root segment 30° swings its strands' tips a
		// long way, leaves every root in place, and barely touches the
		// strands of the chain furthest from it.
		{tool: "blender_pose_bone", args: map[string]any{"armature": "HairArm", "bone": "hair_0_0", "rotation": []float64{30, 0, 0}}},
		{tool: "blender_execute_python", args: map[string]any{"code": `dg = bpy.context.evaluated_depsgraph_get()
_result = {"pos": [], "groups": []}
for o in (bpy.data.objects["HairRigGroom"], bpy.data.objects["HairRigTop"]):
    e = o.evaluated_get(dg)
    names = {g.index: g.name for g in o.vertex_groups}
    _result["pos"] += [list(e.matrix_world @ v.co) for v in e.data.vertices]
    _result["groups"] += [[[names[g.group], g.weight] for g in v.groups] for v in o.data.vertices]`}, check: func(t *testing.T, r result) {
			pos, groups := hairMoves(t, r)
			far, fd := "", -1.0
			for n, h := range hairRoots {
				if d := math.Hypot(math.Hypot(h[0]-hairRoots["hair_0_0"][0], h[1]-hairRoots["hair_0_0"][1]), h[2]-hairRoots["hair_0_0"][2]); d > fd {
					far, fd = n, d
				}
			}
			farChain := strings.TrimSuffix(far, "_0")
			// each strand's dominant chain at its tip
			dominant := func(g map[string]float64) string {
				best, bw := "", 0.0
				per := map[string]float64{}
				for n, w := range g {
					if i := strings.LastIndex(n, "_"); strings.HasPrefix(n, "hair_") && i > 0 {
						per[n[:i]] += w
					}
				}
				for c, w := range per {
					if w > bw {
						best, bw = c, w
					}
				}
				return best
			}
			move := func(i int) float64 {
				return math.Hypot(math.Hypot(pos[i][0]-hairRest[i][0], pos[i][1]-hairRest[i][1]), pos[i][2]-hairRest[i][2])
			}
			var own, farMoves []float64
			for s := 0; s < 90; s++ {
				root, tip := s*16, s*16+15
				if m := move(root); m > 1e-5 {
					t.Errorf("strand %d root moved %.2g m", s, m)
				}
				switch dominant(groups[tip]) {
				case "hair_0":
					own = append(own, move(tip))
				case farChain:
					farMoves = append(farMoves, move(tip))
				}
			}
			if len(own) == 0 || len(farMoves) == 0 {
				t.Fatalf("no strands on chain 0 (%d) or on the far chain %s (%d)", len(own), farChain, len(farMoves))
			}
			for _, m := range own {
				if m < 0.04 {
					t.Errorf("a chain-0 strand tip moved only %.3f m", m)
				}
			}
			for _, m := range farMoves {
				if m > 0.005 {
					t.Errorf("a %s strand tip moved %.3f m", farChain, m)
				}
			}
			t.Logf("chain 0 tips moved %.3f..%.3f m; far chain %s tips at most %.4f m", slices.Min(own), slices.Max(own), farChain, slices.Max(farMoves))
		}},
		// replace: rerig 6 chains of 3 as 6 chains of 5. Bystanders that
		// must survive: a bone of another prefix (hairline_0_0), a bone
		// sharing the prefix outside the naming contract (hair_extra, keyed),
		// and a vertex group of the user's (keep_me).
		{tool: "blender_execute_python", args: map[string]any{"code": `a = bpy.data.objects["HairArm"]
bpy.context.view_layer.objects.active = a
bpy.ops.object.mode_set(mode="EDIT")
for n in ("hairline_0_0", "hair_extra"):
    b = a.data.edit_bones.new(n)
    b.head, b.tail = (0, 0.1, 1.7), (0, 0.1, 1.8)
    b.parent = a.data.edit_bones["head"]
bpy.ops.object.mode_set(mode="OBJECT")
bpy.data.objects["HairRigGroom"].vertex_groups.new(name="keep_me")`}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "HairArm", "bone": "hair_0_0", "rotation": []float64{0, 0, 0}}},
		{tool: "blender_animate", args: map[string]any{"object": "HairArm", "bone": "hair_0_1", "keyframes": []map[string]any{
			{"frame": 1, "value": []float64{0, 0, 0}}, {"frame": 10, "value": []float64{20, 0, 0}}}}},
		{tool: "blender_animate", args: map[string]any{"object": "HairArm", "bone": "hair_2_2", "keyframes": []map[string]any{
			{"frame": 1, "value": []float64{0, 0, 0}}, {"frame": 10, "value": []float64{0, 15, 0}}}}},
		{tool: "blender_animate", args: map[string]any{"object": "HairArm", "bone": "hair_extra", "keyframes": []map[string]any{
			{"frame": 1, "value": []float64{0, 0, 0}}, {"frame": 10, "value": []float64{5, 0, 0}}}}},
		{tool: "blender_set_frame", args: map[string]any{"current": 1}},
		{tool: "blender_hair_rig", args: map[string]any{"mesh": []string{"HairRigGroom", "HairRigTop"}, "armature": "HairArm", "chains": 6, "bones_per_chain": 5, "replace": true, "max_blend_distance": 0.5}, check: func(t *testing.T, r result) {
			if num(r.json["max_blend_distance"]) != 0.5 {
				t.Errorf("max_blend_distance not reported: %.300s", r.text)
			}
			chains, _ := r.json["chains"].([]any)
			if len(chains) != 6 || num(r.json["bones"]) != 30 {
				t.Fatalf("got %.400s", r.text)
			}
			for i, c := range chains {
				names := toStrings(c)
				for j, n := range names {
					if want := fmt.Sprintf("hair_%d_%d", i, j); n != want || len(names) != 5 {
						t.Errorf("chain %d: %v", i, names)
					}
				}
			}
			rm, _ := r.json["removed"].(map[string]any)
			if rm == nil || len(toStrings(rm["bones"])) != 18 || num(rm["vertex_groups"]) != 2*18 || num(rm["armature_modifiers"]) != 2 || num(rm["fcurves"]) != 6 {
				t.Errorf("removed: want 18 bones, 36 vertex groups, 2 modifiers, 6 F-curves (2 bones x XYZ): %s", r.text)
			}
		}},
		{tool: "blender_execute_python", args: map[string]any{"code": `a = bpy.data.objects["HairArm"]
act = a.animation_data.action
cb = act.layers[0].strips[0].channelbag(a.animation_data.action_slot) if act.is_action_layered else act
obs = (bpy.data.objects["HairRigGroom"], bpy.data.objects["HairRigTop"])
dg = bpy.context.evaluated_depsgraph_get()
_result = {"bones": sorted(b.name for b in a.data.bones), "fcurves": sorted({f.data_path for f in cb.fcurves}),
    "groups": [sorted(g.name for g in o.vertex_groups) for o in obs], "mods": [[m.type for m in o.modifiers] for o in obs], "pos": []}
for o in obs:
    e = o.evaluated_get(dg)
    _result["pos"] += [list(e.matrix_world @ v.co) for v in e.data.vertices]`}, check: func(t *testing.T, r result) {
			res := r.json["result"].(map[string]any)
			var want []string
			for c := range 6 {
				for j := range 5 {
					want = append(want, fmt.Sprintf("hair_%d_%d", c, j))
				}
			}
			bones := toStrings(res["bones"])
			for _, n := range append([]string{"head", "neck", "hairline_0_0", "hair_extra"}, want...) {
				if !slices.Contains(bones, n) {
					t.Errorf("bone %s missing: %v", n, bones)
				}
			}
			if len(bones) != 4+30 {
				t.Errorf("stale bones: %v", bones)
			}
			if fc := toStrings(res["fcurves"]); !slices.Equal(fc, []string{`pose.bones["hair_extra"].rotation_euler`}) {
				t.Errorf("F-curves after replace %v, want only hair_extra's", fc)
			}
			gs, _ := res["groups"].([]any)
			for i, g := range gs {
				names := toStrings(g)
				wantG := append([]string{"head"}, want...)
				if i == 0 {
					wantG = append(wantG, "keep_me")
				}
				slices.Sort(wantG)
				if !slices.Equal(names, wantG) {
					t.Errorf("mesh %d vertex groups %v, want %v", i, names, wantG)
				}
			}
			if m := fmt.Sprint(res["mods"]); m != "[[ARMATURE] [ARMATURE]]" {
				t.Errorf("modifiers %s, want one Armature each", m)
			}
			pos, _ := res["pos"].([]any)
			worst := 0.0
			for i, p := range pos {
				v := vec(p)
				for k := range 3 {
					worst = math.Max(worst, math.Abs(v[k]-hairRest[i][k]))
				}
			}
			if len(pos) != len(hairRest) || worst > 1e-5 {
				t.Errorf("after replace the rest hair moved by up to %.2g m (%d vertices)", worst, len(pos))
			}
			t.Logf("after replace: rest hair within %.2g m of the original", worst)
		}},
		// the new chains drive the hair: posing the new root bone of chain 0 moves some of it
		{tool: "blender_pose_bone", args: map[string]any{"armature": "HairArm", "bone": "hair_0_0", "rotation": []float64{30, 0, 0}}},
		{tool: "blender_execute_python", args: map[string]any{"code": `dg = bpy.context.evaluated_depsgraph_get()
_result = []
for o in (bpy.data.objects["HairRigGroom"], bpy.data.objects["HairRigTop"]):
    e = o.evaluated_get(dg)
    _result += [list(e.matrix_world @ v.co) for v in e.data.vertices]`}, check: func(t *testing.T, r result) {
			pos, _ := r.json["result"].([]any)
			most := 0.0
			for i, p := range pos {
				v := vec(p)
				most = math.Max(most, math.Hypot(math.Hypot(v[0]-hairRest[i][0], v[1]-hairRest[i][1]), v[2]-hairRest[i][2]))
			}
			if most < 0.01 {
				t.Errorf("posing the new hair_0_0 moved the hair by at most %.3g m: the new weights do not drive it", most)
			}
		}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "HairArm", "bone": "hair_0_0", "rotation": []float64{0, 0, 0}}},
		{tool: "blender_hair_rig", args: map[string]any{"mesh": "HairRigGroom", "armature": "HairArm", "chains": 2, "max_blend_distance": -1, "replace": true}, wantErr: "max_blend_distance"},
		{tool: "blender_delete_object", args: map[string]any{"name": "HairRigGroom"}},
		{tool: "blender_delete_object", args: map[string]any{"name": "HairRigTop"}},
		{tool: "blender_delete_object", args: map[string]any{"name": "HairSkull"}},
		{tool: "blender_delete_object", args: map[string]any{"name": "HairArm"}},
		// Soft deform works in world space through the object's transform:
		// a ball scaled 2x and moved to x 30 gets its front (-Y) pushed out
		// 5 cm, mirrored ears pulled out sideways, and nothing else moves.
		{tool: "blender_create_object", args: map[string]any{"type": "UV_SPHERE", "name": "SoftBall", "size": 0.05, "location": []float64{30, 0, 1}, "scale": []float64{2, 2, 2}}},
		{tool: "blender_soft_deform", args: map[string]any{"object": "SoftBall", "ops": []map[string]any{
			{"center": []float64{30, -0.1, 1}, "radius": 0.06, "offset": []float64{0, -0.05, 0}},
			{"center": []float64{30.1, 0, 1}, "radius": 0.04, "offset": []float64{0.02, 0, 0}, "mirror_x": false},
		}}, check: func(t *testing.T, r result) {
			if num(r.json["moved"]) == 0 || math.Abs(num(r.json["largest_move"])-0.05) > 0.002 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_measure", args: map[string]any{"objects": []string{"SoftBall"}, "base": true}, check: func(t *testing.T, r result) {
			mn, mx := vec(r.json["min"]), vec(r.json["max"])
			if math.Abs(mn[1]+0.15) > 0.003 || math.Abs(mx[0]-30.12) > 0.003 || math.Abs(mx[1]-0.1) > 0.002 || math.Abs(mx[2]-1.1) > 0.002 {
				t.Errorf("deformed ball bounds %v..%v, want front at y -0.15, side at x 30.12, back and top untouched", mn, mx)
			}
		}},
		{tool: "blender_soft_deform", args: map[string]any{"object": "SoftBall", "ops": []map[string]any{{"center": []float64{30, 0, 1}, "radius": 0}}}, wantErr: "must be positive"},
		{tool: "blender_soft_deform", args: map[string]any{"object": "SoftBall", "ops": []map[string]any{{"center": []float64{30, 0, 1}, "radius": 1, "falloff": "BOUNCY"}}}, wantErr: "want SMOOTH"},
		// A shape key made with a soft offset on the already-deformed ball:
		// the edit goes into the key, not Basis, and it can be listed.
		{tool: "blender_shape_key", args: map[string]any{"op": "create", "object": "SoftBall", "name": "Blink", "ops": []map[string]any{
			{"center": []float64{30, 0, 1.1}, "radius": 0.05, "offset": []float64{0, 0, -0.004}},
		}}, check: func(t *testing.T, r result) {
			if num(r.json["moved"]) == 0 || r.json["basis_created"] != true {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_shape_key", args: map[string]any{"op": "list", "object": "SoftBall"}, check: func(t *testing.T, r result) {
			if ks, _ := r.json["keys"].([]any); len(ks) != 2 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_shape_key", args: map[string]any{"op": "set", "object": "SoftBall", "name": "Wink", "value": 1}, wantErr: "no shape key"},
		{tool: "blender_delete_object", args: map[string]any{"name": "SoftBall"}},
		{tool: "blender_mesh_check", args: map[string]any{"object": "Torso"}, check: func(t *testing.T, r result) {
			if r.json["clean"] != true || num(r.json["inward_faces"]) != 0 {
				t.Errorf("a capped loft should be a clean closed solid facing out: %s", r.text)
			}
		}},
		{tool: "blender_loft", args: map[string]any{"name": "Sheet", "open": true, "rings": []map[string]any{{"center": []float64{0, 0, 0}}}}, wantErr: "at least 2 rings"},
		{tool: "blender_delete_object", args: map[string]any{"name": "Torso"}},

		// Checks: a cube built inside out with a seam (a duplicated
		// corner) and a stray vertex, checked, repaired, checked again.
		{tool: "blender_create_mesh", args: map[string]any{
			"name": "Broken", "location": []float64{-10, 0, 0},
			// Vertex 8 duplicates vertex 0 (a seam); vertex 9 is loose.
			"vertices": [][]float64{{0, 0, 0}, {1, 0, 0}, {1, 1, 0}, {0, 1, 0}, {0, 0, 1}, {1, 0, 1}, {1, 1, 1}, {0, 1, 1}, {0, 0, 0}, {5, 5, 5}},
			// Wound clockwise from outside, so every normal points in.
			"faces": [][]int{{8, 1, 2, 3}, {4, 7, 6, 5}, {0, 4, 5, 1}, {1, 5, 6, 2}, {2, 6, 7, 3}, {3, 7, 4, 0}},
		}},
		{tool: "blender_mesh_check", args: map[string]any{"object": "Broken"}, check: func(t *testing.T, r result) {
			if r.json["clean"] != false || num(r.json["duplicate_vertices"]) != 1 || num(r.json["loose_vertices"]) < 1 {
				t.Errorf("want a duplicate and a loose vertex, got %s", r.text)
			}
			if !strings.Contains(r.text, "flipped") {
				t.Errorf("want flipped normals reported, got %v", r.json["problems"])
			}
		}},
		{tool: "blender_mesh_repair", args: map[string]any{"object": "Broken"}, check: func(t *testing.T, r result) {
			after, _ := r.json["after"].(map[string]any)
			if after["clean"] != true || num(after["vertices"]) != 8 || num(after["non_manifold_vertices"]) != 0 {
				t.Errorf("want a clean, closed 8-vertex cube after repair, got %v", after)
			}
		}},
		{tool: "blender_mesh_repair", args: map[string]any{"object": "Broken", "steps": []string{"POLISH"}}, wantErr: "want MERGE"},
		// A clean cube must check clean however it is hidden. A hidden
		// object's edit-mode select operators see nothing, and the count
		// then read whatever selection the mesh already had.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "HiddenEye", "location": []float64{-12, 0, 0}}},
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "HiddenViewport", "location": []float64{-14, 0, 0}}},
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "HiddenCollection", "location": []float64{-16, 0, 0}, "collection": "Stash"}},
		{tool: "blender_set_visibility", args: map[string]any{"name": "HiddenEye", "hidden": true}},
		{tool: "blender_set_visibility", args: map[string]any{"name": "HiddenViewport", "hide_viewport": true}},
		{tool: "blender_set", args: map[string]any{"path": `bpy.context.view_layer.layer_collection.children["Stash"]`, "values": map[string]any{"exclude": true}}},
		{tool: "blender_mesh_check", args: map[string]any{"object": "HiddenEye"}, check: func(t *testing.T, r result) {
			if r.json["clean"] != true {
				t.Errorf("hidden (eye) clean cube reported defects: %v", r.json["problems"])
			}
		}},
		{tool: "blender_mesh_check", args: map[string]any{"object": "HiddenViewport"}, check: func(t *testing.T, r result) {
			if r.json["clean"] != true {
				t.Errorf("hidden (viewport) clean cube reported defects: %v", r.json["problems"])
			}
		}},
		{tool: "blender_mesh_check", args: map[string]any{"object": "HiddenCollection"}, check: func(t *testing.T, r result) {
			if r.json["clean"] != true {
				t.Errorf("cube in an excluded collection reported defects: %v", r.json["problems"])
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "HiddenEye"}, check: func(t *testing.T, r result) {
			// Checking must not unhide it.
			if r.json["visible"] != false {
				t.Errorf("mesh_check left HiddenEye visible")
			}
		}},
		// Repair unhides for the edit and hides it again; an edit-mode tool
		// on a hidden object is refused rather than acting on stale data.
		{tool: "blender_mesh_repair", args: map[string]any{"object": "HiddenEye"}, check: func(t *testing.T, r result) {
			after, _ := r.json["after"].(map[string]any)
			if after["clean"] != true || num(after["vertices"]) != 8 {
				t.Errorf("repairing a hidden clean cube changed it: %v", after)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "HiddenEye"}, check: func(t *testing.T, r result) {
			if r.json["visible"] != false {
				t.Errorf("mesh_repair did not hide HiddenEye again")
			}
		}},
		{tool: "blender_edit_mesh", args: map[string]any{"object": "HiddenEye", "operations": []map[string]any{{"operator": "mesh.delete", "kwargs": map[string]any{"type": "FACE"}}}}, wantErr: `'HiddenEye' is hidden, and bpy.ops.mesh.select_all needs it visible. Unhide it first: blender_set_visibility {"name": "HiddenEye", "hidden": false, "hide_viewport": false}`},
		{tool: "blender_mesh_repair", args: map[string]any{"object": "HiddenCollection"}, wantErr: `collection "Stash", excluded from the view layer (the unticked checkbox in the Outliner), so it cannot be edited. To include it: blender_set {"path": "bpy.context.view_layer.layer_collection.children[\"Stash\"]", "values": {"exclude": false}}`},
		// Hidden (the eye) is a different switch from excluded, inherited
		// from a parent collection.
		{tool: "blender_create_collection", args: map[string]any{"name": "Veil"}},
		{tool: "blender_create_collection", args: map[string]any{"name": "VeilInner", "parent": "Veil"}},
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "Veiled", "location": []float64{-18, 0, 0}, "collection": "VeilInner"}},
		{tool: "blender_set", args: map[string]any{"path": `bpy.context.view_layer.layer_collection.children["Veil"]`, "values": map[string]any{"hide_viewport": true}}},
		{tool: "blender_mesh_repair", args: map[string]any{"object": "Veiled"}, wantErr: `collection "VeilInner" (inside "Veil"), hidden in the viewport (the eye or screen icon in the Outliner), so it cannot be edited. To show it: blender_set {"path": "bpy.context.view_layer.layer_collection.children[\"Veil\"]", "values": {"hide_viewport": false}}`},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Veiled"}, check: func(t *testing.T, r result) {
			if r.json["visible"] != false {
				t.Errorf("the refused repair left Veiled unhidden: %s", r.text)
			}
		}},
		// edit_mesh is refused in the shim. It used to say "unhide it with
		// blender_set_visibility", which does nothing when a collection is
		// what hides it. Now it names the collection call, and that call works.
		{tool: "blender_edit_mesh", args: map[string]any{"object": "Veiled", "operations": []map[string]any{{"operator": "mesh.normals_make_consistent"}}},
			wantErr: `A collection it is in hides it. To show it: blender_set {"path": "bpy.context.view_layer.layer_collection.children[\"Veil\"]", "values": {"hide_viewport": false}}`},
		{tool: "blender_set", args: map[string]any{"path": `bpy.context.view_layer.layer_collection.children["Veil"]`, "values": map[string]any{"hide_viewport": false}}},
		{tool: "blender_edit_mesh", args: map[string]any{"object": "Veiled", "operations": []map[string]any{{"operator": "mesh.normals_make_consistent"}}}},
		{tool: "blender_mesh_check", args: map[string]any{"object": "HiddenEye"}, check: func(t *testing.T, r result) {
			if r.json["clean"] != true || num(r.json["vertices"]) != 8 {
				t.Errorf("the refused delete changed the mesh: %s", r.text)
			}
		}},
		{tool: "blender_check_game_ready", args: map[string]any{"objects": []string{"Broken", "Crate"}, "triangle_limit": 10}, check: func(t *testing.T, r result) {
			objs, _ := r.json["objects"].([]any)
			if len(objs) != 2 {
				t.Fatalf("got %s", r.text)
			}
			broken := objs[0].(map[string]any)
			// 12 triangles over a budget of 10; no UVs; no material.
			probs := strings.Join(toStrings(broken["problems"]), " | ")
			for _, want := range []string{"over the 10 budget", "no UV map", "no material"} {
				if !strings.Contains(probs, want) {
					t.Errorf("Broken: want %q in %s", want, probs)
				}
			}
			crate := objs[1].(map[string]any)
			if !strings.Contains(strings.Join(toStrings(crate["problems"]), " "), "budget") {
				t.Errorf("Crate: want over budget, got %v", crate["problems"])
			}
		}},

		// Text
		{tool: "blender_create_text", args: map[string]any{"text": "KLAUDIA", "name": "Sign", "location": []float64{0, 5, 2}, "rotation": []float64{90, 0, 0}, "size": 1.2, "extrude": 0.08, "bevel": 0.01}, check: func(t *testing.T, r result) {
			if r.json["type"] != "FONT" || vec(r.json["dimensions"])[0] < 3 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_create_text", args: map[string]any{"text": "MESH", "name": "SignMesh", "location": []float64{0, 8, 2}, "to_mesh": true}, check: func(t *testing.T, r result) {
			if r.json["type"] != "MESH" || num(r.json["vertex_count"]) == 0 {
				t.Errorf("got %s", r.text)
			}
		}},

		// Animation and rigging
		{tool: "blender_animate", args: map[string]any{"object": "Ball", "data_path": "location", "interpolation": "LINEAR", "keyframes": []map[string]any{
			{"frame": 1, "value": []float64{3, 0, 1}}, {"frame": 24, "value": []float64{3, 0, 3}},
		}}},
		{tool: "blender_set_keyframe", args: map[string]any{"object": "Crate", "frame": 10, "data_path": "rotation_euler", "value": []float64{0, 0, 1}}},
		{tool: "blender_list_actions", check: func(t *testing.T, r result) {
			if len(r.list) < 2 {
				t.Errorf("want two actions, got %s", r.text)
			}
		}},
		{tool: "blender_set_frame", args: map[string]any{"current": 24}, check: func(t *testing.T, r result) {
			if r.json["frame_current"] != 24.0 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["Ball"]`, "props": []string{"location"}}, check: func(t *testing.T, r result) {
			if loc := vec(r.json["location"]); !near(loc[2], 3) {
				t.Errorf("at frame 24 the ball should be at z 3: %v", loc)
			}
		}},
		{tool: "blender_create_armature", args: map[string]any{"name": "Rig", "bones": []map[string]any{
			{"name": "root", "head": []float64{0, 0, 0}, "tail": []float64{0, 0, 1}},
			{"name": "spine", "head": []float64{0, 0, 1}, "tail": []float64{0, 0, 2}, "parent": "root", "connected": true},
		}}, check: func(t *testing.T, r result) {
			if !strings.Contains(r.text, `"name":"spine","parent":"root"`) {
				t.Errorf("got %v", r.json["bones"])
			}
		}},
		{tool: "blender_add_bones", args: map[string]any{"armature": "Rig", "bones": []map[string]any{
			{"name": "head", "head": []float64{0, 0, 2}, "tail": []float64{0, 0, 2.5}, "parent": "spine"},
		}}, check: func(t *testing.T, r result) {
			if bones, _ := r.json["bones"].([]any); len(bones) != 3 {
				t.Errorf("want 3 bones, got %v", r.json["bones"])
			}
		}},

		// Mechanical rig: a chest whose lid hinges at its back edge.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "Chest", "location": []float64{12, 0, 0.5}, "size": 1}},
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "ChestLid", "location": []float64{12, 0, 1.1}, "size": 1, "scale": []float64{1, 1, 0.2}}},
		{tool: "blender_rig_mechanical", args: map[string]any{"name": "ChestRig", "parts": []map[string]any{
			{"object": "Chest", "pivot": "BASE"},
			{"object": "ChestLid", "pivot": "BACK", "axis": "X", "parent": "Chest"},
		}}, check: func(t *testing.T, r result) {
			if r.json["armature"] != "ChestRig" || !strings.Contains(r.text, `"bone":"ChestLid"`) {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "ChestLid"}, check: func(t *testing.T, r result) {
			// Rigging must not move anything.
			if loc := vec(r.json["world_location"]); !near(loc[0], 12) || !near(loc[2], 1.1) || r.json["parent"] != "ChestRig" {
				t.Errorf("rigging moved the lid or did not parent it: %s", r.text)
			}
		}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "ChestRig", "bone": "ChestLid", "spin": -70, "frame": 1}, check: func(t *testing.T, r result) {
			if rot := vec(r.json["rotation_degrees"]); !near(rot[1], -70) {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "ChestLid"}, check: func(t *testing.T, r result) {
			// Swung 70° about the back edge, its centre is well off 1.1.
			if loc := vec(r.json["world_location"]); math.Abs(loc[2]-1.1) < 0.3 {
				t.Errorf("lid did not swing about its hinge: %v", loc)
			}
		}},
		{tool: "blender_rig_mechanical", args: map[string]any{"parts": []map[string]any{{"object": "Chest", "parent": "Nope"}}}, wantErr: "not one of the parts"},

		// Skinning: a two-bone limb, auto-weighted, then bent.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "Limb", "location": []float64{15, 0, 2}, "size": 1, "scale": []float64{0.3, 0.3, 4}}},
		{tool: "blender_apply_transform", args: map[string]any{"name": "Limb"}},
		{tool: "blender_edit_mesh", args: map[string]any{"object": "Limb", "operations": []map[string]any{{"operator": "mesh.subdivide", "kwargs": map[string]any{"number_cuts": 8}}}}},
		{tool: "blender_create_armature", args: map[string]any{"name": "LimbRig", "location": []float64{15, 0, 0}, "bones": []map[string]any{
			{"name": "upper", "head": []float64{0, 0, 0}, "tail": []float64{0, 0, 2}},
			{"name": "lower", "head": []float64{0, 0, 2}, "tail": []float64{0, 0, 4}, "parent": "upper", "connected": true},
		}}},
		{tool: "blender_auto_skin", args: map[string]any{"mesh": "Limb", "armature": "LimbRig"}, check: func(t *testing.T, r result) {
			if num(r.json["unweighted"]) != 0 || r.json["armature"] != "LimbRig" || num(r.json["max_influences"]) > 4 {
				t.Errorf("got %s", r.text)
			}
			if g := toStrings(r.json["groups"]); len(g) != 2 {
				t.Errorf("groups = %v, want upper and lower", g)
			}
		}},
		// blender_fit_colliders: one rest-pose ellipsoid per limb bone,
		// centred near its midpoint (x 15, z 1 and 3).
		{tool: "blender_fit_colliders", args: map[string]any{"mesh": "Limb", "armature": "LimbRig"}, check: func(t *testing.T, r result) {
			cs, _ := r.json["colliders"].([]any)
			if len(cs) != 2 {
				t.Fatalf("want two colliders: %s", r.text)
			}
			for i, z := range []float64{1, 3} {
				c, _ := cs[i].(map[string]any)
				if ctr := vec(c["center"]); len(ctr) != 3 || math.Abs(ctr[0]-15) > 0.05 || math.Abs(ctr[2]-z) > 0.3 {
					t.Errorf("collider %d = %v, want centred near (15, 0, %g)", i, c, z)
				}
			}
		}},
		// A Subdivision modifier has no "object": tools that follow Armature
		// modifiers to their rig must not read it off every modifier
		// (paint_region failed here on the character's subdivided Head).
		// Viewport level 0 keeps the evaluated mesh as it was.
		{tool: "blender_add_modifier", args: map[string]any{"object": "Limb", "type": "SUBSURF", "name": "Subsurf", "settings": map[string]any{"levels": 0, "render_levels": 1}}},
		// blender_paint_region: a rest-pose mask around the limb's top.
		{tool: "blender_paint_region", args: map[string]any{"object": "Limb", "name": "LimbMask", "regions": []map[string]any{{"center": []float64{15, 0, 3.5}, "radius": 0.8}}}, check: func(t *testing.T, r result) {
			if num(r.json["painted"]) == 0 || num(r.json["painted"]) >= num(r.json["vertices"]) {
				t.Errorf("got %s", r.text)
			}
			if a, _ := r.json["rest_armatures"].([]any); len(a) != 1 {
				t.Errorf("want the limb's rig found through its Armature modifier: %s", r.text)
			}
		}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "LimbRig", "bone": "lower", "rotation": []float64{70, 0, 0}}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["Limb"]`, "props": []string{"=list(_o.evaluated_get(bpy.context.evaluated_depsgraph_get()).dimensions)"}}, check: func(t *testing.T, r result) {
			// Straight, it is 0.3 deep in Y; bent 70° at the elbow, the
			// forearm swings out well past that.
			for _, v := range r.json {
				if d := vec(v); len(d) == 3 && d[1] < 1 {
					t.Errorf("mesh did not bend with the bone: dimensions %v", d)
				}
			}
		}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "LimbRig", "bone": "lower", "reset": true}},
		// A rigid part (an eye, a prop in the hand) follows one bone: parked
		// at the limb's tip, it stays put at rest and swings with the bone.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "Tip", "location": []float64{15, 0, 4.2}, "size": 0.1}},
		{tool: "blender_set_parent", args: map[string]any{"child": "Tip", "parent": "LimbRig", "bone": "lower"}, check: func(t *testing.T, r result) {
			if r.json["bone"] != "lower" {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Tip"}, check: func(t *testing.T, r result) {
			if w := vec(r.json["world_location"]); r.json["parent_bone"] != "lower" || !near(w[0], 15) || !near(w[2], 4.2) {
				t.Errorf("want bone-parented and still at (15, 0, 4.2): %s", r.text)
			}
		}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "LimbRig", "bone": "lower", "rotation": []float64{90, 0, 0}}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Tip"}, check: func(t *testing.T, r result) {
			// The lower bone pivots at z 2; bent 90° the tip lies 2.2 out along ±Y.
			if w := vec(r.json["world_location"]); math.Abs(math.Abs(w[1])-2.2) > 0.01 || !near(w[2], 2) {
				t.Errorf("tip did not follow the bone: %v", w)
			}
		}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "LimbRig", "bone": "lower", "reset": true}},
		// Bone animation in degrees: a bone left in its default quaternion
		// mode (turned 90° about X first) is switched to Euler with that
		// turn kept, and a 0 -> 360 spin goes the long way round, through
		// 180 at the midpoint, where quaternion keys would not move at all.
		{tool: "blender_create_armature", args: map[string]any{"name": "SpinRig", "location": []float64{-15, 0, 0}, "bones": []map[string]any{
			{"name": "spin", "head": []float64{0, 0, 0}, "tail": []float64{0, 1, 0}},
		}}},
		{tool: "blender_set", args: map[string]any{"path": `bpy.data.objects["SpinRig"].pose.bones["spin"]`, "values": map[string]any{"rotation_quaternion": []float64{0.7071068, 0.7071068, 0, 0}}}},
		{tool: "blender_animate", args: map[string]any{"object": "SpinRig", "bone": "spin", "keyframes": []map[string]any{
			{"frame": 1, "value": []float64{0, 0, 0}}, {"frame": 21, "value": []float64{0, 360, 0}},
		}}, check: func(t *testing.T, r result) {
			ch, _ := r.json["rotation_mode_changed"].(map[string]any)
			if ch == nil || ch["from"] != "QUATERNION" || ch["to"] != "XYZ" || r.json["units"] != "degrees" || r.json["data_path"] != "rotation_euler" {
				t.Fatalf("want the quaternion bone switched to XYZ and degrees reported: %s", r.text)
			}
			if rot := vec(ch["rotation_at_switch"]); len(rot) != 3 || !near(rot[0], 90) || !near(rot[1], 0) || !near(rot[2], 0) {
				t.Errorf("the switch should keep the 90° turn about X, got %v", rot)
			}
		}},
		{tool: "blender_set_frame", args: map[string]any{"current": 11}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["SpinRig"].pose.bones["spin"]`, "props": []string{"rotation_mode", "=list(_o.matrix.col[0])", "=list(_o.matrix.col[2])"}}, check: func(t *testing.T, r result) {
			// Rest is identity; half a turn about the bone's Y axis sends
			// its X and Z axes to -X and -Z.
			x, z := vec(r.json["=list(_o.matrix.col[0])"]), vec(r.json["=list(_o.matrix.col[2])"])
			if r.json["rotation_mode"] != "XYZ" || len(x) != 4 || len(z) != 4 || !near(x[0], -1) || !near(z[2], -1) {
				t.Errorf("at the midpoint the bone should be half way round (x axis -1, z axis -1): %s", r.text)
			}
		}},
		{tool: "blender_set_frame", args: map[string]any{"current": 1}},
		// blender_spring_bake: a still, horizontal two-bone tail droops
		// under gravity during the preroll at stiffness 0 (any stiffness
		// above 0 rests on the frame_start groom, G34) and is keyed
		// drooping.
		{tool: "blender_create_armature", args: map[string]any{"name": "TailRig", "location": []float64{-15, 5, 3}, "bones": []map[string]any{
			{"name": "tail0", "head": []float64{0, 0, 0}, "tail": []float64{0.3, 0, 0}},
			{"name": "tail1", "head": []float64{0.3, 0, 0}, "tail": []float64{0.6, 0, 0}, "parent": "tail0", "connected": true},
		}}},
		{tool: "blender_spring_bake", args: map[string]any{"armature": "TailRig", "bones": []string{"tail0"}, "frame_start": 1, "frame_end": 3, "stiffness": 0}, check: func(t *testing.T, r result) {
			keyed, _ := r.json["bones_keyed"].([]any)
			chains, _ := r.json["chains"].([]any)
			if r.json["frames_baked"] != float64(3) || len(keyed) != 2 || len(chains) != 1 {
				t.Fatalf("want 3 frames of tail0 and tail1 keyed: %s", r.text)
			}
			if lag, _ := chains[0].(map[string]any)["max_tip_lag"].(float64); lag < 0.05 {
				t.Errorf("the tip should droop below the horizontal rest, lag %v: %s", lag, r.text)
			}
		}},
		{tool: "blender_spring_bake", args: map[string]any{"armature": "TailRig", "bones": []string{"nope"}}, wantErr: "has no bone"},
		{tool: "blender_spring_bake", args: map[string]any{"armature": "TailRig", "bones": []string{"tail0"}, "damping": 2}, wantErr: "want 0-1"},
		{tool: "blender_animate", args: map[string]any{"object": "Limb", "bone": "spin", "keyframes": []map[string]any{{"frame": 1, "value": []float64{0, 0, 0}}}}, wantErr: "is a MESH"},
		{tool: "blender_animate", args: map[string]any{"object": "SpinRig", "bone": "nope", "keyframes": []map[string]any{{"frame": 1, "value": []float64{0, 0, 0}}}}, wantErr: "nope"},
		{tool: "blender_animate", args: map[string]any{"object": "SpinRig", "bone": "spin", "keyframes": []map[string]any{{"frame": 1, "value": 3}}}, wantErr: "[x, y, z] in degrees"},
		// blender_unrig: a skinned limb bent 90° and a hat on the upper
		// bone keep their posed shape and place when the rig goes.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "UnLimb", "location": []float64{-20, 0, 2}, "size": 1, "scale": []float64{0.3, 0.3, 4}}},
		{tool: "blender_apply_transform", args: map[string]any{"name": "UnLimb"}},
		{tool: "blender_edit_mesh", args: map[string]any{"object": "UnLimb", "operations": []map[string]any{{"operator": "mesh.subdivide", "kwargs": map[string]any{"number_cuts": 8}}}}},
		{tool: "blender_create_armature", args: map[string]any{"name": "UnRig", "location": []float64{-20, 0, 0}, "bones": []map[string]any{
			{"name": "lo", "head": []float64{0, 0, 0}, "tail": []float64{0, 0, 2}},
			{"name": "hi", "head": []float64{0, 0, 2}, "tail": []float64{0, 0, 4}, "parent": "lo", "connected": true},
		}}},
		{tool: "blender_auto_skin", args: map[string]any{"mesh": "UnLimb", "armature": "UnRig"}},
		{tool: "blender_create_object", args: map[string]any{"type": "EMPTY", "name": "UnHat", "location": []float64{-20, 0, 4}}},
		{tool: "blender_set_parent", args: map[string]any{"child": "UnHat", "parent": "UnRig", "bone": "hi"}},
		{tool: "blender_create_object", args: map[string]any{"type": "EMPTY", "name": "UnWatch", "location": []float64{-20, -5, 0}}},
		{tool: "blender_add_constraint", args: map[string]any{"object": "UnWatch", "type": "DAMPED_TRACK", "target": "UnRig", "name": "Look"}},
		// Legacy armature-deform parenting (parent_type ARMATURE, no
		// modifier) on a thin box weighted to "hi", and an empty linked to
		// the rig only by drivers: one on the bone, one on the armature data.
		{tool: "blender_execute_python", args: map[string]any{"code": `rig = bpy.data.objects["UnRig"]
me = bpy.data.meshes.new("UnSkirt")
me.from_pydata([(x, y, z) for x in (-0.1, 0.1) for y in (-0.1, 0.1) for z in (2.5, 3.5)], [], [(0, 1, 3, 2), (4, 6, 7, 5), (0, 4, 5, 1), (2, 3, 7, 6), (0, 2, 6, 4), (1, 5, 7, 3)])
o = bpy.data.objects.new("UnSkirt", me)
bpy.context.scene.collection.objects.link(o)
o.location = (-20, 0, 0)
o.parent = rig
o.parent_type = "ARMATURE"
o.matrix_parent_inverse = rig.matrix_world.inverted()
o.vertex_groups.new(name="hi").add(range(8), 1.0, "REPLACE")
e = bpy.data.objects.new("UnDriven", None)
bpy.context.scene.collection.objects.link(e)
v = e.driver_add("location", 0).driver.variables.new()
v.name = "tip"
v.type = "TRANSFORMS"
v.targets[0].id = rig
v.targets[0].bone_target = "hi"
v = e.driver_add("location", 2).driver.variables.new()
v.name = "radius"
v.targets[0].id_type = "ARMATURE"
v.targets[0].id = rig.data
v.targets[0].data_path = 'bones["hi"].head_radius'
# A driver on something else, which remove_drivers must keep.
v = e.driver_add("location", 1).driver.variables.new()
v.name = "other"
v.targets[0].id = bpy.data.objects["UnWatch"]
v.targets[0].data_path = "location.x"`}},
		{tool: "blender_pose_bone", args: map[string]any{"armature": "UnRig", "bone": "hi", "rotation": []float64{90, 0, 0}}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["UnLimb"]`, "props": []string{"=list(_o.evaluated_get(bpy.context.evaluated_depsgraph_get()).dimensions)"}}, check: func(t *testing.T, r result) {
			unrigDims = vec(r.json["=list(_o.evaluated_get(bpy.context.evaluated_depsgraph_get()).dimensions)"])
			// Bent at the middle, the top half now reaches out along Y.
			if len(unrigDims) != 3 || unrigDims[1] < 1.5 || unrigDims[2] > 3 {
				t.Fatalf("the limb did not bend: %s", r.text)
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["UnSkirt"]`, "props": []string{"=list(_o.evaluated_get(bpy.context.evaluated_depsgraph_get()).dimensions)", "=[list(_o.matrix_world @ v.co) for v in _o.evaluated_get(bpy.context.evaluated_depsgraph_get()).data.vertices]"}}, check: func(t *testing.T, r result) {
			unrigSkirtDims = vec(r.json["=list(_o.evaluated_get(bpy.context.evaluated_depsgraph_get()).dimensions)"])
			unrigSkirt, _ = r.json["=[list(_o.matrix_world @ v.co) for v in _o.evaluated_get(bpy.context.evaluated_depsgraph_get()).data.vertices]"].([]any)
			// The box lay along Z; the bent bone lays it along Y.
			if len(unrigSkirtDims) != 3 || unrigSkirtDims[1] < 0.9 || unrigSkirtDims[2] > 0.5 || len(unrigSkirt) != 8 {
				t.Fatalf("the ARMATURE-parented box did not follow the bent bone: %s", r.text)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "UnHat"}, check: func(t *testing.T, r result) {
			unrigHat = vec(r.json["world_location"])
			if len(unrigHat) != 3 || math.Abs(unrigHat[1]) < 1 {
				t.Fatalf("the hat did not follow the bent bone: %s", r.text)
			}
		}},
		{tool: "blender_unrig", args: map[string]any{"armature": "UnRig", "remove_drivers": true}, check: func(t *testing.T, r result) {
			if a := toStrings(r.json["applied_modifiers"]); len(a) != 1 || !strings.HasPrefix(a[0], "UnLimb: ") {
				t.Errorf("want UnLimb's Armature modifier applied: %s", r.text)
			}
			if u := toStrings(r.json["unparented"]); !slices.Contains(u, "UnHat") || r.json["removed_armature_data"] == nil {
				t.Errorf("want UnHat unparented and the armature data removed: %s", r.text)
			}
			unrigData, _ = r.json["removed_armature_data"].(string)
			if !strings.Contains(r.text, "UnWatch") || !strings.Contains(r.text, "constraint Look") {
				t.Errorf("want UnWatch's constraint reported: %s", r.text)
			}
			if a := toStrings(r.json["applied_parent_deform"]); len(a) != 1 || a[0] != "UnSkirt" {
				t.Errorf("want UnSkirt's armature parent deform baked: %s", r.text)
			}
			for _, l := range r.json["still_referring"].([]any) {
				if l.(map[string]any)["refers_by"] == nil {
					t.Errorf("a still_referring entry with no reason: %s", r.text)
				}
			}
			if !strings.Contains(r.text, `driver location[0] variable tip (TRANSFORMS, bone hi)`) || !strings.Contains(r.text, `driver location[2] variable radius (SINGLE_PROP`) {
				t.Errorf("want UnDriven's drivers on the rig and its data reported: %s", r.text)
			}
			if d := toStrings(r.json["removed_drivers"].(map[string]any)["UnDriven"]); len(d) != 2 || strings.Contains(r.text, "variable other") {
				t.Errorf("want UnDriven's two rig drivers under removed_drivers, not the other one: %s", r.text)
			}
			for _, l := range r.json["still_referring"].([]any) {
				if l.(map[string]any)["datablock"] == "UnDriven" {
					t.Errorf("removed drivers should not be still_referring: %s", r.text)
				}
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["UnDriven"]`, "props": []string{"=[(d.data_path, d.array_index, d.driver.variables[0].name) for d in _o.animation_data.drivers]"}}, check: func(t *testing.T, r result) {
			// With remove_drivers the two on the rig are gone; the one on
			// UnWatch stays.
			got, _ := json.Marshal(r.json["=[(d.data_path, d.array_index, d.driver.variables[0].name) for d in _o.animation_data.drivers]"])
			if string(got) != `[["location",1,"other"]]` {
				t.Errorf("want only the location[1] driver on UnWatch left, got %s", got)
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["UnLimb"]`, "props": []string{"=len(_o.modifiers)", "=_o.parent", "=list(_o.dimensions)"}}, check: func(t *testing.T, r result) {
			d := vec(r.json["=list(_o.dimensions)"])
			if num(r.json["=len(_o.modifiers)"]) != 0 || r.json["=_o.parent"] != nil || len(d) != 3 || len(unrigDims) != 3 {
				t.Fatalf("want no modifiers or parent, posed mesh kept: %s", r.text)
			}
			for i := range d {
				if math.Abs(d[i]-unrigDims[i]) > 1e-3 {
					t.Errorf("mesh dimensions %v, posed they were %v", d, unrigDims)
				}
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": `bpy.data.objects["UnSkirt"]`, "props": []string{"=_o.parent", "=len(_o.modifiers)", "=[list(_o.matrix_world @ v.co) for v in _o.data.vertices]"}}, check: func(t *testing.T, r result) {
			// The mesh data itself, not the evaluated copy: the depsgraph
			// can keep a stale deformed result after the parent goes.
			got, _ := r.json["=[list(_o.matrix_world @ v.co) for v in _o.data.vertices]"].([]any)
			if r.json["=_o.parent"] != nil || num(r.json["=len(_o.modifiers)"]) != 0 || len(got) != len(unrigSkirt) {
				t.Fatalf("want UnSkirt unparented with no modifiers: %s", r.text)
			}
			for i := range got {
				g, w := vec(got[i]), vec(unrigSkirt[i])
				for j := range g {
					if len(w) != len(g) || math.Abs(g[j]-w[j]) > 1e-3 {
						t.Fatalf("UnSkirt vertex %d at %v, posed it was at %v", i, g, w)
					}
				}
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "UnHat"}, check: func(t *testing.T, r result) {
			loc := vec(r.json["world_location"])
			if r.json["parent"] != nil || len(loc) != 3 || len(unrigHat) != 3 {
				t.Fatalf("want the hat unparented: %s", r.text)
			}
			for i := range loc {
				if math.Abs(loc[i]-unrigHat[i]) > 1e-3 {
					t.Errorf("hat moved: %v, posed it was at %v", loc, unrigHat)
				}
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": "bpy.data", "props": []string{`="UnRig" in bpy.data.objects`, `=[a.name for a in bpy.data.armatures]`}}, check: func(t *testing.T, r result) {
			// The data block has its own name (Armature.003 or so), so look
			// for the one unrig said it removed, not the object's name.
			if r.json[`="UnRig" in bpy.data.objects`] != false || unrigData == "" || slices.Contains(toStrings(r.json[`=[a.name for a in bpy.data.armatures]`]), unrigData) {
				t.Errorf("the armature (data %q) is still there: %s", unrigData, r.text)
			}
		}},
		{tool: "blender_unrig", args: map[string]any{"armature": "UnLimb"}, wantErr: "not an armature"},
		// A bone constraint aims the bone (eyes at a gaze target): the tip,
		// 2.2 along "lower" from its head at z 2, swings round to face the
		// goal straight out along -Y, and comes back when it is removed.
		{tool: "blender_create_object", args: map[string]any{"type": "EMPTY", "name": "Goal", "location": []float64{15, -5, 2}}},
		{tool: "blender_add_constraint", args: map[string]any{"object": "LimbRig", "bone": "lower", "type": "DAMPED_TRACK", "target": "Goal", "name": "Aim"}, check: func(t *testing.T, r result) {
			if r.json["bone"] != "lower" || r.json["type"] != "DAMPED_TRACK" {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Tip"}, check: func(t *testing.T, r result) {
			if w := vec(r.json["world_location"]); !near(w[0], 15) || math.Abs(w[1]+2.2) > 0.01 || !near(w[2], 2) {
				t.Errorf("tip should face the goal at (15, -2.2, 2): %v", w)
			}
		}},
		{tool: "blender_remove_constraint", args: map[string]any{"object": "LimbRig", "bone": "lower", "constraint": "Aim"}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Tip"}, check: func(t *testing.T, r result) {
			if w := vec(r.json["world_location"]); !near(w[1], 0) || !near(w[2], 4.2) {
				t.Errorf("tip should be back at rest: %v", w)
			}
		}},
		{tool: "blender_add_constraint", args: map[string]any{"object": "LimbRig", "bone": "nope", "type": "DAMPED_TRACK", "target": "Goal"}, wantErr: "nope"},
		{tool: "blender_add_constraint", args: map[string]any{"object": "LimbRig", "bone": "lower", "type": "COPY_ROTATION", "target": "LimbRig", "subtarget": "nope"}, wantErr: "nope"},
		{tool: "blender_add_constraint", args: map[string]any{"object": "LimbRig", "bone": "lower", "type": "COPY_ROTATION", "subtarget": "upper"}, wantErr: "subtarget needs target"},
		{tool: "blender_delete_object", args: map[string]any{"name": "Goal"}},
		{tool: "blender_set_parent", args: map[string]any{"child": "Tip", "parent": "LimbRig", "bone": "nope"}, wantErr: "nope"},
		{tool: "blender_set_parent", args: map[string]any{"child": "Tip", "bone": "lower"}, wantErr: "bone needs parent"},
		{tool: "blender_delete_object", args: map[string]any{"name": "Tip"}},
		// The same limb, split along every edge (each face its own piece,
		// as imported meshes often are).
		{tool: "blender_duplicate_object", args: map[string]any{"name": "Limb", "new_name": "LimbSplit"}},
		{tool: "blender_call_operator", args: map[string]any{"operator": "object.parent_clear", "active_object": "LimbSplit", "kwargs": map[string]any{"type": "CLEAR_KEEP_TRANSFORM"}}},
		{tool: "blender_execute_python", args: map[string]any{"code": "o = bpy.data.objects['LimbSplit']\nfor m in list(o.modifiers): o.modifiers.remove(m)\no.vertex_groups.clear()"}},
		{tool: "blender_edit_mesh", args: map[string]any{"object": "LimbSplit", "operations": []map[string]any{{"operator": "mesh.edge_split", "kwargs": map[string]any{"type": "EDGE"}}}}},
		{tool: "blender_auto_skin", args: map[string]any{"mesh": "LimbSplit", "armature": "LimbRig"}, check: func(t *testing.T, r result) {
			t.Logf("split limb: retried=%v unweighted=%v", r.json["welded_and_retried"], r.json["unweighted"])
			if num(r.json["unweighted"]) != 0 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_auto_skin", args: map[string]any{"mesh": "Limb", "armature": "LimbRig", "method": "VOODOO"}, wantErr: "want AUTOMATIC"},
		// Each budget fires: influences on the skinned limb, unapplied scale
		// on the lid, texture size on the crate (a 64 px checker).
		{tool: "blender_check_game_ready", args: map[string]any{"objects": []string{"Limb", "ChestLid", "Crate"}, "max_influences": 1, "texture_limit": 32}, check: func(t *testing.T, r result) {
			objs, _ := r.json["objects"].([]any)
			if len(objs) != 3 {
				t.Fatalf("got %s", r.text)
			}
			limb, lid, crate := objs[0].(map[string]any), objs[1].(map[string]any), objs[2].(map[string]any)
			if p := strings.Join(toStrings(limb["problems"]), " | "); !strings.Contains(p, "bone weights per vertex") || limb["armature"] != "LimbRig" {
				t.Errorf("Limb: want an influence problem and armature LimbRig, got %v / %v", p, limb["armature"])
			}
			if p := strings.Join(toStrings(lid["problems"]), " | "); !strings.Contains(p, "is not applied") {
				t.Errorf("ChestLid: want unapplied scale, got %s", p)
			}
			if p := strings.Join(toStrings(crate["problems"]), " | "); !strings.Contains(p, "64x64, over 32 px") {
				t.Errorf("Crate: want the checker over budget, got %s", p)
			}
		}},

		// Collections, selection, visibility, generic access
		{tool: "blender_create_collection", args: map[string]any{"name": "Lights"}},
		{tool: "blender_move_to_collection", args: map[string]any{"objects": []string{"Key", "Sun"}, "collection": "Lights"}},
		{tool: "blender_get_object_info", args: map[string]any{"name": "Key"}, check: func(t *testing.T, r result) {
			if cols := r.json["collections"].([]any); len(cols) != 1 || cols[0] != "Lights" {
				t.Errorf("collections = %v", cols)
			}
		}},
		{tool: "blender_set_visibility", args: map[string]any{"name": "Rig", "hidden": true, "hide_render": true}, check: func(t *testing.T, r result) {
			if r.json["hidden"] != true || r.json["hide_render"] != true {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_select_objects", args: map[string]any{"names": []string{"Crate", "Crate.Small"}}},
		{tool: "blender_set", args: map[string]any{"path": `bpy.data.objects["Ball"]`, "values": map[string]any{"color": []float64{1, 0, 0, 1}}}},
		{tool: "blender_call_operator", args: map[string]any{"operator": "object.shade_flat", "active_object": "Pyramid"}},
		{tool: "blender_set_godot_custom_properties", args: map[string]any{"object": "Crate", "properties": map[string]any{"godot_group": "pickups", "weight": 2.5}}},
		{tool: "blender_execute_python", args: map[string]any{"code": "print('hi')\n_result = 6*7"}, check: func(t *testing.T, r result) {
			if r.json["stdout"] != "hi\n" || r.json["result"] != 42.0 {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_execute_python", args: map[string]any{"code": "1/0"}, wantErr: "ZeroDivisionError"},
		{tool: "blender_get_scene_info", check: func(t *testing.T, r result) {
			if r.json["camera"] != "Cam" || num(r.json["object_count"]) < 7 {
				t.Errorf("got %s", r.text)
			}
		}},

		// Capture
		{tool: "blender_contact_sheet", args: map[string]any{"objects": []string{"Crate", "Pyramid"}, "size": 256}, check: func(t *testing.T, r result) {
			if r.image == nil || !strings.Contains(r.text, "FRONT, RIGHT, TOP, ISO") {
				t.Fatalf("no sheet: %s", r.text)
			}
			cfg, _, err := image.DecodeConfig(bytes.NewReader(r.image.Data))
			// 2x2 tiles of 256 plus gaps and label bars.
			if err != nil || cfg.Width < 512 || cfg.Height < 512 {
				t.Errorf("sheet is %dx%d (%v)", cfg.Width, cfg.Height, err)
			}
		}},
		{tool: "blender_get_scene_info", check: func(t *testing.T, r result) {
			// The sheet's temporary camera is gone and the scene camera is back.
			if r.json["camera"] != "Cam" || strings.Contains(r.text, "Contact Sheet") {
				t.Errorf("contact sheet left the scene changed: %s", r.text)
			}
		}},
		{tool: "blender_contact_sheet", args: map[string]any{"views": []string{"SIDEWAYS"}}, wantErr: "want FRONT"},
		// API lookup: TestAPIDocs has the cases; here, one in the session.
		{tool: "blender_api_docs", args: map[string]any{"query": "Object.location"}, check: func(t *testing.T, r result) {
			if !strings.Contains(r.text, `"subtype":"TRANSLATION"`) {
				t.Errorf("%s", r.text)
			}
		}},
		{tool: "blender_viewport_capture", check: func(t *testing.T, r result) {
			if r.image == nil || r.image.MIMEType != "image/png" {
				t.Fatalf("no image: %s", r.text)
			}
		}},
		{tool: "blender_render", args: map[string]any{"engine": "eevee", "resolution_x": 96, "resolution_y": 64, "path": filepath.Join(dir, "small.png")}, check: func(t *testing.T, r result) {
			// "eevee" used to reach Blender unmapped and fail with a TypeError.
			f, err := os.Open(filepath.Join(dir, "small.png"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			cfg, err := png.DecodeConfig(f)
			if err != nil || cfg.Width != 96 || cfg.Height != 64 {
				t.Errorf("render size %dx%d (%v), want 96x64", cfg.Width, cfg.Height, err)
			}
		}},
		{tool: "blender_get", args: map[string]any{"path": "bpy.context.scene.render", "props": []string{"resolution_x", "resolution_y"}}, check: func(t *testing.T, r result) {
			if num(r.json["resolution_x"]) == 96 || num(r.json["resolution_y"]) == 64 {
				t.Errorf("the one-off resolution stuck to the scene: %s", r.text)
			}
		}},
		{tool: "blender_render", args: map[string]any{"engine": "VRAY"}, wantErr: "want CYCLES, EEVEE or WORKBENCH"},
		// The full behaviour (resume, mp4, scene restored) is in
		// TestRenderAnimation; here only that it runs in the shared scene.
		{tool: "blender_render_animation", args: map[string]any{"directory": filepath.Join(dir, "anim"), "frame_start": 1, "frame_end": 2, "engine": "WORKBENCH", "resolution_x": 16, "resolution_y": 16}, check: func(t *testing.T, r result) {
			if num(r.json["rendered"]) != 2 {
				t.Errorf("want 2 frames rendered: %s", r.text)
			}
			for _, f := range []string{"f0001.png", "f0002.png"} {
				if _, err := os.Stat(filepath.Join(dir, "anim", f)); err != nil {
					t.Errorf("frame missing: %v", err)
				}
			}
		}},
		// Background jobs; the full behaviour is in jobs_test.go. The first
		// job of this server is job 1.
		{tool: "blender_render_animation", args: map[string]any{"directory": filepath.Join(dir, "jobanim"), "frame_start": 1, "frame_end": 1, "engine": "WORKBENCH", "resolution_x": 16, "resolution_y": 16, "background": true}, check: func(t *testing.T, r result) {
			if r.json["job_id"] != 1.0 || r.json["tool"] != "blender_render_animation" {
				t.Fatalf("want job 1 started: %s", r.text)
			}
		}},
		{tool: "blender_job_status", args: map[string]any{"job_id": 1, "wait_seconds": 50}, check: func(t *testing.T, r result) {
			if res, _ := r.json["result"].(map[string]any); r.json["state"] != "done" || res["rendered"] != 1.0 {
				t.Errorf("want job 1 done with its frame: %s", r.text)
			}
		}},
		{tool: "blender_job_cancel", args: map[string]any{"job_id": 1}, check: func(t *testing.T, r result) {
			if r.json["state"] != "done" {
				t.Errorf("cancelling a finished job should leave it done: %s", r.text)
			}
		}},
		// The full behaviour is in batch_integration_test.go; here only
		// that a batch runs in the shared scene and a reference resolves.
		{tool: "blender_batch", args: map[string]any{"calls": []map[string]any{
			{"tool": "create_object", "args": map[string]any{"type": "CUBE", "name": "Batched", "location": []float64{30, 0, 0}}, "as": "cube"},
			{"tool": "set_name", "args": map[string]any{"name": map[string]any{"$result": "cube.name"}, "new_name": "Batched Renamed"}},
		}}, check: func(t *testing.T, r result) {
			if r.json["ok"] != true || !strings.Contains(r.text, "Batched Renamed") {
				t.Errorf("want both calls to run and the rename reported: %s", r.text)
			}
		}},
		{tool: "blender_render", args: map[string]any{"resolution_percentage": 50, "path": filepath.Join(dir, "render.png")}, check: func(t *testing.T, r result) {
			if r.image == nil {
				t.Fatalf("no image: %s", r.text)
			}
			if _, err := os.Stat(filepath.Join(dir, "render.png")); err != nil {
				t.Errorf("full-size render not kept: %v", err)
			}
		}},

		// Compare to reference: against a blank sheet nothing matches, and
		// the saved top half (the render over white) becomes a reference
		// the scene matches exactly until Probe, a cube in front of
		// everything else, moves.
		{tool: "blender_create_object", args: map[string]any{"type": "cube", "name": "Probe", "location": []float64{0, -6, 2.5}, "size": 1}},
		{tool: "blender_compare_to_reference", args: cmp(map[string]any{"reference": filepath.Join(dir, "blank.png"), "path": filepath.Join(dir, "cmp.png")}), check: func(t *testing.T, r result) {
			if r.image == nil || num(r.json["iou"]) != 0 || num(r.json["render_px"]) == 0 || num(r.json["reference_px"]) != 0 {
				t.Errorf("against a blank sheet want iou 0 and a rendered subject: %s", r.text)
			}
			if b := vec(r.json["background"]); len(b) != 3 || b[0] != 255 {
				t.Errorf("backdrop should be guessed white from the edge: %v", b)
			}
		}},
		{tool: "blender_compare_to_reference", args: cmp(map[string]any{"reference": filepath.Join(dir, "cmp.png"), "region": []int{0, 0, 160, 120}}), check: func(t *testing.T, r result) {
			selfIoU = num(r.json["iou"])
			if selfIoU < 0.98 || num(r.json["mae"]) > 3 {
				t.Errorf("the scene against its own render: want iou ~1, mae ~0: %s", r.text)
			}
		}},
		{tool: "blender_set_transform", args: map[string]any{"name": "Probe", "location": []float64{1, -6, 2.5}}},
		{tool: "blender_compare_to_reference", args: cmp(map[string]any{"reference": filepath.Join(dir, "cmp.png"), "region": []int{0, 0, 160, 120}}), check: func(t *testing.T, r result) {
			if num(r.json["iou"]) >= selfIoU-0.01 || num(r.json["extra_px"]) == 0 {
				t.Errorf("moving Probe should cost overlap (was %v): %s", selfIoU, r.text)
			}
			if s := vec(r.json["centre_shift_px"]); len(s) != 2 || s[0] <= 0 {
				t.Errorf("Probe moved +X (right of a camera at -Y), want a rightward shift: %v", s)
			}
		}},
		{tool: "blender_delete_object", args: map[string]any{"name": "Probe"}},
		// The comparisons rendered at 160x120 with a transparent film; the
		// scene must be as set_render_settings left it.
		{tool: "blender_get", args: map[string]any{"path": "bpy.context.scene.render", "props": []string{"resolution_x", "resolution_y", "film_transparent"}}, check: func(t *testing.T, r result) {
			if r.json["resolution_x"] != 640.0 || r.json["resolution_y"] != 360.0 || r.json["film_transparent"] != false {
				t.Errorf("compare_to_reference left the render settings changed: %s", r.text)
			}
		}},
		{tool: "blender_compare_to_reference", args: cmp(map[string]any{"reference": filepath.Join(dir, "cmp.png"), "region": []int{100, 0, 160, 120}}), wantErr: "outside the 160x240 image"},
		{tool: "blender_compare_to_reference", args: cmp(map[string]any{"reference": filepath.Join(dir, "nope.png")}), wantErr: "no such file"},
		// Project texture: pixels are checked in TestProjectTexturePixels on
		// a clean scene; here, that it drives Base Color on a material in
		// use and leaves the material's other nodes alone.
		{tool: "blender_project_texture", args: map[string]any{"material": "Steel", "image": filepath.Join(dir, "blank.png"), "scale": 0.01,
			"views": []map[string]any{{"view": "FRONT", "origin": []float64{80, 60}}, {"view": "LEFT", "origin": []float64{80, 60}}}}, check: func(t *testing.T, r result) {
			if r.json["output_node"] != "Proj Result" || num(r.json["nodes"]) < 10 {
				t.Errorf("unexpected projection: %s", r.text)
			}
		}},
		{tool: "blender_list_nodes", args: map[string]any{"material": "Steel"}, check: func(t *testing.T, r result) {
			if !strings.Contains(r.text, `"Proj Result"`) || !strings.Contains(r.text, `"Principled BSDF"`) || !strings.Contains(r.text, `"Base Color"`) {
				t.Errorf("Base Color should be fed by Proj Result: %s", r.text)
			}
		}},
		{tool: "blender_project_texture", args: map[string]any{"material": "Steel", "image": filepath.Join(dir, "blank.png"), "scale": 0.01, "views": []map[string]any{{"view": "TOP", "origin": []float64{0, 0}}}}, wantErr: "not FRONT, BACK, LEFT or RIGHT"},
		// Bake the projected Steel onto a cube's own UV image (TestBakeTextureFollowsTheMesh checks it moves with the mesh).
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "BakeMe", "location": []float64{40, 0, 1}, "size": 0.5}},
		// Projection fit (TestProjectionFitRecoversShiftAndScale checks the
		// fit): the 0.5 m cube at x 40, z 1 is a 50x50 px square in the
		// blank image's frame, and the blank image has no figure to fit.
		{tool: "blender_projection_fit", args: map[string]any{"image": filepath.Join(dir, "blank.png"), "view": "FRONT", "origin": []float64{-3920, 160}, "scale": 0.01, "objects": []string{"BakeMe"}}, check: func(t *testing.T, r result) {
			if num(r.json["mesh_pixels"]) != 2500 || !strings.Contains(r.text, "no figure") {
				t.Errorf("want a 2500 px silhouette and no figure: %s", r.text)
			}
		}},
		// The full behaviour is in intersect_blender_test.go; here only that
		// it runs in the shared scene: a cube far from BakeMe is clean.
		{tool: "blender_create_object", args: map[string]any{"type": "CUBE", "name": "FarBox", "location": []float64{50, 50, 0}, "size": 1}},
		{tool: "blender_check_intersections", args: map[string]any{"objects": []string{"BakeMe"}, "against": []string{"FarBox"}}, check: func(t *testing.T, r result) {
			if r.json["clean"] != true {
				t.Errorf("want BakeMe clear of FarBox: %s", r.text)
			}
		}},
		{tool: "blender_delete_object", args: map[string]any{"name": "FarBox"}},
		{tool: "blender_assign_material", args: map[string]any{"object": "BakeMe", "material": "Steel"}},
		// unwrap: the primitive cube already has UVs, and is unwrapped afresh anyway
		{tool: "blender_bake_texture", args: map[string]any{"objects": []string{"BakeMe"}, "dir": filepath.Join(dir, "baked"), "size": 64, "samples": 2, "unwrap": true}, check: func(t *testing.T, r result) {
			if !strings.Contains(r.text, `"unwrapped":true`) {
				t.Errorf("unwrap should re-unwrap a mesh that has UVs: %s", r.text)
			}
			if !strings.Contains(r.text, `"BakeMe Steel"`) {
				t.Errorf("want the material copied per object: %s", r.text)
			}
			if _, err := os.Stat(filepath.Join(dir, "baked", "BakeMe_albedo.png")); err != nil {
				t.Errorf("baked image: %v", err)
			}
		}},
		{tool: "blender_bake_texture", args: map[string]any{"objects": []string{"BakeMe"}}, wantErr: `missing properties: ["dir"]`},
		{tool: "blender_bake_texture", args: map[string]any{"objects": []string{"BakeMe"}, "dir": filepath.Join(dir, "baked"), "maps": []string{"height"}}, wantErr: "not albedo or normal"},
		{tool: "blender_delete_object", args: map[string]any{"name": "BakeMe"}},
		{tool: "blender_project_texture", args: map[string]any{"material": "Nope", "image": filepath.Join(dir, "blank.png"), "scale": 0.01, "views": []map[string]any{{"view": "FRONT", "origin": []float64{0, 0}}}}, wantErr: "Nope"},
		// Reference image: cameras and the round trip are checked in
		// TestReferenceImageRoundTrip on a clean scene; here, the numbers.
		{tool: "blender_reference_image", args: map[string]any{"image": filepath.Join(dir, "sheet.png"), "height": 1.6, "views": []string{"FRONT", "LEFT"}, "heights": []float64{0.8}, "cameras": false}, check: func(t *testing.T, r result) {
			views, _ := r.json["views"].([]any)
			if num(r.json["scale"]) != 0.01 || len(views) != 2 {
				t.Fatalf("want 0.01 m/px and two views: %s", r.text)
			}
			if e := views[0].(map[string]any)["edges"].([]any)[0].(map[string]any); num(e["from"]) != -0.2 || num(e["to"]) != 0.2 {
				t.Errorf("front edges at 0.8 m: %v, want -0.2..0.2", e)
			}
		}},
		{tool: "blender_reference_image", args: map[string]any{"image": filepath.Join(dir, "sheet.png"), "height": 1.6, "views": []string{"FRONT", "LEFT", "BACK"}, "cameras": false}, wantErr: "found 2 separate figures"},
		// Inflate silhouette: a disc outline becomes a ball, which Blender's
		// own analysis must find closed and facing out.
		{tool: "blender_inflate_silhouette", args: map[string]any{"name": "Puff", "outline": ngon(-20, 1, 0.3, 64), "depth": 5, "cell": 0.01}, check: func(t *testing.T, r result) {
			if d := vec(r.json["dimensions"]); math.Abs(d[0]-0.6) > 0.03 || math.Abs(d[1]-0.6) > 0.04 || math.Abs(d[2]-0.6) > 0.03 {
				t.Errorf("a 0.3 m disc should inflate to a 0.6 m ball: %v", d)
			}
		}},
		{tool: "blender_mesh_check", args: map[string]any{"object": "Puff"}, check: func(t *testing.T, r result) {
			if r.json["clean"] != true || num(r.json["inward_faces"]) != 0 {
				t.Errorf("an inflated outline should be a clean closed solid facing out: %s", r.text)
			}
		}},
		{tool: "blender_delete_object", args: map[string]any{"name": "Puff"}},
		{tool: "blender_inflate_silhouette", args: map[string]any{"name": "Puff", "outline": ngon(0, 0, 1, 8), "image": filepath.Join(dir, "sheet.png")}, wantErr: "give outline"},

		// Export, import, save
		{tool: "blender_export_gltf", args: map[string]any{"path": filepath.Join(dir, "out", "scene.glb")}, check: func(t *testing.T, r result) {
			if num(r.json["bytes"]) < 1000 {
				t.Errorf("got %s", r.text)
			}
			data, _ := os.ReadFile(filepath.Join(dir, "out", "scene.glb"))
			// Custom properties reach Godot only as glTF extras.
			if !strings.Contains(string(data), `"godot_group":"pickups"`) {
				t.Errorf("custom property not in the glTF extras")
			}
		}},
		{tool: "blender_export_selected_gltf", args: map[string]any{"path": filepath.Join(dir, "ball.glb"), "objects": []string{"Ball"}}},
		{tool: "blender_export", args: map[string]any{"path": filepath.Join(dir, "scene.obj")}},
		{tool: "blender_export", args: map[string]any{"path": filepath.Join(dir, "scene.xyz")}, wantErr: "no exporter"},
		{tool: "blender_import", args: map[string]any{"path": filepath.Join(dir, "ball.glb")}, check: func(t *testing.T, r result) {
			if objs, _ := r.json["objects"].([]any); len(objs) != 1 {
				t.Errorf("want one new object, got %s", r.text)
			}
		}},
		{tool: "blender_join_objects", args: map[string]any{"objects": []string{"Crate.Small"}, "into": "Crate"}},
		{tool: "blender_apply_transform", args: map[string]any{"name": "Pyramid"}, check: func(t *testing.T, r result) {
			if s := vec(r.json["scale"]); !near(s[2], 1) {
				t.Errorf("scale = %v, want 1", s)
			}
		}},
		{tool: "blender_delete_object", args: map[string]any{"names": []string{"Ball.001"}}},
		{tool: "blender_save_file", args: map[string]any{"path": filepath.Join(dir, "scene.blend")}, check: func(t *testing.T, r result) {
			if !strings.HasSuffix(r.json["file"].(string), "scene.blend") {
				t.Errorf("got %s", r.text)
			}
		}},
		{tool: "blender_new_file", args: map[string]any{"empty": true}},
		{tool: "blender_open_file", args: map[string]any{"path": filepath.Join(dir, "scene.blend")}},
		{tool: "blender_list_objects", args: map[string]any{"type": "light"}, check: func(t *testing.T, r result) {
			if len(r.list) != 2 {
				t.Errorf("reopened file: want 2 lights, got %s", r.text)
			}
		}},
	}

	for i, st := range steps {
		ok := t.Run(st.tool, func(t *testing.T) {
			r, isErr := call(t, st.tool, st.args)
			if st.wantErr != "" {
				if !isErr || !strings.Contains(r.text, st.wantErr) {
					t.Fatalf("want a tool error containing %q, got IsError=%v %s", st.wantErr, isErr, r.text)
				}
				return
			}
			if isErr {
				t.Fatalf("tool error: %s", r.text)
			}
			if st.check != nil {
				st.check(t, r)
			}
		})
		if !ok {
			t.Fatalf("step %d (%s) failed; the rest build on it", i, st.tool)
		}
	}
	if progress.Load() == 0 {
		t.Error("renders sent no progress notifications")
	}

	// Every registered tool should have been exercised above.
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, st := range steps {
		used[st.tool] = true
	}
	for _, tool := range tools.Tools {
		if !used[tool.Name] {
			t.Errorf("tool %s has no integration step", tool.Name)
		}
	}
	t.Logf("%d tools, %d steps", len(tools.Tools), len(steps))
}

func toStrings(v any) []string {
	a, _ := v.([]any)
	out := make([]string, 0, len(a))
	for _, x := range a {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func writeChecker(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			c := color.RGBA{230, 230, 230, 255}
			if (x/8+y/8)%2 == 0 {
				c = color.RGBA{40, 40, 40, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
