package server

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProjectTexturePixels projects a three-view sheet onto a cube and
// renders each view flat (emission only, Standard view transform), then
// reads the pixels. Each view's region is split into two colours, so a
// view that is mirrored, or that lands on the wrong face, shows up.
func TestProjectTexturePixels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()

	// 300x100: front | left side | back, each 100 px wide, each split in
	// two halves. With 0.04 m/px a 2 m cube spans 50 px about the centres.
	halves := [3][2]color.NRGBA{
		{{255, 0, 0, 255}, {255, 255, 0, 255}}, // front: red | yellow
		{{0, 255, 0, 255}, {255, 0, 255, 255}}, // left: green | magenta
		{{0, 0, 255, 255}, {0, 255, 255, 255}}, // back: blue | cyan
	}
	sheet := image.NewNRGBA(image.Rect(0, 0, 300, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 300; x++ {
			sheet.SetNRGBA(x, y, halves[x/100][(x%100)/50])
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, sheet); err != nil {
		t.Fatal(err)
	}
	sheetPath := filepath.Join(dir, "sheet.png")
	if err := os.WriteFile(sheetPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// A headless session opens Blender's default scene, whose 2 m Cube sits
	// exactly where Box goes. Left in, Cycles shaded the two coincident
	// surfaces together and the back view showed the front image.
	for _, o := range []string{"Cube", "Light", "Camera"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	s.must("blender_create_object", map[string]any{"type": "cube", "name": "Box", "size": 2})
	s.must("blender_create_material", map[string]any{"name": "Sheet"})
	s.must("blender_assign_material", map[string]any{"object": "Box", "material": "Sheet"})
	views := []map[string]any{
		{"view": "FRONT", "origin": []float64{50, 50}},
		{"view": "LEFT", "origin": []float64{150, 50}},
		{"view": "BACK", "origin": []float64{250, 50}},
	}
	r := s.must("blender_project_texture", map[string]any{"material": "Sheet", "image": sheetPath, "scale": 0.04, "views": views})
	// Flat colour: the projection straight into an emission surface.
	s.must("blender_add_node", map[string]any{"material": "Sheet", "type": "ShaderNodeEmission", "name": "Glow"})
	s.must("blender_link_nodes", map[string]any{"material": "Sheet", "from_node": r.json["output_node"], "from_socket": r.json["output_socket"], "to_node": "Glow", "to_socket": "Color"})
	s.must("blender_link_nodes", map[string]any{"material": "Sheet", "from_node": "Glow", "from_socket": "Emission", "to_node": "Material Output", "to_socket": "Surface"})
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.view_settings", "values": map[string]any{"view_transform": "Standard", "look": "None"}})
	s.must("blender_set_render_settings", map[string]any{"engine": "CYCLES", "samples": 4, "resolution_x": 64, "resolution_y": 64, "resolution_percentage": 100})

	for _, tc := range []struct {
		camera      string
		location    []float64
		left, right color.NRGBA
	}{
		{"FrontCam", []float64{0, -10, 0}, halves[0][0], halves[0][1]},
		{"LeftCam", []float64{-10, 0, 0}, halves[1][0], halves[1][1]},
		{"BackCam", []float64{0, 10, 0}, halves[2][0], halves[2][1]},
	} {
		t.Run(tc.camera, func(t *testing.T) {
			s.must("blender_create_camera", map[string]any{"name": tc.camera, "location": tc.location, "look_at_object": "Box", "ortho_scale": 3})
			path := filepath.Join(dir, tc.camera+".png")
			s.must("blender_render", map[string]any{"camera": tc.camera, "path": path})
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			// The cube spans x 11-53 of 64: sample each half's middle.
			for _, p := range []struct {
				x    int
				want color.NRGBA
				side string
			}{{20, tc.left, "left"}, {44, tc.right, "right"}} {
				got := color.NRGBAModel.Convert(img.At(p.x, 32)).(color.NRGBA)
				if !closeColour(got, p.want, 40) {
					t.Errorf("%s half at (%d, 32) is %v, want %v (see %s)", p.side, p.x, got, p.want, path)
				}
			}
		})
	}

	// Rerunning replaces this tool's nodes rather than piling up copies.
	before := countProj(s.must("blender_list_nodes", map[string]any{"material": "Sheet"}))
	s.must("blender_project_texture", map[string]any{"material": "Sheet", "image": sheetPath, "scale": 0.04, "views": views})
	if after := countProj(s.must("blender_list_nodes", map[string]any{"material": "Sheet"})); after != before || before == 0 {
		t.Errorf("projection nodes went from %d to %d on a rerun", before, after)
	}
}

func closeColour(a, b color.NRGBA, tol int) bool {
	d := func(x, y uint8) int {
		if x > y {
			return int(x - y)
		}
		return int(y - x)
	}
	return d(a.R, b.R) <= tol && d(a.G, b.G) <= tol && d(a.B, b.B) <= tol
}

func countProj(r reply) int {
	n := 0
	nodes, _ := r.json["nodes"].([]any)
	for _, x := range nodes {
		if m, ok := x.(map[string]any); ok {
			if name, _ := m["name"].(string); strings.HasPrefix(name, projPrefix) {
				n++
			}
		}
	}
	return n
}
