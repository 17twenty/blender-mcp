package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// TestRehearsal runs the demo's beats against headless Blender on the real
// model and writes every image to $BLENDER_MCP_REHEARSAL/rehearsal, to be
// looked at before recording. It is a rehearsal, not a regression test: it
// checks only that each call succeeds.
func TestRehearsal(t *testing.T) {
	demo := os.Getenv("BLENDER_MCP_REHEARSAL")
	if demo == "" {
		t.Skip("set BLENDER_MCP_REHEARSAL to the demo directory")
	}
	out := filepath.Join(demo, "rehearsal")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	m := bridge.NewManager(bridge.Config{Mode: bridge.ModeHeadless, Log: testLog{t}})
	defer m.Close()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := New(m, "rehearsal", Options{Python: true}).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "rehearsal"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	shot := 0
	call := func(name string, args map[string]any) string {
		t.Helper()
		start := time.Now()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var text strings.Builder
		for _, c := range res.Content {
			switch c := c.(type) {
			case *mcp.TextContent:
				text.WriteString(c.Text)
			case *mcp.ImageContent:
				shot++
				p := filepath.Join(out, strings.TrimPrefix(name, "blender_")+"-"+itoa(shot)+".png")
				_ = os.WriteFile(p, c.Data, 0o644)
				t.Logf("    image: %s", p)
			}
		}
		if res.IsError {
			t.Fatalf("%s: %s", name, text.String())
		}
		s := text.String()
		t.Logf("%-32s %6.2fs  %.160s", name, time.Since(start).Seconds(), s)
		return s
	}
	_ = json.Valid

	call("blender_new_file", map[string]any{"empty": true})
	call("blender_import", map[string]any{"path": filepath.Join(demo, "camera", "Camera_01_2k.gltf")})
	call("blender_mesh_check", map[string]any{"object": "Camera_01_strap"})
	call("blender_check_game_ready", map[string]any{"objects": []string{"Camera_01", "Camera_01_strap"}})
	call("blender_set_parent", map[string]any{"child": "Camera_01_strap", "parent": "Camera_01"})
	call("blender_set_origin", map[string]any{"name": "Camera_01", "to": "BOTTOM"})
	call("blender_set_transform", map[string]any{"name": "Camera_01", "location": []float64{0, 0, 0.6}, "rotation": []float64{0, 0, -25}, "scale": []float64{10, 10, 10}})
	call("blender_create_object", map[string]any{"type": "CYLINDER", "name": "Plinth", "location": []float64{0, 0, 0.3}, "size": 1.3, "options": map[string]any{"depth": 0.6, "vertices": 64}})
	call("blender_create_object", map[string]any{"type": "PLANE", "name": "Floor", "size": 40})
	call("blender_contact_sheet", map[string]any{"objects": []string{"Camera_01", "Camera_01_strap", "Plinth"}})

	// The strap drape: unparent so the cloth is not dragged by a parent,
	// bake the scale in (cloth simulates in object space), weld, pin to the
	// body, simulate, freeze, parent back.
	call("blender_set_parent", map[string]any{"child": "Camera_01_strap"})
	call("blender_apply_transform", map[string]any{"name": "Camera_01_strap", "location": false})
	call("blender_add_physics", map[string]any{"object": "Camera_01_strap", "type": "CLOTH", "preset": "LEATHER", "weld": true, "pin_near": "Camera_01"})
	call("blender_add_physics", map[string]any{"object": "Plinth", "type": "COLLISION"})
	call("blender_add_physics", map[string]any{"object": "Floor", "type": "COLLISION"})
	call("blender_add_physics", map[string]any{"object": "Camera_01", "type": "COLLISION"})
	call("blender_simulate", map[string]any{"frame_end": 60, "freeze": []string{"Camera_01_strap"}})
	call("blender_set_parent", map[string]any{"child": "Camera_01_strap", "parent": "Camera_01"})
	call("blender_contact_sheet", map[string]any{"objects": []string{"Camera_01", "Camera_01_strap", "Plinth"}})
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}
