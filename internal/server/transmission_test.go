package server

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPBRResultWarnsOnTransmission(t *testing.T) {
	zero, one := 0.0, 1.0
	for _, tc := range []struct {
		name string
		p    pbr
		want bool
	}{
		{"no transmission", pbr{}, false},
		{"transmission 0", pbr{Transmission: &zero}, false},
		{"transmission 1", pbr{Transmission: &one}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := pbrResult(map[string]any{}, tc.p)
			_, got := out["warning"]
			if got != tc.want {
				t.Fatalf("warning present = %v, want %v (%v)", got, tc.want, out)
			}
		})
	}
}

// TestIntegrationTransmissionEEVEE is the eye's cornea: a red sphere (the
// iris) inside a larger transmissive one, rendered in EEVEE straight
// through the middle. It pins down what the transmission warning says:
// the material alone leaves the iris invisible; scene ray tracing with a
// thick enough screen trace, or a sphere light probe inside the cornea,
// brings it back.
func TestIntegrationTransmissionEEVEE(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()

	for _, o := range []string{"Cube", "Camera", "Light"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	one := 1.0
	s.must("blender_set_world", map[string]any{"color": []float64{0, 0.2, 0.6}, "strength": one})
	s.must("blender_set_render_settings", map[string]any{"engine": "BLENDER_EEVEE", "samples": 16, "resolution_x": 64, "resolution_y": 64, "resolution_percentage": 100})
	s.must("blender_create_object", map[string]any{"type": "SPHERE", "name": "Iris", "size": 0.5})
	s.must("blender_create_material", map[string]any{"name": "Red", "color": []float64{1, 0, 0}, "emission": []float64{1, 0, 0}})
	s.must("blender_assign_material", map[string]any{"object": "Iris", "material": "Red"})
	s.must("blender_create_object", map[string]any{"type": "SPHERE", "name": "Cornea", "size": 1.0})
	s.must("blender_create_camera", map[string]any{"name": "Cam", "location": []float64{0, -5, 0}, "look_at_object": "Iris"})

	if r := s.must("blender_create_material", map[string]any{"name": "Plain", "color": []float64{0.5, 0.5, 0.5}}); r.json["warning"] != nil {
		t.Errorf("opaque material got a transmission warning: %s", r.text)
	}
	r := s.must("blender_create_material", map[string]any{"name": "Glass", "transmission": 1.0, "roughness": 0.0, "ior": 1.376})
	warn, _ := r.json["warning"].(string)
	for _, w := range []string{"EEVEE", "ray tracing", "use_raytracing", "screen_trace_thickness", "light probe"} {
		if !strings.Contains(warn, w) {
			t.Errorf("create_material warning %q lacks %q", warn, w)
		}
	}
	if set, _ := r.json["set"].(map[string]any); set["use_raytrace_refraction"] != true {
		t.Errorf("create_material did not report use_raytrace_refraction: %s", r.text)
	}
	if r := s.must("blender_set_material_pbr", map[string]any{"material": "Glass", "transmission": 1.0}); r.json["warning"] == nil {
		t.Errorf("set_material_pbr with transmission gave no warning: %s", r.text)
	}
	got := s.must("blender_get", map[string]any{"path": `bpy.data.materials["Glass"]`, "props": []string{"use_raytrace_refraction"}})
	if !strings.Contains(got.text, "true") {
		t.Errorf("Glass.use_raytrace_refraction not on: %s", got.text)
	}
	s.must("blender_assign_material", map[string]any{"object": "Cornea", "material": "Glass"})

	n := 0
	centre := func(what string) (reddish bool) {
		t.Helper()
		n++
		c := at(renderPixels(t, s, "Cam", filepath.Join(dir, fmt.Sprintf("r%d.png", n))), 0.5, 0.5)
		t.Logf("%s: centre pixel %v", what, c)
		return int(c.R) > 2*int(c.B) && c.R > 100
	}

	s.must("blender_set", map[string]any{"path": `bpy.data.objects["Cornea"]`, "values": map[string]any{"hide_render": true}})
	if !centre("no cornea") {
		t.Fatalf("the iris itself does not render red")
	}
	s.must("blender_set", map[string]any{"path": `bpy.data.objects["Cornea"]`, "values": map[string]any{"hide_render": false}})

	// Measured in Blender 5.3.1: the world shows through (0.02, 0.45, 0.67),
	// whatever the material's render method or thickness. If this starts
	// passing, EEVEE has changed and the warning is stale.
	if centre("material only, no scene ray tracing") {
		t.Errorf("iris visible through the cornea without ray tracing: the transmission warning is now wrong")
	}

	// The warning's first remedy.
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.eevee", "values": map[string]any{"use_raytracing": true}})
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.eevee.ray_tracing_options", "values": map[string]any{"screen_trace_thickness": 2.0}})
	if !centre("scene ray tracing, screen_trace_thickness 2") {
		t.Errorf("iris not visible with scene ray tracing and a thick screen trace")
	}
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.eevee", "values": map[string]any{"use_raytracing": false}})
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.eevee.ray_tracing_options", "values": map[string]any{"screen_trace_thickness": 0.2}})

	// The second: no ray tracing, a sphere light probe between the cornea's
	// front and the iris.
	s.must("blender_execute_python", map[string]any{"code": `import bpy
d = bpy.data.lightprobes.new("CorneaProbe", 'SPHERE')
o = bpy.data.objects.new("CorneaProbe", d)
o.location = (0, -0.75, 0)
bpy.context.scene.collection.objects.link(o)`})
	if !centre("sphere light probe inside the cornea, no ray tracing") {
		t.Errorf("iris not visible with a sphere light probe inside the cornea")
	}
}
