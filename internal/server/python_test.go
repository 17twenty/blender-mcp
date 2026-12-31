package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// TestExecutePython exercises blender_execute_python as an agent uses it
// when no tool fits, covering everything the original server's could do.
// That server returned str(_result) and no stdout. Each row names what
// went wrong before protocol 7, where it did.
func TestExecutePython(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()
	script := filepath.Join(dir, "side.py")
	if err := os.WriteFile(script, []byte("import bpy\nbpy.context.scene['ran_by_script_op'] = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(dir, "saved.blend")

	for _, tc := range []struct {
		name    string
		code    string
		wantErr []string // substrings of the error; nil means success
		check   func(t *testing.T, r reply)
	}{
		{name: "imports and bmesh", code: `import os, bmesh
bm = bmesh.new()
bmesh.ops.create_cube(bm, size=1.0)
me = bpy.data.meshes.new("BM")
bm.to_mesh(me)
bm.free()
_result = {"verts": len(me.vertices), "sep": os.sep}`, check: func(t *testing.T, r reply) {
			res, _ := r.json["result"].(map[string]any)
			if asNum(res["verts"]) != 8 || res["sep"] != "/" {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "multi-statement, functions and loops", code: `def area(w, h):
    return w * h
total = 0
for i in range(1, 5):
    total += area(i, 2)
_result = total`, check: func(t *testing.T, r reply) {
			if asNum(r.json["result"]) != 20 {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "printed output, stdout and stderr", code: `import sys
print("hello")
print("warn", file=sys.stderr)`, check: func(t *testing.T, r reply) {
			if out, _ := r.json["stdout"].(string); !strings.Contains(out, "hello") || !strings.Contains(out, "warn") {
				t.Errorf("stdout %q", out)
			}
		}},
		{name: "_result: a bpy struct is a reference", code: `_result = bpy.data.meshes["BM"]`, check: func(t *testing.T, r reply) {
			res, _ := r.json["result"].(map[string]any)
			if res["$ref"] != `bpy.data.meshes['BM']` || res["name"] != "BM" {
				t.Errorf("want a $ref with the name: %s", r.text)
			}
		}},
		// Cut at 2000 with a {"$truncated": n} tail before protocol 7.
		{name: "_result: a 5000-item list, whole", code: `_result = list(range(5000))`, check: func(t *testing.T, r reply) {
			res, _ := r.json["result"].([]any)
			if len(res) != 5000 || asNum(res[4999]) != 4999 {
				t.Errorf("want all 5000 items, got %d", len(res))
			}
		}},
		// Cut to {"$len": 1} at the batch's depth of 3 before protocol 7.
		{name: "_result: deep nesting, whole", code: `_result = {"a": [[[[["deep"]]]]]}`, check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, `[[[[["deep"]]]]]`) {
				t.Errorf("nesting cut: %s", r.text)
			}
		}},
		// Bare NaN in the reply before protocol 7: not JSON, so the call
		// never returned.
		{name: "_result: NaN and infinity", code: `_result = [float("nan"), float("inf")]`, check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, `"nan"`) || !strings.Contains(r.text, `"inf"`) {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "_result: vectors and matrices", code: `import mathutils
_result = [mathutils.Vector((1, 2, 3)), mathutils.Matrix.Identity(2)]`, check: func(t *testing.T, r reply) {
			if !strings.Contains(r.text, `[1.0,2.0,3.0]`) || !strings.Contains(r.text, `[[1.0,0.0],[0.0,1.0]]`) {
				t.Errorf("%s", r.text)
			}
		}},
		// Before protocol 7 this said only "ZeroDivisionError: division by
		// zero" and lost the print.
		{name: "an exception: traceback of the agent's lines, and what it printed", code: `print("about to divide")
x = 2
y = x / 0`, wantErr: []string{"Traceback", `line 3`, "y = x / 0", "ZeroDivisionError", "printed before the error:", "about to divide"}},
		{name: "a syntax error points at the line", code: `x = (1,
y = 2 +`, wantErr: []string{"SyntaxError", "line"}},
		// SystemExit is not an Exception: before protocol 7 it went past
		// every handler. exit() also closes sys.stdin, which deadlocked on
		// the headless stdin watcher's read, so the call hung.
		{name: "exit() is stopped, not obeyed", code: `print("bye")
exit(3)`, wantErr: []string{"called exit(3)", "Blender keeps running", "bye"}},
		{name: "sys.exit() too", code: `import sys
sys.exit("stop")`, wantErr: []string{"called exit('stop')"}},
		{name: "Blender is still there after exit()", code: `_result = bpy.app.version_string`, check: func(t *testing.T, r reply) {
			if v, _ := r.json["result"].(string); !strings.HasPrefix(v, "5.") {
				t.Errorf("%s", r.text)
			}
		}},
		// The original returned null after 30 s while the script ran on.
		{name: "a 35 s script returns its result", code: `import time
time.sleep(35)
_result = "done"`, check: func(t *testing.T, r reply) {
			if r.json["result"] != "done" {
				t.Errorf("%s", r.text)
			}
		}},
		// call_operator refuses script.*; execute_python is the way
		// round, as the refusal says.
		{name: "operators call_operator refuses still run here", code: `bpy.ops.script.python_file_run(filepath=` + pyQuote(script) + `)
_result = bpy.context.scene.get("ran_by_script_op")`, check: func(t *testing.T, r reply) {
			if asNum(r.json["result"]) != 1 {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "a context override for bpy.ops", code: `obj = bpy.data.objects.new("Smoothed", bpy.data.meshes["BM"])
bpy.context.collection.objects.link(obj)
with bpy.context.temp_override(active_object=obj, object=obj, selected_objects=[obj], selected_editable_objects=[obj]):
    bpy.ops.object.shade_smooth()
_result = all(p.use_smooth for p in obj.data.polygons)`, check: func(t *testing.T, r reply) {
			if r.json["result"] != true {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "leaving edit mode on: the next tool still works", code: `obj = bpy.data.objects["Smoothed"]
bpy.context.view_layer.objects.active = obj
bpy.ops.object.mode_set(mode="EDIT")
_result = bpy.context.mode`, check: func(t *testing.T, r reply) {
			if r.json["result"] != "EDIT_MESH" {
				t.Errorf("%s", r.text)
			}
		}},
		{name: "save, then open a file from code", code: `bpy.ops.object.mode_set(mode="OBJECT")
bpy.ops.wm.save_as_mainfile(filepath=` + pyQuote(saved) + `)
bpy.data.objects.new("NotSaved", None)
bpy.ops.wm.open_mainfile(filepath=` + pyQuote(saved) + `)
_result = sorted(o.name for o in bpy.data.objects)`, check: func(t *testing.T, r reply) {
			if strings.Contains(r.text, "NotSaved") || !strings.Contains(r.text, "Smoothed") {
				t.Errorf("want the saved file's objects: %s", r.text)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.call("blender_execute_python", map[string]any{"code": tc.code})
			if tc.wantErr != nil {
				if !r.isErr {
					t.Fatalf("want an error, got %s", r.text)
				}
				for _, w := range tc.wantErr {
					if !strings.Contains(r.text, w) {
						t.Errorf("error missing %q:\n%s", w, r.text)
					}
				}
				// The shim's own frames would bury the agent's traceback.
				if strings.Contains(r.text, "blender_mcp.py") {
					t.Errorf("error shows the shim's frames:\n%s", r.text)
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

	// After a script left edit mode on and then opened a file, the
	// dedicated tools still work.
	t.Run("tools after the scripts", func(t *testing.T) {
		s.must("blender_create_object", map[string]any{"name": "After"})
		if r := s.must("blender_list_objects", map[string]any{}); !strings.Contains(r.text, `"After"`) {
			t.Errorf("%s", r.text)
		}
	})
}

func pyQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `\'`) + "'" }

// TestPythonOffRefusals: with BLENDER_MCP_PYTHON=off, each refusal says
// what to use instead. None of these reach Blender.
func TestPythonOffRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		python bool
		tool   string
		args   map[string]any
		want   []string
	}{
		{"execute_python while off", false, "blender_execute_python", map[string]any{"code": "print(1)"},
			[]string{"turned off", "BLENDER_MCP_PYTHON=off", "blender_get", "ask the user"}},
		{"a computed path while off", false, "blender_get", map[string]any{"path": "bpy.data.objects.get('Cube')"},
			[]string{"not a plain data path", `bpy.data.objects["Cube"].location`, "dedicated tools"}},
		{"a blocked operator while off", false, "blender_call_operator", map[string]any{"operator": "script.reload"},
			[]string{"not available", "raw Python is off"}},
		{"a blocked operator while on points to execute_python", true, "blender_call_operator", map[string]any{"operator": "preferences.addon_enable"},
			[]string{"not available through blender_call_operator", "if the task really needs it, blender_execute_python can run it"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			m := bridge.NewManager(bridge.Config{Mode: bridge.ModeLive, Port: 1})
			defer m.Close()
			ct, st := mcp.NewInMemoryTransports()
			if _, err := New(m, "test", Options{Python: tc.python}).Connect(ctx, st, nil); err != nil {
				t.Fatal(err)
			}
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cs.Close()
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			var text string
			for _, c := range res.Content {
				if c, ok := c.(*mcp.TextContent); ok {
					text += c.Text
				}
			}
			if !res.IsError {
				t.Fatalf("want a refusal, got %s", text)
			}
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("refusal missing %q: %s", w, text)
				}
			}
		})
	}
}
