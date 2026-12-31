package server

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestModeOpsLeaveOtherObjectsAlone: a tool that edits one object in edit
// mode must not touch the others the user has selected. Blender's mode_set
// takes every selected mesh into edit mode with the active one, so before
// protocol 7 edit_mesh deleting Target's faces deleted the selected Cube's
// too, and add_texture's auto-unwrap re-unwrapped (and packed into the same
// UV square) whatever else was selected.
func TestModeOpsLeaveOtherObjectsAlone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	// Bystander: the default Cube, selected, with its own UVs; Plain: a
	// selected mesh with no UVs.
	s.must("blender_create_mesh", map[string]any{"name": "Plain", "location": []float64{0, 4, 0}, "vertices": [][]float64{{-1, -1, 0}, {1, -1, 0}, {1, 1, 0}, {-1, 1, 0}}, "faces": [][]int{{0, 1, 2, 3}}})
	state := func() string {
		return s.must("blender_execute_python", map[string]any{"code": `_result = {o.name: [o.select_get(), len(o.data.polygons), len(o.data.uv_layers), [tuple(round(v, 3) for v in d.uv) for d in o.data.uv_layers.active.data][:4] if o.data.uv_layers else []] for o in bpy.data.objects if o.type == "MESH" and o.name in ("Cube", "Plain")}`}).text
	}
	s.must("blender_execute_python", map[string]any{"code": `for n in ("Cube", "Plain"): bpy.data.objects[n].select_set(True)`})
	before := state()

	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{"edit_mesh on another object", "blender_edit_mesh", map[string]any{"object": "Target", "operations": []map[string]any{{"operator": "mesh.delete", "kwargs": map[string]any{"type": "FACE"}}}}},
		{"add_texture unwrapping another object", "blender_add_texture", map[string]any{"material": "OnlyBare", "image": "//none.png"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.tool {
			case "blender_edit_mesh":
				s.must("blender_create_object", map[string]any{"type": "CUBE", "name": "Target", "location": []float64{3, 0, 0}})
			case "blender_add_texture":
				s.must("blender_create_mesh", map[string]any{"name": "Bare", "location": []float64{-3, 0, 0}, "vertices": [][]float64{{-1, -1, 0}, {1, -1, 0}, {1, 1, 0}, {-1, 1, 0}}, "faces": [][]int{{0, 1, 2, 3}}})
				s.must("blender_create_material", map[string]any{"name": "OnlyBare"})
				s.must("blender_assign_material", map[string]any{"object": "Bare", "material": "OnlyBare"})
			}
			s.must("blender_execute_python", map[string]any{"code": `for n in ("Cube", "Plain"): bpy.data.objects[n].select_set(True)`})
			r := s.call(tc.tool, tc.args)
			if r.isErr && !strings.Contains(r.text, "none.png") {
				t.Fatalf("%s", r.text)
			}
			if after := state(); after != before {
				t.Errorf("the selected bystanders changed:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}
