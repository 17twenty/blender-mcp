package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// glbColors reads a .glb and returns, per mesh name, the COLOR_n attribute
// names of its first primitive with the first RGB value of each.
func glbColors(t *testing.T, path string) map[string]map[string][]float64 {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 20 || string(b[:4]) != "glTF" {
		t.Fatalf("%s is not a GLB", path)
	}
	jl := binary.LittleEndian.Uint32(b[12:16])
	if string(b[16:20]) != "JSON" {
		t.Fatalf("%s: first chunk is not JSON", path)
	}
	var doc struct {
		Meshes []struct {
			Name       string `json:"name"`
			Primitives []struct {
				Attributes map[string]int `json:"attributes"`
			} `json:"primitives"`
		} `json:"meshes"`
		Accessors []struct {
			BufferView    int  `json:"bufferView"`
			ByteOffset    int  `json:"byteOffset"`
			ComponentType int  `json:"componentType"`
			Normalized    bool `json:"normalized"`
		} `json:"accessors"`
		BufferViews []struct {
			ByteOffset int `json:"byteOffset"`
		} `json:"bufferViews"`
	}
	if err := json.Unmarshal(b[20:20+jl], &doc); err != nil {
		t.Fatal(err)
	}
	var bin []byte
	if rest := b[20+jl:]; len(rest) >= 8 && string(rest[4:8]) == "BIN\x00" {
		bin = rest[8 : 8+binary.LittleEndian.Uint32(rest[:4])]
	}
	out := map[string]map[string][]float64{}
	for _, m := range doc.Meshes {
		cols := map[string][]float64{}
		if len(m.Primitives) > 0 {
			for k, ai := range m.Primitives[0].Attributes {
				if !strings.HasPrefix(k, "COLOR_") {
					continue
				}
				a := doc.Accessors[ai]
				off := doc.BufferViews[a.BufferView].ByteOffset + a.ByteOffset
				var rgb []float64
				for c := range 3 {
					switch a.ComponentType {
					case 5126:
						rgb = append(rgb, float64(math.Float32frombits(binary.LittleEndian.Uint32(bin[off+4*c:]))))
					case 5123:
						rgb = append(rgb, float64(binary.LittleEndian.Uint16(bin[off+2*c:]))/65535)
					case 5121:
						rgb = append(rgb, float64(bin[off+c])/255)
					}
				}
				cols[k] = rgb
			}
		}
		out[m.Name] = cols
	}
	return out
}

// TestPaintRegionGLTF: a paint_region mask must not reach a default glTF
// export (vertex_colors true) as a colour attribute: viewers multiply
// COLOR_0 into base colour, darkening everything outside the mask. A mesh's
// own vertex colours still export, and stay its active/render colours.
func TestPaintRegionGLTF(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	// Bare: no material, no colours. Mat: a material that ignores vertex
	// colours. Tinted: no material, its own red CORNER colours "Col".
	// TintedMat: a material and "Col" wired into Base Color.
	py(s, `def cube(name, x):
    bpy.ops.mesh.primitive_cube_add(size=1, location=(x, 0, 0))
    o = bpy.context.active_object
    o.name = o.data.name = name
    o.data.materials.clear()
    return o
cube("Bare", 0)
m = bpy.data.materials.new("PlainMat")
cube("Mat", 2).data.materials.append(m)
for name, x in (("Tinted", 4), ("TintedMat", 6)):
    o = cube(name, x)
    ca = o.data.color_attributes.new("Col", "BYTE_COLOR", "CORNER")
    for d in ca.data:
        d.color = (1, 0, 0, 1)
    o.data.color_attributes.active_color = ca
    o.data.color_attributes.render_color_index = 0
m = bpy.data.materials.new("TintMat")
t = m.node_tree
vc = t.nodes.new("ShaderNodeVertexColor")
vc.layer_name = "Col"
t.links.new(vc.outputs["Color"], t.nodes["Principled BSDF"].inputs["Base Color"])
bpy.data.objects["TintedMat"].data.materials.append(m)
_result = 0`, nil)
	names := []string{"Bare", "Mat", "Tinted", "TintedMat"}
	for _, n := range names {
		s.must("blender_paint_region", map[string]any{"object": n, "regions": []map[string]any{
			{"center": []float64{0.5 + 2*float64(len(n)%4), 0, 0}, "radius": 0.8}}})
	}

	type st struct {
		Attrs  []string `json:"attrs"`
		Active string   `json:"active"`
		Render string   `json:"render"`
	}
	state := func() map[string]st {
		var out map[string]st
		py(s, `_result = {}
for n in ("Bare", "Mat", "Tinted", "TintedMat"):
    c = bpy.data.objects[n].data.color_attributes
    _result[n] = {"attrs": [a.name for a in c],
        "active": c.active_color.name if c.active_color else "",
        "render": c[c.render_color_index].name if c.render_color_index >= 0 else ""}`, &out)
		return out
	}
	before := state()
	for _, n := range names {
		if !contains(before[n].Attrs, "Paint Mask") {
			t.Fatalf("%s: no mask painted: %+v", n, before[n])
		}
	}
	for _, n := range []string{"Tinted", "TintedMat"} {
		if before[n].Active != "Col" || before[n].Render != "Col" {
			t.Errorf("%s: painting the mask took over the active/render colour: %+v, want Col for both", n, before[n])
		}
	}

	// Wired: the mask wired into a material through the Mix node. The
	// exporter does not follow a Color Attribute node through a Mix, so the
	// mask does not export here either (measured on Blender 5.3.1).
	py(s, `bpy.ops.mesh.primitive_cube_add(size=1, location=(8, 0, 0))
o = bpy.context.active_object
o.name = o.data.name = "Wired"
o.data.materials.clear()
o.data.materials.append(bpy.data.materials.new("WiredMat"))
_result = 0`, nil)
	s.must("blender_paint_region", map[string]any{"object": "Wired", "material": "WiredMat", "color": []float64{0, 0, 1},
		"regions": []map[string]any{{"center": []float64{8.5, 0, 0}, "radius": 0.8}}})

	dir := t.TempDir()
	path := filepath.Join(dir, "paint.glb")
	s.must("blender_export_selected_gltf", map[string]any{"path": path, "objects": append(names, "Wired")})
	cols := glbColors(t, path)
	for _, n := range names {
		var keys []string
		for k := range cols[n] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		t.Logf("%s: exported %v %v (Blender %+v)", n, keys, cols[n], before[n])
	}
	for _, n := range []string{"Bare", "Mat"} {
		if len(cols[n]) != 0 {
			t.Errorf("%s: the export has %v; want no COLOR_n from the paint mask", n, cols[n])
		}
	}
	for _, n := range []string{"Tinted", "TintedMat"} {
		if len(cols[n]) != 1 || !near(cols[n]["COLOR_0"], []float64{1, 0, 0}, 1e-3) {
			t.Errorf("%s: the export has %v; want only its own red Col as COLOR_0", n, cols[n])
		}
	}
	if len(cols["Wired"]) != 0 {
		t.Errorf("Wired: the export has %v; want no COLOR_n", cols["Wired"])
	}
	t.Logf("Wired: exported %v", cols["Wired"])
	after := state()
	for _, n := range names {
		if before[n].Active != after[n].Active || before[n].Render != after[n].Render || len(before[n].Attrs) != len(after[n].Attrs) {
			t.Errorf("%s: the export changed the colour attributes: %+v -> %+v", n, before[n], after[n])
		}
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
