package server

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFitProbe(t *testing.T) {
	f := fitProbe(vec3{0, -1, 0}, vec3{0, -0.5, 0}, vec3{0, 0, 0}, 1)
	if f.Location != (vec3{0, -0.75, 0}) || math.Abs(f.ClipStart-0.05) > 1e-9 || math.Abs(f.Influence-1.75) > 1e-9 || math.Abs(f.Gap-0.5) > 1e-9 {
		t.Fatalf("fitProbe = %+v", f)
	}
}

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

	// The second: no ray tracing, a sphere light probe. Where it goes
	// matters: at the centre of the cornea (inside the iris, with the
	// default 0.8 m clip_start) the capture misses the iris.
	s.must("blender_create_light_probe", map[string]any{"name": "CentreProbe", "location": []float64{0, 0, 0}})
	if centre("sphere light probe at the cornea's centre") {
		t.Errorf("iris visible with the probe at the centre: the test no longer shows that placement matters")
	}
	s.must("blender_delete_object", map[string]any{"name": "CentreProbe"})

	r = s.must("blender_create_light_probe", map[string]any{"name": "CorneaProbe", "inside": "Cornea", "camera": "Cam"})
	t.Logf("inside placement: %s", r.text)
	pl, _ := r.json["placement"].(map[string]any)
	if pl["behind_object"] != "Iris" {
		t.Errorf("placement behind_object = %v, want Iris: %s", pl["behind_object"], r.text)
	}
	// Half-way from the cornea's front (y=-1) to the iris (y=-0.5).
	if loc := asVec(r.json["location"]); len(loc) != 3 || math.Abs(loc[1]+0.75) > 0.02 || math.Abs(loc[0]) > 1e-3 || math.Abs(loc[2]) > 1e-3 {
		t.Errorf("probe location = %v, want about (0, -0.75, 0)", loc)
	}
	if !centre("sphere light probe placed inside the cornea, no ray tracing") {
		t.Errorf("iris not visible with a sphere light probe inside the cornea")
	}
}

