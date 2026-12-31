package server

import (
	"math"
	"reflect"
	"testing"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

func TestLookAtEuler(t *testing.T) {
	const d = math.Pi / 180
	for _, tc := range []struct {
		name     string
		from, to vec3
		want     vec3 // radians
	}{
		// A camera 10 m in front (-Y) looking at the origin: Blender's
		// default front view is rotation (90°, 0, 0).
		{"from the front", vec3{0, -10, 0}, vec3{0, 0, 0}, vec3{90 * d, 0, 0}},
		{"from the right", vec3{10, 0, 0}, vec3{0, 0, 0}, vec3{90 * d, 0, 90 * d}},
		{"from behind", vec3{0, 10, 0}, vec3{0, 0, 0}, vec3{90 * d, 0, 180 * d}},
		{"straight down", vec3{0, 0, 10}, vec3{0, 0, 0}, vec3{0, 0, 0}},
		{"front and above, 45° down", vec3{0, -10, 10}, vec3{0, 0, 0}, vec3{45 * d, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := lookAtEuler(tc.from, tc.to)
			if err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				// atan2 may return -180° for 180°; both are the same angle.
				diff := math.Remainder(got[i]-tc.want[i], 2*math.Pi)
				if math.Abs(diff) > 1e-9 {
					t.Fatalf("got %.3f°, want %.3f°", scaleDeg(got), scaleDeg(tc.want))
				}
			}
		})
	}
	if _, err := lookAtEuler(vec3{1, 2, 3}, vec3{1, 2, 3}); err == nil {
		t.Error("looking at your own location should fail")
	}
}

func scaleDeg(v vec3) vec3 { return v.scale(180 / math.Pi) }

func TestResolveRefs(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   any
		want any
	}{
		{"object", map[string]any{"$object": "Cutter"}, bridge.Ref(`bpy.data.objects["Cutter"]`)},
		{"nested in settings", map[string]any{"object": map[string]any{"$object": "A"}, "count": 3.0},
			map[string]any{"object": bridge.Ref(`bpy.data.objects["A"]`), "count": 3.0}},
		{"in a list", []any{map[string]any{"$material": "Wood"}}, []any{bridge.Ref(`bpy.data.materials["Wood"]`)}},
		// Only a lone key is a reference; a dict that happens to hold one
		// among others is data.
		{"not a lone key", map[string]any{"$object": "A", "x": 1.0}, map[string]any{"$object": "A", "x": 1.0}},
		{"unknown $ key is data", map[string]any{"$thing": "A"}, map[string]any{"$thing": "A"}},
		{"plain values pass", 4.0, 4.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveRefs(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestPy(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`Cube`, `"Cube"`},
		{`it's "quoted"`, `"it's \"quoted\""`},
		{`a\b`, `"a\\b"`},
		// The shim reads $N in a path as a step reference.
		{`Price$1`, `"Price\u00241"`},
		{`<&>`, `"<&>"`},
	} {
		if got := bridge.Py(tc.in); got != tc.want {
			t.Errorf("Py(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

// TestSelectionDedupes guards the join_objects crash: an object listed twice
// in selected_objects made object.join kill Blender.
func TestSelectionDedupes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		active   string
		selected []string
		want     []string
	}{
		{"into repeated in objects", "A", []string{"A", "A", "B", "C"}, []string{"A", "B", "C"}},
		{"repeats later in the list", "A", []string{"A", "B", "C", "B"}, []string{"A", "B", "C"}},
		{"no repeats", "A", []string{"A", "B"}, []string{"A", "B"}},
		{"active only", "A", nil, []string{"A"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := selection(tc.active, tc.selected)
			for _, key := range []string{"selected_objects", "selected_editable_objects"} {
				refs := ctx[key].([]any)
				want := make([]any, len(tc.want))
				for i, n := range tc.want {
					want[i] = bridge.Ref(bridge.Obj(n))
				}
				if !reflect.DeepEqual(refs, want) {
					t.Errorf("%s = %v, want %v", key, refs, want)
				}
			}
		})
	}
}
