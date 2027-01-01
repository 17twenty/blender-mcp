package server

import (
	"context"
	"image"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func TestHairGraph(t *testing.T) {
	nodes, links, bsdf, err := hairGraph(hairShading{})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]projNode{}
	for _, n := range nodes {
		byName[n.Name] = n
	}
	if n := byName["Hair Tangent"]; n.Type != "ShaderNodeTangent" || n.Values["uv_map"] != "HairUV" || n.Values["direction_type"] != "UV_MAP" {
		t.Errorf("tangent node = %+v, want UV_MAP tangent on HairUV", n)
	}
	if byName["Hair Strand"].Values["attribute_name"] != "hair_strand" || byName["Hair Root Tip"].Values["attribute_name"] != "hair_root_tip" {
		t.Errorf("attribute nodes do not read the groom's attributes: %+v", byName)
	}
	into := map[string]string{}
	for _, l := range links {
		if l.To == "Hair BSDF" {
			into[l.In] = l.From
		}
	}
	for in, from := range map[string]string{"Base Color": "Hair Colour", "Roughness": "Hair Strand Roughness", "Tangent": "Hair Tangent"} {
		if into[in] != from {
			t.Errorf("BSDF %s fed by %q, want %q", in, into[in], from)
		}
	}
	if bsdf[`inputs["Anisotropic"].default_value`] != 0.9 || bsdf[`inputs["Anisotropic Rotation"].default_value`] != 0.0 {
		t.Errorf("bsdf values = %v", bsdf)
	}
	lv := byName["Hair Length Value"].Values
	if lv[`inputs["To Min"].default_value`] != 0.7 || lv[`inputs["To Max"].default_value`] != 1.1 {
		t.Errorf("root-to-tip shade = %v, want 0.7 at the root to 1.1 at the tip", lv)
	}
	for _, bad := range []hairShading{{BaseColor: []float64{1, 0}}, {Roughness: ptr(1.5)}, {StrandVariation: ptr(-0.1)}, {TipValue: ptr(3.0)}} {
		if _, _, _, err := hairGraph(bad); err == nil {
			t.Errorf("hairGraph(%+v) accepted bad shading", bad)
		}
	}
}

// lumaGrid is an image's brightness, 0-1, row 0 at the top.
func lumaGrid(img image.Image) [][]float64 {
	b := img.Bounds()
	g := make([][]float64, b.Dy())
	for y := range g {
		g[y] = make([]float64, b.Dx())
		for x := range g[y] {
			r, gg, bb, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			g[y][x] = (0.2126*float64(r) + 0.7152*float64(gg) + 0.0722*float64(bb)) / 65535
		}
	}
	return g
}

// highlightShape measures the key light's highlight: on the 3x3-blurred
// image, the pixels above half the peak, their spread across the image
// (sx, across the hanging strands) and down it (sy, along them).
func highlightShape(l [][]float64) (sx, sy float64, n int) {
	h, w := len(l), len(l[0])
	bl := make([][]float64, h)
	peak := 0.0
	for y := range bl {
		bl[y] = make([]float64, w)
		for x := range bl[y] {
			s, c := 0.0, 0
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					if yy, xx := y+dy, x+dx; yy >= 0 && yy < h && xx >= 0 && xx < w {
						s += l[yy][xx]
						c++
					}
				}
			}
			bl[y][x] = s / float64(c)
			peak = max(peak, bl[y][x])
		}
	}
	var xs, ys []float64
	for y := range bl {
		for x := range bl[y] {
			if bl[y][x] >= peak/2 {
				xs, ys = append(xs, float64(x)), append(ys, float64(y))
			}
		}
	}
	return stddev(xs), stddev(ys), len(xs)
}

func stddev(v []float64) float64 {
	m := 0.0
	for _, x := range v {
		m += x
	}
	m /= float64(len(v))
	s := 0.0
	for _, x := range v {
		s += (x - m) * (x - m)
	}
	return math.Sqrt(s / float64(len(v)))
}

// neighbourContrast is the median relative brightness step between
// horizontal neighbours (across the strands) and vertical ones (along
// them), over pixels that show lit hair.
func neighbourContrast(l [][]float64) (across, along float64) {
	var a, b []float64
	for y := 0; y+1 < len(l); y++ {
		for x := 0; x+1 < len(l[y]); x++ {
			p := l[y][x]
			if p < 0.02 {
				continue
			}
			a = append(a, math.Abs(l[y][x+1]-p)/p)
			b = append(b, math.Abs(l[y+1][x]-p)/p)
		}
	}
	med := func(v []float64) float64 {
		if len(v) == 0 {
			return 0
		}
		sort.Float64s(v)
		return v[len(v)/2]
	}
	return med(a), med(b)
}

