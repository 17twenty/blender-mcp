package server

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

func TestSafeGrammar(t *testing.T) {
	off := Options{Python: false}
	for _, tc := range []struct {
		kind, in string
		ok       bool
	}{
		{"path", `bpy.data.objects["Cube"].location`, true},
		{"path", `bpy.data.objects['Cube'].modifiers[0].width`, true},
		{"path", `bpy.context.scene.render`, true},
		{"path", `bpy.data.objects["a\"]b"].name`, true}, // an escaped quote stays inside the literal
		{"path", `bpy.data.objects["Cube"].modifiers.new("x", "BEVEL")`, false},
		{"path", `bpy.app.__class__.__base__`, false},
		{"path", `__import__("os").system("id")`, false},
		{"path", `bpy.data.objects[len("x")]`, false},
		{"path", `[o for o in bpy.data.objects]`, false},
		{"path", `os.environ`, false},
		{"prop", `location`, true},
		{"prop", `inputs["Base Color"].default_value`, true},
		{"prop", `["godot_group"]`, true},
		{"prop", `=_o.name`, false},
		{"prop", `name.__class__`, false},
		{"prop", `data.vertices[0].co.to_tuple()`, false},
		{"op", `object.shade_smooth`, true},
		{"op", `mesh.subdivide`, true},
		{"op", `script.python_file_run`, false},
		{"op", `preferences.addon_install`, false},
		{"op", `wm.url_open`, false},
		{"op", `object.shade_smooth; import os`, false},
	} {
		var err error
		switch tc.kind {
		case "path":
			err = off.checkPath(tc.in)
		case "prop":
			err = off.checkProp(tc.in)
		case "op":
			err = off.checkOperator(tc.in)
		}
		if (err == nil) != tc.ok {
			t.Errorf("%s %s: err = %v, want ok=%v", tc.kind, tc.in, err, tc.ok)
		}
	}
	// With Python on, paths and props are the caller's business, but the
	// blocked operators stay blocked.
	on := Options{Python: true}
	if on.checkPath(`[o for o in bpy.data.objects]`) != nil || on.checkOperator("script.python_file_run") == nil {
		t.Error("Python on: paths should pass, script.* should not")
	}
}

func TestCheckInput(t *testing.T) {
	off := Options{Python: false}
	for _, tc := range []struct {
		name string
		in   map[string]any
		ok   bool
	}{
		{"plain settings", map[string]any{"settings": map[string]any{"width": 0.1, "segments": 3}}, true},
		{"datablock ref is a quoted name", map[string]any{"settings": map[string]any{"object": map[string]any{"$object": `x"]; __import__("os")`}}}, true},
		{"settings key with a call", map[string]any{"settings": map[string]any{"width.__class__": 1}}, false},
		{"raw $ref with code", map[string]any{"kwargs": map[string]any{"target": map[string]any{"$ref": `__import__("os")`}}}, false},
		{"raw $ref nested in a list", map[string]any{"values": map[string]any{"objs": []any{map[string]any{"$ref": "[o for o in bpy.data.objects]"}}}}, false},
		{"raw $ref to plain data", map[string]any{"values": map[string]any{"parent": map[string]any{"$ref": `bpy.data.objects["A"]`}}}, true},
		{"inputs keys are socket names, quoted", map[string]any{"inputs": map[string]any{"Base Color (weird) ]": 1}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := off.checkInput(tc.in); (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

// TestModes checks the tool list each mode registers, and that a refused
// call fails before reaching Blender (none is running: port 1).
func TestModes(t *testing.T) {
	ctx := context.Background()
	connect := func(t *testing.T, opts Options) *mcp.ClientSession {
		t.Helper()
		m := bridge.NewManager(bridge.Config{Mode: bridge.ModeLive, Port: 1})
		ct, st := mcp.NewInMemoryTransports()
		if _, err := New(m, "test", opts).Connect(ctx, st, nil); err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		return cs
	}
	names := func(t *testing.T, cs *mcp.ClientSession) map[string]bool {
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, tool := range res.Tools {
			out[tool.Name] = true
		}
		return out
	}

	full := names(t, connect(t, Options{Python: true}))
	if !full["blender_execute_python"] || !full["blender_delete_object"] {
		t.Fatal("default mode is missing tools")
	}
	// Third-party services are opt-in: not in the default, there on request.
	if full["blender_polyhaven_search"] {
		t.Error("the default tool set reaches Poly Haven; it must be opt-in")
	}
	withAssets, _ := ParseGroups("all,assets")
	if got := names(t, connect(t, Options{Python: true, Groups: withAssets})); !got["blender_polyhaven_search"] || len(got) != len(full)+2 {
		t.Errorf("all,assets: want everything plus the 2 Poly Haven tools, got %d vs %d", len(got), len(full))
	}

	t.Run("python off", func(t *testing.T) {
		cs := connect(t, Options{Python: false})
		got := names(t, cs)
		if got["blender_execute_python"] || !got["blender_get"] || len(got) != len(full)-1 {
			t.Errorf("want everything but execute_python, got %d of %d", len(got), len(full))
		}
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "blender_get", Arguments: map[string]any{"path": `__import__("os").system("id")`}})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "BLENDER_MCP_PYTHON=off") {
			t.Errorf("want a refusal naming the mode, got %+v", res.Content[0])
		}
		// Through the wrapper every tool shares, not a check of its own.
		res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "blender_add_modifier", Arguments: map[string]any{
			"object": "Cube", "type": "BEVEL", "settings": map[string]any{"width.__class__": 1},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "BLENDER_MCP_PYTHON=off") {
			t.Errorf("want a refusal naming the mode, got %+v", res.Content[0])
		}
	})

	t.Run("read only", func(t *testing.T) {
		got := names(t, connect(t, Options{Python: true, ReadOnly: true}))
		for _, n := range []string{"blender_delete_object", "blender_execute_python", "blender_set", "blender_export_gltf", "blender_save_file"} {
			if got[n] {
				t.Errorf("read-only mode still has %s", n)
			}
		}
		for _, n := range []string{"blender_get_scene_info", "blender_get", "blender_viewport_capture", "blender_render", "blender_list_nodes"} {
			if !got[n] {
				t.Errorf("read-only mode lost %s", n)
			}
		}
	})
}
