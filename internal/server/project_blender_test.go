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

// TestProjectTextureFallback: where a view has nothing to project, the
// material's own colour shows. Off the image (CLIP; EXTEND smeared a face
// close-up's chin down the neck), on the photo's backdrop (the model wider
// than the photo showed white halos), and outside the view's region (a
// turnaround's neighbouring figure).
func TestProjectTextureFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()
	red, grey, green := color.NRGBA{255, 0, 0, 255}, color.NRGBA{230, 230, 230, 255}, color.NRGBA{0, 255, 0, 255}
	blue := color.NRGBA{0, 0, 255, 255}
	// 200x100: red | backdrop grey | the next figure, green
	sheet := image.NewNRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			c := red
			if x >= 100 {
				c = green
			} else if x >= 50 {
				c = grey
			}
			sheet.SetNRGBA(x, y, c)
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
	for _, o := range []string{"Cube", "Light", "Camera"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	s.must("blender_create_object", map[string]any{"type": "cube", "name": "Box", "size": 2})
	s.must("blender_create_material", map[string]any{"name": "Own", "color": []float64{0, 0, 1}})
	s.must("blender_assign_material", map[string]any{"object": "Box", "material": "Own"})
	s.must("blender_add_node", map[string]any{"material": "Own", "type": "ShaderNodeEmission", "name": "Glow"})
	s.must("blender_link_nodes", map[string]any{"material": "Own", "from_node": "Glow", "from_socket": "Emission", "to_node": "Material Output", "to_socket": "Surface"})
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.view_settings", "values": map[string]any{"view_transform": "Standard", "look": "None"}})
	s.must("blender_set_render_settings", map[string]any{"engine": "CYCLES", "samples": 4, "resolution_x": 64, "resolution_y": 64, "resolution_percentage": 100})
	s.must("blender_create_camera", map[string]any{"name": "FrontCam", "location": []float64{0, -10, 0}, "look_at_object": "Box", "ortho_scale": 3})

	shoot := func(name string) image.Image {
		path := filepath.Join(dir, name+".png")
		s.must("blender_render", map[string]any{"camera": "FrontCam", "path": path})
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	glow := func(r reply) {
		s.must("blender_link_nodes", map[string]any{"material": "Own", "from_node": r.json["output_node"], "from_socket": r.json["output_socket"], "to_node": "Glow", "to_socket": "Color"})
	}
	// 0.04 m/px: the 2 m cube spans 50 px. The world origin sits 10 px from
	// the image's top, so the cube's upper part is above the image.
	for _, tc := range []struct {
		name   string
		args   map[string]any
		checks []struct {
			x, y int
			want color.NRGBA
			what string
		}
	}{
		{"backdrop and off-image", map[string]any{"views": []map[string]any{{"view": "FRONT", "origin": []float64{50, 10}}}, "background": []int{230, 230, 230}},
			[]struct {
				x, y int
				want color.NRGBA
				what string
			}{{20, 45, red, "subject"}, {44, 45, blue, "backdrop"}, {32, 16, blue, "above the image"}}},
		// a rerun: the fallback is still the material's blue, read through the first projection
		{"region", map[string]any{"views": []map[string]any{{"view": "FRONT", "origin": []float64{90, 10}, "region": []int{0, 0, 100, 100}}}},
			[]struct {
				x, y int
				want color.NRGBA
				what string
			}{{20, 45, grey, "inside the region"}, {50, 45, blue, "the next figure, outside the region"}}},
		// match: only red photo pixels paint; the backdrop and the green
		// neighbour both fall back, with no region or background given
		// (at 0.02 m/px the 2 m cube spans sheet x 25..125: red, backdrop, green)
		{"match", map[string]any{"scale": 0.02, "views": []map[string]any{{"view": "FRONT", "origin": []float64{75, 10}}}, "match": [][]int{{255, 0, 0}}},
			[]struct {
				x, y int
				want color.NRGBA
				what string
			}{{14, 45, red, "a matching pixel"}, {32, 45, blue, "backdrop grey, not matched"}, {50, 45, blue, "neighbour green, not matched"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"material": "Own", "image": sheetPath, "scale": 0.04}
			for k, v := range tc.args {
				args[k] = v
			}
			glow(s.must("blender_project_texture", args))
			img := shoot(strings.ReplaceAll(tc.name, " ", "_"))
			for _, c := range tc.checks {
				if got := color.NRGBAModel.Convert(img.At(c.x, c.y)).(color.NRGBA); !closeColour(got, c.want, 40) {
					t.Errorf("%s at (%d, %d) is %v, want %v", c.what, c.x, c.y, got, c.want)
				}
			}
		})
	}
}
