package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBakeTextureFollowsTheMesh: a colour computed in world space stays put
// while the mesh moves through it (posing the hill-climb character slid the
// photo's skin onto its shirt). Baked to a UV image it moves with the mesh.
func TestBakeTextureFollowsTheMesh(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()
	for _, o := range []string{"Cube", "Light", "Camera"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	// A box with no UVs (create_mesh makes none), and its unbaked twin.
	box := map[string]any{"vertices": [][]float64{{-1, -1, -1}, {1, -1, -1}, {1, 1, -1}, {-1, 1, -1}, {-1, -1, 1}, {1, -1, 1}, {1, 1, 1}, {-1, 1, 1}},
		"faces": [][]int{{0, 3, 2, 1}, {4, 5, 6, 7}, {0, 1, 5, 4}, {1, 2, 6, 5}, {2, 3, 7, 6}, {3, 0, 4, 7}}}
	for _, n := range []string{"Baked", "Live"} {
		args := map[string]any{"name": n}
		for k, v := range box {
			args[k] = v
		}
		s.must("blender_create_mesh", args)
	}
	// World-space colour: blue where x < 0, red where x > 0.
	s.must("blender_create_material", map[string]any{"name": "World"})
	N := func(typ, name string, extra map[string]any) {
		a := map[string]any{"material": "World", "type": typ, "name": name}
		for k, v := range extra {
			a[k] = v
		}
		s.must("blender_add_node", a)
	}
	L := func(a, as, b, bs string) {
		s.must("blender_link_nodes", map[string]any{"material": "World", "from_node": a, "from_socket": as, "to_node": b, "to_socket": bs})
	}
	N("ShaderNodeNewGeometry", "Geo", nil)
	N("ShaderNodeSeparateXYZ", "XYZ", nil)
	N("ShaderNodeMath", "Right", map[string]any{"properties": map[string]any{"operation": "GREATER_THAN"}, "inputs": map[string]any{"1": 0.0}})
	N("ShaderNodeMix", "Split", map[string]any{"properties": map[string]any{"data_type": "RGBA"}, "inputs": map[string]any{"A": []float64{0, 0, 1, 1}, "B": []float64{1, 0, 0, 1}}})
	L("Geo", "Position", "XYZ", "Vector")
	L("XYZ", "X", "Right", "0")
	L("Right", "Value", "Split", "Factor")
	L("Split", "Result", "Principled BSDF", "Base Color")
	for _, n := range []string{"Baked", "Live"} {
		s.must("blender_assign_material", map[string]any{"object": n, "material": "World"})
	}

	r := s.must("blender_bake_texture", map[string]any{"objects": []string{"Baked"}, "dir": dir, "size": 128, "samples": 4})
	var got struct {
		Baked []bakedObject `json:"baked"`
	}
	if err := json.Unmarshal([]byte(r.text), &got); err != nil || len(got.Baked) != 1 {
		t.Fatalf("%v: %s", err, r.text)
	}
	b := got.Baked[0]
	if !b.Unwrapped || b.Pruned == 0 || len(b.Materials) != 1 || b.Materials[0] != "Baked World" {
		t.Errorf("want an unwrapped box, its own material copy and pruned colour nodes: %+v", b)
	}
	data, err := os.ReadFile(b.Path)
	if err != nil {
		t.Fatalf("baked image: %v", err)
	}
	baked, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !hasBoth(baked, color.NRGBA{0, 0, 255, 255}, color.NRGBA{255, 0, 0, 255}) {
		t.Error("the baked image should hold both the blue and the red half")
	}
	// Rebaking after putting the source material back replaces the copy.
	s.must("blender_assign_material", map[string]any{"object": "Baked", "material": "World"})
	if r := s.must("blender_bake_texture", map[string]any{"objects": []string{"Baked"}, "dir": dir, "size": 128, "samples": 4}); !strings.Contains(r.text, `"Baked World"`) || strings.Contains(r.text, "Baked World.001") {
		t.Errorf("a rebake should reuse the name Baked World: %s", r.text)
	}
	// The original material is untouched: the twin still uses it.
	if nodes := s.must("blender_list_nodes", map[string]any{"material": "World"}).text; !strings.Contains(nodes, `"Split"`) {
		t.Errorf("the source material lost its nodes: %.300s", nodes)
	}

	// Flat colour for the check: each material's Base Color source into an emission.
	flat := func(mat, from, sock string) {
		s.must("blender_add_node", map[string]any{"material": mat, "type": "ShaderNodeEmission", "name": "Flat"})
		s.must("blender_link_nodes", map[string]any{"material": mat, "from_node": from, "from_socket": sock, "to_node": "Flat", "to_socket": "Color"})
		s.must("blender_link_nodes", map[string]any{"material": mat, "from_node": "Flat", "from_socket": "Emission", "to_node": "Material Output", "to_socket": "Surface"})
	}
	flat("Baked World", bakeNode, "Color")
	flat("World", "Split", "Result")
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.view_settings", "values": map[string]any{"view_transform": "Standard", "look": "None"}})
	s.must("blender_set_render_settings", map[string]any{"engine": "CYCLES", "samples": 4, "resolution_x": 64, "resolution_y": 64, "resolution_percentage": 100})
	// Both boxes move 3 m right, wholly into x > 0.
	for _, c := range []struct {
		name string
		z    float64
	}{{"Baked", 0}, {"Live", 10}} {
		s.must("blender_set_transform", map[string]any{"name": c.name, "location": []float64{3, 0, c.z}})
		cam := c.name + "Cam"
		s.must("blender_create_camera", map[string]any{"name": cam, "location": []float64{3, -10, c.z}, "look_at": []float64{3, 0, c.z}, "ortho_scale": 3})
		path := filepath.Join(dir, c.name+".png")
		s.must("blender_render", map[string]any{"camera": cam, "path": path})
		f, _ := os.ReadFile(path)
		img, err := png.Decode(bytes.NewReader(f))
		if err != nil {
			t.Fatal(err)
		}
		both := hasBoth(img, color.NRGBA{0, 0, 255, 255}, color.NRGBA{255, 0, 0, 255})
		switch c.name {
		case "Baked":
			if !both {
				t.Errorf("the baked box lost its blue half when it moved (see %s)", path)
			}
		case "Live":
			if both {
				t.Errorf("control: the world-space box should turn all red when moved (see %s)", path)
			}
		}
	}
}
