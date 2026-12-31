package server

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestImportTargetSize: assets come in centimetres, inches or anything, so
// blender_import and polyhaven_import take target_size and scale the import so
// its largest world-space dimension is that many metres.
func TestImportTargetSize(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	dir := t.TempDir()
	// A 4 x 2 x 1 m box, parented under an empty: a hierarchy, as glTF
	// assets usually are, where only the root must be scaled.
	s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "Box", "size": 1, "scale": []float64{4, 2, 1}, "location": []float64{1, 0, 0}})
	s.must("blender_create_object", map[string]any{"type": "EMPTY", "name": "Rig"})
	s.must("blender_set_parent", map[string]any{"child": "Box", "parent": "Rig"})
	glb := filepath.Join(dir, "box.glb")
	s.must("blender_export_gltf", map[string]any{"path": glb, "objects": []string{"Rig", "Box"}})
	// objects used to be ignored here, exporting the default Cube too.
	if doc, _ := glbChunks(t, glb); !strings.Contains(string(doc), `"Box"`) || strings.Contains(string(doc), `"Cube"`) {
		t.Fatalf("want only Rig and Box in the GLB: %.400s", doc)
	}
	s.must("blender_new_file", map[string]any{})

	for _, tc := range []struct {
		name    string
		target  float64
		want    [3]float64 // world size after import
		wantErr string
	}{
		{"shrink to 1 m", 1, [3]float64{1, 0.5, 0.25}, ""},
		{"grow to 10 m", 10, [3]float64{10, 5, 2.5}, ""},
		{"negative", -1, [3]float64{}, "must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.call("blender_import", map[string]any{"path": glb, "target_size": tc.target})
			if tc.wantErr != "" {
				if !r.isErr || !strings.Contains(r.text, tc.wantErr) {
					t.Fatalf("want %q, got %s", tc.wantErr, r.text)
				}
				return
			}
			if r.isErr {
				t.Fatalf("%s", r.text)
			}
			got := asVec(r.json["size"])
			for i := range tc.want {
				if len(got) != 3 || math.Abs(got[i]-tc.want[i]) > 1e-3 {
					t.Fatalf("reported size %v, want %v", got, tc.want)
				}
			}
			// Measure it independently: the box's world bound box, not the
			// tool's own sum.
			box := s.must("blender_execute_python", map[string]any{"code": `import mathutils
objs = [o for o in bpy.context.scene.objects if o.type == "MESH"]
pts = [o.matrix_world @ mathutils.Vector(c) for o in objs[-1:] for c in o.bound_box]
_result = [max(p[i] for p in pts) - min(p[i] for p in pts) for i in range(3)]`})
			dims := asVec(box.json["result"])
			for i := range tc.want {
				if math.Abs(dims[i]-tc.want[i]) > 1e-3 {
					t.Errorf("Blender measures %v, want %v", dims, tc.want)
					break
				}
			}
			s.must("blender_new_file", map[string]any{})
		})
	}
}