// TestHairShading renders a groom on a small sphere head under one key
// light, from behind, in headless Cycles:
//   - with shading, the highlight is a band stretched across the strands
//     (wide, short), where a plain Principled material gives a rounder
//     spot;
//   - per-strand variation makes neighbouring strands differ more than
//     the same material with the variation turned off, and more than
//     neighbouring pixels along one strand do.
func TestHairShading(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()
	if d := os.Getenv("HAIRSHADE_KEEP"); d != "" {
		dir = d
	}
	for _, o := range []string{"Cube", "Camera", "Light"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.view_settings", "values": map[string]any{"view_transform": "Standard", "look": "None"}})
	s.must("blender_set_render_settings", map[string]any{"engine": "CYCLES", "samples": 16, "resolution_x": 96, "resolution_y": 96, "resolution_percentage": 100})
	s.must("blender_set_world", map[string]any{"color": []float64{0, 0, 0}, "strength": 0})
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Head", "size": 0.1})
	s.must("blender_create_material", map[string]any{"name": "Scalp", "color": []float64{0.02, 0.015, 0.01}})
	s.must("blender_assign_material", map[string]any{"object": "Head", "material": "Scalp"})
	s.must("blender_create_light", map[string]any{"type": "POINT", "name": "Key", "location": []float64{0, 0.35, 0.45}, "energy": 10, "size": 0.02})
	s.must("blender_create_camera", map[string]any{"name": "Back", "location": []float64{0, 0.55, 0.12}, "look_at": []float64{0, 0, 0}, "lens": 60})
	// close on the hanging hair behind the head: about 0.4 mm a pixel,
	// so a 1.2 mm strand spans a few pixels
	s.must("blender_create_camera", map[string]any{"name": "Patch", "location": []float64{0, 0.3, -0.06}, "look_at": []float64{0, 0.1, -0.06}, "lens": 200})

	if r := s.call("blender_hair_strands", map[string]any{"name": "Bad", "front_z": 0.03, "side_z": 0.0, "back_z": -0.03, "shading": map[string]any{"roughness": 2}}); !r.isErr {
		t.Errorf("roughness 2 accepted: %s", r.text)
	}
	r := s.must("blender_hair_strands", map[string]any{"name": "Groom", "count": 3000, "segments": 12, "length": 0.12,
		"skull":   map[string]any{"center": []float64{0, 0, 0}, "radii": []float64{0.1, 0.1, 0.1}},
		"front_z": 0.03, "side_z": 0.0, "back_z": -0.03, "part_width": 0.004, "seed": 1,
		"shading": map[string]any{}})
	if r.json["material"] != "Groom Hair" {
		t.Fatalf("material = %v, want the built \"Groom Hair\": %s", r.json["material"], r.text)
	}
	s.must("blender_create_material", map[string]any{"name": "Plain", "color": []float64{0.065, 0.045, 0.03}, "roughness": 0.3})
	// the same shading with no per-strand variation, to isolate it
	s.must("blender_hair_strands", map[string]any{"name": "Flat", "count": 10, "length": 0.05, "front_z": 0.03, "side_z": 0.0, "back_z": -0.03,
		"skull":   map[string]any{"center": []float64{0, 0, 0}, "radii": []float64{0.1, 0.1, 0.1}},
		"shading": map[string]any{"strand_variation": 0, "hue_variation": 0, "roughness_variation": 0}})
	s.must("blender_delete_object", map[string]any{"name": "Flat"})

	render := func(cam, mat string) [][]float64 {
		s.must("blender_assign_material", map[string]any{"object": "Groom", "material": mat})
		return lumaGrid(renderPixels(t, s, cam, filepath.Join(dir, cam+"_"+mat+".png")))
	}
	hx, hy, hn := highlightShape(render("Back", "Groom Hair"))
	px, py, pn := highlightShape(render("Back", "Plain"))
	t.Logf("highlight spread across/along strands: hair shading %.1f/%.1f px (%d px, ratio %.2f); plain %.1f/%.1f px (%d px, ratio %.2f)",
		hx, hy, hn, hx/hy, px, py, pn, px/py)
	if hx/hy < 2.5 || hx/hy < 1.5*(px/py) {
		t.Errorf("hair highlight across/along ratio %.2f, want a band (>= 2.5 and 1.5x plain's %.2f)", hx/hy, px/py)
	}
	va, vl := neighbourContrast(render("Patch", "Groom Hair"))
	fa, fl := neighbourContrast(render("Patch", "Flat Hair"))
	t.Logf("neighbour contrast across/along strands: with variation %.3f/%.3f, without %.3f/%.3f", va, vl, fa, fl)
	if va < 1.3*fa || va < 1.3*vl {
		t.Errorf("per-strand variation: across-strand contrast %.3f, want >= 1.3x no-variation %.3f and along-strand %.3f", va, fa, vl)
	}
}
