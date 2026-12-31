package server

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestNoSilentTruncation: more than 2000 items come back whole, through
// the Go tools and the generic reads alike. Before protocol 7 the shim cut
// every list at 2000 and appended {"$truncated": n}, which no Go tool
// checked: list_objects lost objects, and a 2,450-vertex mesh lost weights.
// A reply too big to use fails, saying how to ask for less.
func TestNoSilentTruncation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_execute_python", map[string]any{"code": `
coll = bpy.context.scene.collection
for i in range(2500):
    coll.objects.link(bpy.data.objects.new(f"E{i:04d}", None))
me = bpy.data.meshes.new("Big")
me.from_pydata([(i, 0, 0) for i in range(3000)], [], [])
`})

	for _, tc := range []struct {
		name    string
		tool    string
		args    map[string]any
		wantErr string
		check   func(t *testing.T, r reply)
	}{
		{name: "list_objects returns all 2503", tool: "blender_list_objects", args: map[string]any{}, check: func(t *testing.T, r reply) {
			if n := strings.Count(r.text, `"name":"E`); n != 2500 {
				t.Errorf("got %d of the 2500 empties", n)
			}
			if strings.Contains(r.text, "$truncated") {
				t.Error("still truncated")
			}
		}},
		{name: "list_objects by type", tool: "blender_list_objects", args: map[string]any{"type": "EMPTY"}, check: func(t *testing.T, r reply) {
			if n := strings.Count(r.text, `"name":"E`); n != 2500 {
				t.Errorf("got %d of the 2500 empties", n)
			}
		}},
		{name: "blender_get over 3000 vertices", tool: "blender_get", args: map[string]any{"path": `bpy.data.meshes["Big"].vertices`, "depth": 1}, check: func(t *testing.T, r reply) {
			if n := strings.Count(r.text, `"$ref"`); n != 3000 {
				t.Errorf("got %d of 3000 vertices", n)
			}
			if !strings.Contains(r.text, `vertices[2999]`) {
				t.Error("last vertex missing")
			}
		}},
		// Over the 4 MB tool limit but well under the bridge's: before, a
		// result this size reached the client whole, as text and as
		// structured content, and one over 16 MB ended the MCP session.
		{name: "a 5 MB result fails, saying how to ask for less", tool: "blender_execute_python", args: map[string]any{"code": `_result = "x" * (5 * 1024 * 1024)`},
			wantErr: "over the 4 MB a tool result may be"},
		{name: "a reply over the bridge's 64 MB fails in the add-on", tool: "blender_execute_python", args: map[string]any{"code": `_result = "x" * (65 * 1024 * 1024)`},
			wantErr: "over the 64 MB limit: ask for less"},
		{name: "and the session is fine after both", tool: "blender_status", check: func(t *testing.T, r reply) {
			if r.json["blender"] == nil {
				t.Errorf("%s", r.text)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.call(tc.tool, tc.args)
			if tc.wantErr != "" {
				if !r.isErr || !strings.Contains(r.text, tc.wantErr) {
					t.Fatalf("want an error with %q, got isError=%v: %.300s", tc.wantErr, r.isErr, r.text)
				}
				return
			}
			if r.isErr {
				t.Fatalf("%.500s", r.text)
			}
			tc.check(t, r)
		})
	}
}
