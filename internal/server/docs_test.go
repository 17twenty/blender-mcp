package server

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestAPIDocs: blender_api_docs answers from the running Blender's RNA.
// The cases include names agents get wrong from older docs:
// BLENDER_EEVEE_NEXT (gone in 5.x) and glTF's export_colors (gone in 4.2).
func TestAPIDocs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	for _, tc := range []struct {
		name    string
		query   string
		has     []string
		hasnt   []string
		wantErr string
	}{
		{"a type", "Object", []string{`"identifier":"Object"`, `"base":"ID"`, `"identifier":"location"`, `"identifier":"ray_cast"`, "docs.blender.org/api/5."}, nil, ""},
		{"bpy.types prefix", "bpy.types.Mesh", []string{`"identifier":"Mesh"`, `"identifier":"vertices"`}, nil, ""},
		{"a vector property", "Object.location", []string{`"type":"FLOAT"`, `"subtype":"TRANSLATION"`, `"length":3`}, nil, ""},
		{"an enum property lists its values", "Object.rotation_mode", []string{`"identifier":"XYZ"`, `"identifier":"QUATERNION"`}, nil, ""},
		{"no EEVEE_NEXT in 5.x, and a note for run-time enums", "RenderSettings.engine", []string{`"identifier":"BLENDER_EEVEE"`, "filled at run time"}, []string{"BLENDER_EEVEE_NEXT"}, ""},
		{"a pointer says what it holds", "Object.parent", []string{`"holds":"Object"`}, nil, ""},
		{"a function's parameters and returns", "Object.ray_cast", []string{`"parameters"`, `"identifier":"origin"`, `"returns"`, `"identifier":"location"`}, nil, ""},
		{"an operator, with enum values", "bpy.ops.mesh.select_all", []string{`"operator":"mesh.select_all"`, `"identifier":"action"`, `"enum_values"`, `"identifier":"TOGGLE"`}, nil, ""},
		{"the glTF exporter has no export_colors", "export_scene.gltf", []string{`"identifier":"export_vertex_color"`}, []string{`"identifier":"export_colors"`}, ""},
		{"an operator module", "uv", []string{`"module":"uv"`, `"smart_project"`, `"unwrap"`}, nil, ""},
		{"a word searches", "extrude", []string{`"mesh.extrude_region"`, "no exact match"}, nil, ""},
		{"a misspelt member suggests the real one", "Object.locaton", nil, nil, "did you mean Object.location"},
		{"nothing at all", "zzqqxx", nil, nil, "nothing in Blender"},
		{"not a name: refused before Blender sees it", "Object; import os", nil, nil, "give a name like"},
		{"no calls smuggled in", "Object.__class__", nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.call("blender_api_docs", map[string]any{"query": tc.query})
			if tc.wantErr != "" {
				if !r.isErr || !strings.Contains(r.text, tc.wantErr) {
					t.Fatalf("want %q, got %s", tc.wantErr, r.text)
				}
				return
			}
			if tc.has == nil && tc.hasnt == nil {
				// Dunder: whatever happens, it must not be a struct dump.
				if !r.isErr && strings.Contains(r.text, "__class__") && strings.Contains(r.text, `"property"`) {
					t.Errorf("a dunder resolved: %.300s", r.text)
				}
				return
			}
			if r.isErr {
				t.Fatalf("%s", r.text)
			}
			for _, w := range tc.has {
				if !strings.Contains(r.text, w) {
					t.Errorf("missing %s in %.600s", w, r.text)
				}
			}
			for _, w := range tc.hasnt {
				if strings.Contains(r.text, w) {
					t.Errorf("should not contain %s", w)
				}
			}
		})
	}
}
