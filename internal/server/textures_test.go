package server

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/17twenty/blender-mcp/internal/polyhaven"
)

var (
	texRed   = color.NRGBA{200, 30, 30, 255}
	texGreen = color.NRGBA{30, 200, 30, 255}
	texBlue  = color.NRGBA{30, 30, 200, 255}
)

// paint makes a w x h image where f picks each pixel's colour; u runs
// left to right and v top to bottom, both 0-1.
func paint(w, h int, f func(u, v float64) color.Color) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, f((float64(x)+0.5)/float64(w), (float64(y)+0.5)/float64(h)))
		}
	}
	return img
}

func savePNG(t *testing.T, path string, img image.Image) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func grey(v uint8) func(u, v float64) color.Color {
	return func(float64, float64) color.Color { return color.Gray{v} }
}

// halves is red on the left half, green on the right.
func halves(u, _ float64) color.Color {
	if u < 0.5 {
		return texRed
	}
	return texGreen
}

// fakePolyHaven serves one texture, "brick", with the maps given, as JPEG.
func fakePolyHaven(t *testing.T, maps map[string]image.Image) *polyhaven.Client {
	t.Helper()
	blobs := map[string][]byte{}
	for k, img := range maps {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
			t.Fatal(err)
		}
		blobs[k] = b.Bytes()
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/info/brick":
			json.NewEncoder(w).Encode(map[string]any{"name": "Brick", "type": 1, "authors": map[string]any{"Test": "All"}})
		case r.URL.Path == "/files/brick":
			files := map[string]any{}
			for k, b := range blobs {
				sum := md5.Sum(b)
				files[k] = map[string]any{"1k": map[string]any{"jpg": map[string]any{
					"url": "https://" + r.Host + "/dl/" + k + ".jpg", "size": len(b), "md5": hex.EncodeToString(sum[:]),
				}}}
			}
			json.NewEncoder(w).Encode(files)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			w.Write(blobs[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/dl/"), ".jpg")])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return &polyhaven.Client{API: srv.URL, UserAgent: "test", Cache: t.TempDir(), HTTP: srv.Client(), Hosts: map[string]bool{u.Hostname(): true}}
}

// renderPixels renders camera and returns the image.
func renderPixels(t *testing.T, s *session, camera, path string) image.Image {
	t.Helper()
	s.must("blender_render", map[string]any{"camera": camera, "path": path})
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

func at(img image.Image, fx, fy float64) color.NRGBA {
	b := img.Bounds()
	return color.NRGBAModel.Convert(img.At(b.Min.X+int(fx*float64(b.Dx())), b.Min.Y+int(fy*float64(b.Dy())))).(color.NRGBA)
}

// TestTextures covers the Phase 4 cases end to end, each with a check on
// rendered pixels or on the exported file's bytes:
//   - colour, roughness, metallic, normal and alpha maps from files, with
//     non-colour data where it belongs;
//   - a Poly Haven texture applied to an existing object, keeping its other
//     material slots;
//   - automatic UVs when an object has none;
//   - procedural textures through nodes;
//   - textures embedded in an exported GLB, read back from its buffer.
func TestTextures(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	ph := fakePolyHaven(t, map[string]image.Image{
		"Diffuse": paint(64, 64, halves), "Rough": paint(64, 64, grey(200)), "nor_gl": paint(64, 64, func(_, _ float64) color.Color { return color.NRGBA{128, 128, 255, 255} }),
	})
	groups := map[string]bool{}
	for _, g := range Groups {
		groups[g.Name] = true
	}
	s := newSessionWith(t, ctx, Options{Python: true, Groups: groups, PolyHaven: ph})
	dir := t.TempDir()
	if d := os.Getenv("TEXTURES_KEEP"); d != "" {
		dir = d // keep the renders to look at
	}
	for _, o := range []string{"Cube", "Light", "Camera"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	base := savePNG(t, filepath.Join(dir, "base.png"), paint(64, 64, halves))
	rough := savePNG(t, filepath.Join(dir, "rough.png"), paint(64, 64, grey(128)))
	metal := savePNG(t, filepath.Join(dir, "metal.png"), paint(64, 64, grey(128)))
	normal := savePNG(t, filepath.Join(dir, "normal.png"), paint(64, 64, func(_, _ float64) color.Color { return color.NRGBA{128, 128, 255, 255} }))
	// A separate greyscale mask: opaque in the top half of the image only.
	alpha := savePNG(t, filepath.Join(dir, "alpha.png"), paint(64, 64, func(_, v float64) color.Color {
		if v < 0.5 {
			return color.Gray{255}
		}
		return color.Gray{0}
	}))

	// Flat, even light: a white world and a Standard view, so a diffuse
	// surface renders close to its albedo; a top-down ortho camera.
	one := 1.0
	s.must("blender_set_world", map[string]any{"color": []float64{1, 1, 1}, "strength": one})
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.view_settings", "values": map[string]any{"view_transform": "Standard", "look": "None"}})
	s.must("blender_set_render_settings", map[string]any{"engine": "CYCLES", "samples": 16, "resolution_x": 64, "resolution_y": 64, "resolution_percentage": 100, "film_transparent": true})

	t.Run("maps from files", func(t *testing.T) {
		// The primitive plane has UVs that follow X and Y, so image left is
		// world -X and image top is world +Y: render left and top.
		s.must("blender_create_object", map[string]any{"type": "PLANE", "name": "Panel", "size": 2})
		s.must("blender_create_camera", map[string]any{"name": "Top", "location": []float64{0, 0, 10}, "look_at_object": "Panel", "ortho_scale": 2})
		s.must("blender_create_material", map[string]any{"name": "Painted", "specular": 0.0})
		s.must("blender_assign_material", map[string]any{"object": "Panel", "material": "Painted"})
		nodes := map[string]string{}
		for _, m := range []struct{ file, input string }{{base, "Base Color"}, {rough, "Roughness"}, {metal, "Metallic"}, {normal, "Normal"}, {alpha, "Alpha"}} {
			r := s.must("blender_add_texture", map[string]any{"material": "Painted", "image": m.file, "input": m.input})
			nodes[m.input], _ = r.json["node"].(string)
		}

		// Colour space: only the colour map is sRGB.
		for file, want := range map[string]string{"base.png": "sRGB", "rough.png": "Non-Color", "metal.png": "Non-Color", "normal.png": "Non-Color", "alpha.png": "Non-Color"} {
			r := s.must("blender_get", map[string]any{"path": `bpy.data.images["` + file + `"].colorspace_settings`, "props": []string{"name"}})
			if r.json["name"] != want {
				t.Errorf("%s colour space %v, want %s", file, r.json["name"], want)
			}
		}
		// Wiring: the normal map goes through a Normal Map node, and the
		// greyscale mask's Color (not its Alpha, which is 1) drives Alpha.
		links := s.must("blender_list_nodes", map[string]any{"material": "Painted"}).text
		for _, w := range []string{`"to_node":"Principled BSDF","to_socket":"Normal"`, `"from_node":"` + nodes["Alpha"] + `","from_socket":"Color","to_node":"Principled BSDF","to_socket":"Alpha"`} {
			if !strings.Contains(links, w) {
				t.Errorf("missing link %s in %s", w, links)
			}
		}

		// Through the BSDF: red on the left, green on the right, only the
		// top half opaque.
		img := renderPixels(t, s, "Top", filepath.Join(dir, "maps.png"))
		tl, tr, bl := at(img, 0.25, 0.25), at(img, 0.75, 0.25), at(img, 0.25, 0.75)
		if int(tl.R) < int(tl.G)+60 || int(tr.G) < int(tr.R)+60 {
			t.Errorf("want red top-left and green top-right, got %v and %v", tl, tr)
		}
		if tl.A < 240 || bl.A > 15 {
			t.Errorf("want the top opaque and the bottom transparent (alpha mask), got alpha %d and %d", tl.A, bl.A)
		}

		// Non-colour data, seen in pixels: each map wired straight to an
		// emission. A file value of 128 read as data is linear 0.5, which
		// the Standard view shows as 188; read as sRGB it would show 128.
		s.must("blender_add_node", map[string]any{"material": "Painted", "type": "ShaderNodeEmission", "name": "Probe"})
		s.must("blender_link_nodes", map[string]any{"material": "Painted", "from_node": "Probe", "from_socket": "Emission", "to_node": "Material Output", "to_socket": "Surface"})
		for _, p := range []struct {
			input string
			want  color.NRGBA
		}{
			{"Roughness", color.NRGBA{188, 188, 188, 255}},
			{"Metallic", color.NRGBA{188, 188, 188, 255}},
			{"Normal", color.NRGBA{188, 188, 255, 255}},
			{"Base Color", texRed}, // sRGB in, sRGB out: unchanged
		} {
			s.must("blender_link_nodes", map[string]any{"material": "Painted", "from_node": nodes[p.input], "from_socket": "Color", "to_node": "Probe", "to_socket": "Color"})
			got := at(renderPixels(t, s, "Top", filepath.Join(dir, "probe.png")), 0.25, 0.25)
			if !closeColour(got, p.want, 12) {
				t.Errorf("%s map shows %v, want %v: wrong colour space", p.input, got, p.want)
			}
		}
		s.must("blender_link_nodes", map[string]any{"material": "Painted", "from_node": "Principled BSDF", "from_socket": "BSDF", "to_node": "Material Output", "to_socket": "Surface"})
	})

	t.Run("textures embedded in the GLB", func(t *testing.T) {
		glb := filepath.Join(dir, "panel.glb")
		s.must("blender_export_gltf", map[string]any{"path": glb, "objects": []string{"Panel"}})
		doc, bin := glbChunks(t, glb)
		var g struct {
			Images []struct {
				BufferView *int   `json:"bufferView"`
				MimeType   string `json:"mimeType"`
				URI        string `json:"uri"`
			} `json:"images"`
			Textures []struct {
				Source int `json:"source"`
			} `json:"textures"`
			BufferViews []struct {
				Offset int `json:"byteOffset"`
				Length int `json:"byteLength"`
			} `json:"bufferViews"`
			Materials []struct {
				PBR struct {
					Base *struct {
						Index int `json:"index"`
					} `json:"baseColorTexture"`
					MR *struct {
						Index int `json:"index"`
					} `json:"metallicRoughnessTexture"`
				} `json:"pbrMetallicRoughness"`
				Normal *struct {
					Index int `json:"index"`
				} `json:"normalTexture"`
				AlphaMode string `json:"alphaMode"`
			} `json:"materials"`
		}
		if err := json.Unmarshal(doc, &g); err != nil {
			t.Fatal(err)
		}
		if len(g.Materials) != 1 || g.Materials[0].PBR.Base == nil || g.Materials[0].PBR.MR == nil || g.Materials[0].Normal == nil {
			t.Fatalf("want base colour, metallic-roughness and normal textures: %.600s", doc)
		}
		if g.Materials[0].AlphaMode == "" || g.Materials[0].AlphaMode == "OPAQUE" {
			t.Errorf("the alpha mask was dropped: alphaMode %q", g.Materials[0].AlphaMode)
		}
		for i, im := range g.Images {
			if im.BufferView == nil || im.URI != "" {
				t.Errorf("image %d is not embedded: %+v", i, im)
			}
		}
		// Decode the base colour image from the GLB's own buffer.
		im := g.Images[g.Textures[g.Materials[0].PBR.Base.Index].Source]
		bv := g.BufferViews[*im.BufferView]
		pic, _, err := image.Decode(bytes.NewReader(bin[bv.Offset : bv.Offset+bv.Length]))
		if err != nil {
			t.Fatalf("embedded base colour image (%s): %v", im.MimeType, err)
		}
		if l, r := at(pic, 0.25, 0.25), at(pic, 0.75, 0.25); !closeColour(l, texRed, 8) || !closeColour(r, texGreen, 8) {
			t.Errorf("embedded base colour is %v | %v, want red | green", l, r)
		}
	})

	t.Run("automatic UVs", func(t *testing.T) {
		// A quad from create_mesh has no UVs. Without them every sample
		// reads one texel, so the plane would render one flat colour.
		s.must("blender_create_mesh", map[string]any{"name": "Bare", "location": []float64{4, 0, 0}, "vertices": [][]float64{{-1, -1, 0}, {1, -1, 0}, {1, 1, 0}, {-1, 1, 0}}, "faces": [][]int{{0, 1, 2, 3}}})
		s.must("blender_create_material", map[string]any{"name": "BareMat", "specular": 0.0})
		s.must("blender_assign_material", map[string]any{"object": "Bare", "material": "BareMat"})
		r := s.must("blender_add_texture", map[string]any{"material": "BareMat", "image": base})
		if !strings.Contains(r.text, `"uv_unwrapped":["Bare"]`) {
			t.Errorf("want Bare reported as unwrapped: %s", r.text)
		}
		s.must("blender_create_camera", map[string]any{"name": "TopBare", "location": []float64{4, 0, 10}, "look_at_object": "Bare", "ortho_scale": 2})
		img := renderPixels(t, s, "TopBare", filepath.Join(dir, "bare.png"))
		if !hasBoth(img, texRed, texGreen) {
			t.Errorf("want both halves of the texture on the unwrapped quad (see %s)", filepath.Join(dir, "bare.png"))
		}
	})

	t.Run("procedural texture through nodes", func(t *testing.T) {
		s.must("blender_create_object", map[string]any{"type": "PLANE", "name": "Checker", "size": 2, "location": []float64{-4, 0, 0}})
		s.must("blender_create_material", map[string]any{"name": "Checks"})
		s.must("blender_assign_material", map[string]any{"object": "Checker", "material": "Checks"})
		s.must("blender_add_node", map[string]any{"material": "Checks", "type": "ShaderNodeTexChecker", "name": "Board", "inputs": map[string]any{"Scale": 2.0, "Color1": []float64{1, 0, 0, 1}, "Color2": []float64{0, 0, 1, 1}}})
		s.must("blender_add_node", map[string]any{"material": "Checks", "type": "ShaderNodeEmission", "name": "Glow"})
		s.must("blender_link_nodes", map[string]any{"material": "Checks", "from_node": "Board", "from_socket": "Color", "to_node": "Glow", "to_socket": "Color"})
		s.must("blender_link_nodes", map[string]any{"material": "Checks", "from_node": "Glow", "from_socket": "Emission", "to_node": "Material Output", "to_socket": "Surface"})
		s.must("blender_create_camera", map[string]any{"name": "TopChecker", "location": []float64{-4, 0, 10}, "look_at_object": "Checker", "ortho_scale": 2})
		img := renderPixels(t, s, "TopChecker", filepath.Join(dir, "checker.png"))
		if !hasBoth(img, color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 0, 255, 255}) {
			t.Errorf("want red and blue checks (see %s)", filepath.Join(dir, "checker.png"))
		}
	})

	t.Run("Poly Haven texture keeps the other slots", func(t *testing.T) {
		// Two quads, no UVs; face 1 uses slot 1, which must survive.
		s.must("blender_create_mesh", map[string]any{"name": "Shelf", "location": []float64{0, 4, 0},
			"vertices": [][]float64{{-1, -1, 0}, {0, -1, 0}, {0, 1, 0}, {-1, 1, 0}, {1, -1, 0}, {1, 1, 0}},
			"faces":    [][]int{{0, 1, 2, 3}, {1, 4, 5, 2}}})
		s.must("blender_create_material", map[string]any{"name": "Old0"})
		s.must("blender_create_material", map[string]any{"name": "Keep1", "color": []float64{0.05, 0.05, 0.8}, "specular": 0.0})
		s.must("blender_assign_material", map[string]any{"object": "Shelf", "material": "Old0"})
		s.must("blender_assign_material", map[string]any{"object": "Shelf", "material": "Keep1", "slot": 1})
		s.must("blender_set", map[string]any{"path": `bpy.data.objects["Shelf"].data.polygons[1]`, "values": map[string]any{"material_index": 1}})

		r := s.must("blender_polyhaven_import", map[string]any{"id": "brick", "resolution": "1k", "apply_to": "Shelf"})
		info := s.must("blender_get_object_info", map[string]any{"name": "Shelf"})
		mats, _ := info.json["materials"].([]any)
		if len(mats) != 2 || mats[0] != r.json["material"] || mats[1] != "Keep1" {
			t.Errorf("want slots [%v Keep1], got %v", r.json["material"], mats)
		}
		uvs := s.must("blender_get", map[string]any{"path": `bpy.data.objects["Shelf"].data.uv_layers`, "depth": 1})
		if !strings.Contains(uvs.text, "$ref") {
			t.Errorf("Shelf was not unwrapped: %s", uvs.text)
		}
		s.must("blender_create_camera", map[string]any{"name": "TopShelf", "location": []float64{0, 4, 10}, "look_at_object": "Shelf", "ortho_scale": 2})
		img := renderPixels(t, s, "TopShelf", filepath.Join(dir, "shelf.png"))
		// Right quad: Keep1's blue. Left quad: the brick's red and green.
		if right := at(img, 0.75, 0.5); int(right.B) < int(right.R)+60 {
			t.Errorf("the kept slot's quad is %v, want blue", right)
		}
		left := image.NewNRGBA(image.Rect(0, 0, 32, 64))
		for y := 0; y < 64; y++ {
			for x := 0; x < 32; x++ {
				left.Set(x, y, img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y))
			}
		}
		if !hasBoth(left, texRed, texGreen) {
			t.Errorf("the Poly Haven quad lacks its texture (see %s)", filepath.Join(dir, "shelf.png"))
		}
	})
}

// hasBoth reports whether img has pixels near both a and b in hue: each
// channel's ordering matches, with a 40-level margin.
func hasBoth(img image.Image, a, b color.NRGBA) bool {
	like := func(p, c color.NRGBA) bool {
		dom := func(x color.NRGBA) int {
			switch {
			case x.R >= x.G && x.R >= x.B:
				return 0
			case x.G >= x.B:
				return 1
			}
			return 2
		}
		ch := []uint8{p.R, p.G, p.B}
		d := dom(c)
		for i, v := range ch {
			if i != d && int(ch[d]) < int(v)+40 {
				return false
			}
		}
		return p.A > 200 && dom(p) == d
	}
	var sa, sb bool
	bd := img.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			p := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			sa = sa || like(p, a)
			sb = sb || like(p, b)
		}
	}
	return sa && sb
}

// glbChunks is a GLB's JSON and BIN chunks.
func glbChunks(t *testing.T, path string) (doc, bin []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 20 || string(data[:4]) != "glTF" {
		t.Fatalf("%s is not a GLB", path)
	}
	for off := 12; off+8 <= len(data); {
		n := int(binary.LittleEndian.Uint32(data[off:]))
		kind := string(data[off+4 : off+8])
		body := data[off+8 : off+8+n]
		switch kind {
		case "JSON":
			doc = body
		case "BIN\x00":
			bin = body
		}
		off += 8 + n
	}
	return doc, bin
}
