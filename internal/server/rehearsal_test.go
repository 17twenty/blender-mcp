package server

import (
	"context"
	"encoding/json"
	"math"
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
	if _, err := New(m, "rehearsal", Options{Python: true, Groups: rehearsalGroups()}).Connect(ctx, st, nil); err != nil {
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

	call("blender_new_file", map[string]any{"empty": true})
	// Beat 1: the agent finds and fetches its own model and lighting.
	call("blender_polyhaven_search", map[string]any{"type": "model", "query": "camera"})
	call("blender_polyhaven_import", map[string]any{"id": "Camera_01", "resolution": "2k"})
	call("blender_check_game_ready", map[string]any{"objects": []string{"Camera_01", "Camera_01_strap"}})

	// Beat 2: stage it.
	call("blender_set_parent", map[string]any{"child": "Camera_01_strap", "parent": "Camera_01"})
	call("blender_set_origin", map[string]any{"name": "Camera_01", "to": "BOTTOM"})
	call("blender_set_transform", map[string]any{"name": "Camera_01", "location": []float64{0, 0, 0.6}, "rotation": []float64{0, 0, -25}, "scale": []float64{10, 10, 10}})
	call("blender_create_object", map[string]any{"type": "CYLINDER", "name": "Plinth", "location": []float64{0, 0, 0.3}, "size": 1.3, "options": map[string]any{"depth": 0.6, "vertices": 64}})
	call("blender_add_modifier", map[string]any{"object": "Plinth", "type": "BEVEL", "settings": map[string]any{"width": 0.03, "segments": 4, "limit_method": "ANGLE"}})
	call("blender_shade", map[string]any{"names": []string{"Plinth"}, "mode": "AUTO", "angle": 35})
	call("blender_polyhaven_search", map[string]any{"type": "texture", "query": "marble"})
	call("blender_polyhaven_import", map[string]any{"id": "marble_01", "resolution": "2k", "apply_to": "Plinth"})
	call("blender_create_object", map[string]any{"type": "PLANE", "name": "Floor", "size": 40})
	call("blender_create_material", map[string]any{"name": "Studio Floor", "color": []float64{0.55, 0.5, 0.45}, "roughness": 0.6})
	call("blender_assign_material", map[string]any{"object": "Floor", "material": "Studio Floor"})

	// Beat 3: look, spot the hovering strap.
	call("blender_contact_sheet", map[string]any{"objects": []string{"Camera_01", "Camera_01_strap", "Plinth"}})

	// Beat 4: drape it with cloth.
	call("blender_set_parent", map[string]any{"child": "Camera_01_strap"})
	call("blender_apply_transform", map[string]any{"name": "Camera_01_strap", "location": false})
	call("blender_add_physics", map[string]any{"object": "Camera_01_strap", "type": "CLOTH", "preset": "LEATHER", "weld": true, "pin_near": "Camera_01"})
	call("blender_add_physics", map[string]any{"object": "Plinth", "type": "COLLISION"})
	call("blender_add_physics", map[string]any{"object": "Floor", "type": "COLLISION"})
	call("blender_add_physics", map[string]any{"object": "Camera_01", "type": "COLLISION"})
	call("blender_simulate", map[string]any{"frame_end": 60, "freeze": []string{"Camera_01_strap"}})
	call("blender_set_parent", map[string]any{"child": "Camera_01_strap", "parent": "Camera_01"})
	call("blender_contact_sheet", map[string]any{"objects": []string{"Camera_01", "Camera_01_strap", "Plinth"}})

	// Beat 5: restyle: oxblood leather.
	call("blender_add_node", map[string]any{"material": "Camera_01_body", "type": "ShaderNodeMixRGB", "name": "Oxblood Tint", "location": []float64{-180, 600}, "inputs": map[string]any{"Color2": []float64{0.32, 0.015, 0.02, 1}, "Fac": 1}, "properties": map[string]any{"blend_type": "SCREEN"}})
	call("blender_link_nodes", map[string]any{"material": "Camera_01_body", "from_node": "Image Texture", "from_socket": "Color", "to_node": "Oxblood Tint", "to_socket": "Color1"})
	call("blender_link_nodes", map[string]any{"material": "Camera_01_body", "from_node": "Oxblood Tint", "from_socket": "Color", "to_node": "Principled BSDF", "to_socket": "Base Color"})

	// Beat 6: split the lens off and rig it on its optical axis; the body's
	// own bone becomes the turntable.
	// The body turned -25° about Z, so the lens's optical axis is the
	// body's -Y turned the same way.
	axis := []float64{-0.4226, -0.9063, 0}
	call("blender_separate", map[string]any{"object": "Camera_01", "materials": []string{"Camera_01_lens_body", "Camera_01_lens"}, "name": "Leica Lens"})
	// The rangefinder windows share the lens's glass material, so they came
	// off too. Split the lens into loose pieces, put the pieces far from
	// the lens back on the body, and rejoin the rest.
	var split struct {
		Parts []struct {
			Name      string    `json:"name"`
			Faces     int       `json:"faces"`
			Center    []float64 `json:"center"`
			Materials []string  `json:"materials"`
		} `json:"parts"`
	}
	if err := json.Unmarshal([]byte(call("blender_separate", map[string]any{"object": "Leica Lens", "by": "LOOSE"})), &split); err != nil {
		t.Fatal(err)
	}
	biggest := split.Parts[0]
	for _, p := range split.Parts {
		if p.Faces > biggest.Faces {
			biggest = p
		}
	}
	// Every lens element is centred on the optical axis; the windows sit
	// off it. Distance from the axis line through the lens's biggest piece.
	offAxis := func(c []float64) float64 {
		d := [3]float64{c[0] - biggest.Center[0], c[1] - biggest.Center[1], c[2] - biggest.Center[2]}
		along := d[0]*axis[0] + d[1]*axis[1] + d[2]*axis[2]
		r := 0.0
		for i := range 3 {
			x := d[i] - along*axis[i]
			r += x * x
		}
		return math.Sqrt(r)
	}
	glassOnly := func(m []string) bool { return len(m) == 1 && m[0] == "Camera_01_lens" }
	var windows, lensParts []string
	for _, p := range split.Parts {
		switch {
		case glassOnly(p.Materials) && offAxis(p.Center) > 0.1:
			windows = append(windows, p.Name)
		case p.Name != "Leica Lens":
			lensParts = append(lensParts, p.Name)
		}
	}
	t.Logf("    windows back on the body: %v; %d lens pieces rejoined", windows, len(lensParts))
	if len(windows) > 0 {
		call("blender_join_objects", map[string]any{"objects": windows, "into": "Camera_01"})
	}
	if len(lensParts) > 0 {
		call("blender_join_objects", map[string]any{"objects": lensParts, "into": "Leica Lens"})
	}

	call("blender_rig_mechanical", map[string]any{"name": "Leica Rig", "parts": []map[string]any{
		{"object": "Camera_01", "bone": "Body", "pivot": "ORIGIN", "axis": "Z"},
		{"object": "Leica Lens", "bone": "Lens", "pivot": "CENTER", "direction": axis, "parent": "Body"},
	}})
	// Unscrew: out with a turn and a half over frames 1-36, hold, back in
	// by 84, so the 96-frame turntable loops.
	lens := func(frame int, spin float64, out float64) {
		call("blender_pose_bone", map[string]any{"armature": "Leica Rig", "bone": "Lens", "spin": spin, "location": []float64{0, out, 0}, "frame": frame})
	}
	lens(1, 0, 0)
	lens(36, -540, 0.6)
	lens(60, -540, 0.6)
	lens(84, 0, 0)
	call("blender_pose_bone", map[string]any{"armature": "Leica Rig", "bone": "Body", "reset": true})
	call("blender_animate", map[string]any{"object": "Leica Rig", "data_path": `pose.bones["Body"].rotation_euler`, "interpolation": "LINEAR",
		"keyframes": []map[string]any{{"frame": 1, "value": []float64{0, 0, 0}}, {"frame": 97, "value": []float64{0, 6.283185, 0}}}})
	call("blender_set_frame", map[string]any{"start": 1, "end": 96, "current": 48})
	call("blender_contact_sheet", map[string]any{"objects": []string{"Camera_01", "Leica Lens", "Camera_01_strap"}, "views": []string{"FRONT", "TOP", "ISO"}})

	// Beat 7: light it, frame it.
	call("blender_polyhaven_search", map[string]any{"type": "hdri", "query": "studio"})
	call("blender_polyhaven_import", map[string]any{"id": "studio_small_09", "resolution": "2k"})
	call("blender_create_camera", map[string]any{"name": "Hero Cam", "location": []float64{3.2, -4.6, 2.3}, "look_at": []float64{0, 0, 0.95}, "lens": 75})
	call("blender_set_camera", map[string]any{"camera": "Hero Cam", "f_stop": 2.8, "focus_object": "Camera_01"})
	call("blender_create_light", map[string]any{"type": "AREA", "name": "Key", "location": []float64{-3, -2.5, 3.5}, "look_at": []float64{0, 0, 0.9}, "energy": 350, "size": 2.5, "color": []float64{1, 0.92, 0.82}})
	call("blender_create_light", map[string]any{"type": "AREA", "name": "Rim", "location": []float64{2.5, 3.5, 2.8}, "look_at": []float64{0, 0, 1}, "energy": 500, "size": 1.5, "color": []float64{0.7, 0.8, 1}})
	call("blender_set_render_settings", map[string]any{"engine": "BLENDER_EEVEE", "resolution_x": 1280, "resolution_y": 720, "samples": 32})
	call("blender_render", map[string]any{"path": filepath.Join(out, "hero-frame48.png")})
	call("blender_set_frame", map[string]any{"current": 1})
	call("blender_render", map[string]any{"path": filepath.Join(out, "hero-frame1.png")})
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func rehearsalGroups() map[string]bool {
	g, _ := ParseGroups("all,assets")
	return g
}