// TestIntegrationLightProbeCornea is the same at eye scale: a 12 mm glass
// cornea over an iris disc 3 mm behind its front. Blender's default probe
// clip_start (0.8 m) would clip the whole eye, so inside must fit it.
func TestIntegrationLightProbeCornea(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()

	for _, o := range []string{"Cube", "Camera", "Light"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	s.must("blender_set_world", map[string]any{"color": []float64{0, 0.2, 0.6}, "strength": 1.0})
	s.must("blender_set_render_settings", map[string]any{"engine": "BLENDER_EEVEE", "samples": 16, "resolution_x": 64, "resolution_y": 64, "resolution_percentage": 100})
	s.must("blender_create_object", map[string]any{"type": "CYLINDER", "name": "Iris", "size": 0.006, "location": []float64{0, -0.009, 0}, "rotation": []float64{90, 0, 0}, "options": map[string]any{"depth": 0.0002, "vertices": 48}})
	s.must("blender_create_material", map[string]any{"name": "Red", "color": []float64{1, 0, 0}, "emission": []float64{1, 0, 0}})
	s.must("blender_assign_material", map[string]any{"object": "Iris", "material": "Red"})
	s.must("blender_create_object", map[string]any{"type": "SPHERE", "name": "Cornea", "size": 0.012})
	s.must("blender_create_material", map[string]any{"name": "Glass", "transmission": 1.0, "roughness": 0.0, "ior": 1.376})
	s.must("blender_assign_material", map[string]any{"object": "Cornea", "material": "Glass"})
	s.must("blender_create_camera", map[string]any{"name": "Cam", "location": []float64{0, -0.06, 0}, "look_at_object": "Cornea"})
	s.must("blender_set", map[string]any{"path": `bpy.data.cameras["Cam"]`, "values": map[string]any{"clip_start": 0.001}})

	n := 0
	centre := func(what string) bool {
		t.Helper()
		n++
		c := at(renderPixels(t, s, "Cam", filepath.Join(dir, fmt.Sprintf("c%d.png", n))), 0.5, 0.5)
		t.Logf("%s: centre pixel %v", what, c)
		return int(c.R) > 2*int(c.B) && c.R > 100
	}
	s.must("blender_set", map[string]any{"path": `bpy.data.objects["Cornea"]`, "values": map[string]any{"hide_render": true}})
	if !centre("no cornea") {
		t.Fatalf("the iris itself does not render red")
	}
	s.must("blender_set", map[string]any{"path": `bpy.data.objects["Cornea"]`, "values": map[string]any{"hide_render": false}})
	if centre("cornea, no probe") {
		t.Errorf("iris visible through the cornea without a probe")
	}
	// Where inside puts it, but with Blender's default 0.8 m clip_start:
	// the capture clips the whole eye.
	s.must("blender_create_light_probe", map[string]any{"name": "Unfitted", "location": []float64{0, -0.01055, 0}})
	if centre("sphere light probe inside the cornea, default clip_start") {
		t.Errorf("iris visible with an unfitted probe: the test no longer shows that clip_start matters")
	}
	s.must("blender_delete_object", map[string]any{"name": "Unfitted"})
	r := s.must("blender_create_light_probe", map[string]any{"inside": "Cornea"})
	t.Logf("inside placement: %s", r.text)
	if !centre("sphere light probe placed inside the cornea") {
		t.Errorf("iris not visible through a 12 mm cornea with the probe placed inside it")
	}
}

// TestIntegrationEyeCornea is the character's eye (G16): a brown iris disc
// with a black pupil only 0.4 mm behind the front of a 12 mm cornea, lit,
// in front of a white eyeball. Measured on the real character: at that
// gap a glass cornea with the light probe that inside places stays a grey
// mirror in EEVEE (even a red emissive iris never shows), while a cornea
// built with eye_cornea (transparent, with a Fresnel-weighted mirror
// layer) shows the iris in EEVEE without ray tracing and in Cycles.
func TestIntegrationEyeCornea(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()

	for _, o := range []string{"Cube", "Camera", "Light"} {
		s.call("blender_delete_object", map[string]any{"name": o})
	}
	s.must("blender_set_world", map[string]any{"color": []float64{0.3, 0.3, 0.3}, "strength": 1.0})
	s.must("blender_set_render_settings", map[string]any{"engine": "BLENDER_EEVEE", "samples": 16, "resolution_x": 256, "resolution_y": 256, "resolution_percentage": 100})
	disc := func(name string, r, y float64, color []float64) {
		s.must("blender_create_object", map[string]any{"type": "CYLINDER", "name": name, "size": r, "location": []float64{0, y, 0}, "rotation": []float64{90, 0, 0}, "options": map[string]any{"depth": 0.00005, "vertices": 48}})
		s.must("blender_create_material", map[string]any{"name": name, "color": color, "roughness": 0.6})
		s.must("blender_assign_material", map[string]any{"object": name, "material": name})
	}
	disc("Iris", 0.0028, -0.0116, []float64{0.25, 0.09, 0.03})
	disc("Pupil", 0.0009, -0.01165, []float64{0.005, 0.005, 0.005})
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Eye", "size": 0.0115})
	s.must("blender_create_material", map[string]any{"name": "Sclera", "color": []float64{0.8, 0.78, 0.75}, "roughness": 0.4})
	s.must("blender_assign_material", map[string]any{"object": "Eye", "material": "Sclera"})
	s.must("blender_create_object", map[string]any{"type": "UV_SPHERE", "name": "Cornea", "size": 0.012, "options": map[string]any{"segments": 64, "ring_count": 32}})
	s.must("blender_create_camera", map[string]any{"name": "Cam", "location": []float64{0, -0.04, 0}, "look_at_object": "Cornea"})
	s.must("blender_set", map[string]any{"path": `bpy.data.cameras["Cam"]`, "values": map[string]any{"clip_start": 0.001}})
	s.must("blender_create_light", map[string]any{"type": "POINT", "name": "Key", "location": []float64{0.03, -0.05, 0.04}, "energy": 0.3})

	// The mean colour of the iris between the pupil and its rim: 2 mm
	// from the centre at 0.0284 m, where the frame is 0.72 x 0.0284 wide.
	// And the iris's apparent radius: along 32 rays from the pupil out,
	// the last brown pixel before three non-brown ones in a row (so a
	// reflection of the iris further out does not count). Each render names
	// its engine, so a Cycles check cannot quietly be an EEVEE one.
	type look struct{ r, g, b, radius float64 }
	n := 0
	measure := func(engine, what string) look {
		t.Helper()
		n++
		path := filepath.Join(dir, fmt.Sprintf("e%d.png", n))
		s.must("blender_render", map[string]any{"camera": "Cam", "engine": engine, "path": path})
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		f := 0.002 / (0.72 * 0.0284)
		var l look
		for i := 0; i < 16; i++ {
			a := float64(i) * math.Pi / 8
			c := at(img, 0.5+f*math.Cos(a), 0.5+f*math.Sin(a))
			l.r, l.g, l.b = l.r+float64(c.R)/16, l.g+float64(c.G)/16, l.b+float64(c.B)/16
		}
		w := float64(img.Bounds().Dx())
		for i := 0; i < 32; i++ {
			a := float64(i) * math.Pi / 16
			last, miss := 0.0, 0
			for d := 0.06; d < 0.3 && miss < 3; d += 0.25 / w {
				c := at(img, 0.5+d*math.Cos(a), 0.5+d*math.Sin(a))
				if float64(c.R) > 1.25*float64(c.B) && int(c.R)-int(c.B) > 10 {
					last, miss = d, 0
				} else {
					miss++
				}
			}
			l.radius += last * w / 32
		}
		t.Logf("%s, %s: iris ring mean %.0f %.0f %.0f, iris radius %.1f px", engine, what, l.r, l.g, l.b, l.radius)
		return l
	}
	isBrown := func(l look) bool { return l.r > 1.4*l.b && l.r-l.b > 15 && l.r < 235 }
	brown := func(engine, what string) bool { t.Helper(); return isBrown(measure(engine, what)) }
	bare := map[string]look{}
	s.must("blender_set", map[string]any{"path": `bpy.data.objects["Cornea"]`, "values": map[string]any{"hide_render": true}})
	for _, e := range []string{"EEVEE", "CYCLES"} {
		if bare[e] = measure(e, "no cornea"); !isBrown(bare[e]) {
			t.Fatalf("%s: the iris itself does not render brown", e)
		}
	}
	s.must("blender_set", map[string]any{"path": `bpy.data.objects["Cornea"]`, "values": map[string]any{"hide_render": false}})

	// A glass cornea with a probe placed inside: EEVEE looks the probe up by
	// direction only, so every pixel sees the pupil behind and the iris
	// never shows. If this starts passing, eye_cornea's reason is gone.
	s.must("blender_create_material", map[string]any{"name": "Glass", "transmission": 1.0, "roughness": 0.0, "ior": 1.376})
	s.must("blender_assign_material", map[string]any{"object": "Cornea", "material": "Glass"})
	r := s.must("blender_create_light_probe", map[string]any{"name": "EyeProbe", "inside": "Cornea", "camera": "Cam"})
	t.Logf("inside placement: %s", r.text)
	if brown("EEVEE", "glass cornea, probe inside") {
		t.Errorf("iris visible through a glass cornea 0.4 mm in front of it: the probe route works here now, and eye_cornea's reason is gone")
	}
	s.must("blender_delete_object", map[string]any{"name": "EyeProbe"})

	r = s.must("blender_create_material", map[string]any{"name": "ClearCornea", "eye_cornea": true})
	t.Logf("eye_cornea: %s", r.text)
	s.must("blender_assign_material", map[string]any{"object": "Cornea", "material": "ClearCornea"})
	// Through eye_cornea the iris keeps its brightness and size in both
	// engines (the front-face Fresnel mirror may take a little). Cycles
	// was once ~45% darker: the Fresnel node inverts the IOR on the
	// sphere's inside, so shadow rays leaving it towards the light met a
	// near-total mirror and were blocked.
	for _, e := range []string{"EEVEE", "CYCLES"} {
		l := measure(e, "eye_cornea, no probe, no ray tracing")
		if !isBrown(l) {
			t.Errorf("%s: iris not visible through an eye_cornea cornea", e)
		}
		b := bare[e]
		if lum, bl := l.r+l.g+l.b, b.r+b.g+b.b; lum < 0.9*bl || lum > 1.1*bl {
			t.Errorf("%s: iris through eye_cornea is %.0f%% as bright as with no cornea, want 90-110%%", e, 100*lum/bl)
		}
		if math.Abs(l.radius-b.radius) > 0.03*b.radius {
			t.Errorf("%s: iris radius through eye_cornea %.1f px, %.1f px with no cornea: want within 3%%", e, l.radius, b.radius)
		}
	}
}
