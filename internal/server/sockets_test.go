package server

import (
	"slices"
	"strings"
	"testing"
)

func TestPickSocket(t *testing.T) {
	// ShaderNodeMix in RGBA mode: three sockets named A, only the colour one enabled.
	mix := []sockInfo{
		{"Factor", "Factor_Float", true}, {"Factor", "Factor_Vector", false},
		{"A", "A_Float", false}, {"B", "B_Float", false},
		{"A", "A_Vector", false}, {"B", "B_Vector", false},
		{"A", "A_Color", true}, {"B", "B_Color", true},
	}
	for key, want := range map[string]int{"A": 6, "B": 7, "Factor": 0, "A_Vector": 4, "3": 3} {
		got, err := pickSocket(mix, key, "inputs", "Mix")
		if err != nil || got != want {
			t.Errorf("%q: got %d, %v; want %d", key, got, err, want)
		}
	}
	// A name whose sockets are all disabled still resolves, to the first.
	if got, _ := pickSocket([]sockInfo{{"X", "X1", false}, {"X", "X2", false}}, "X", "inputs", "N"); got != 0 {
		t.Errorf("disabled-only name: got %d", got)
	}
	_, err := pickSocket(mix, "Colour", "inputs", "Mix")
	if err == nil || !strings.Contains(err.Error(), "Factor, A, B") {
		t.Errorf("unknown socket should list the enabled names once each: %v", err)
	}
	if _, err := pickSocket(mix, "8", "inputs", "Mix"); err == nil {
		t.Error("index past the end should fail")
	}
}

func TestSocketIndexesAsStrings(t *testing.T) {
	for in, want := range map[string]string{
		`{"from_socket":0,"to_socket":"Base Color"}`: `{"from_socket":"0","to_socket":"Base Color"}`,
		`{"from_socket":"A","to_socket":7}`:          `{"from_socket":"A","to_socket":"7"}`,
		`{"from_socket":"A","to_socket":"B"}`:        `{"from_socket":"A","to_socket":"B"}`,
		`{"from_socket":1.5}`:                        `{"from_socket":1.5}`,
	} {
		if got := string(socketIndexesAsStrings([]byte(in))); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestMissingKeyAndNearest(t *testing.T) {
	msg := `step 0 (get bpy.data.objects["Arm Lft"]): KeyError: 'bpy_prop_collection[key]: key "Arm Lft" not found'`
	m := missingKey.FindStringSubmatch(msg)
	if m == nil || m[1] != "objects" || m[3] != "Arm Lft" {
		t.Fatalf("no match: %v", m)
	}
	// A missing bone on a found armature is not a missing object.
	bone := `step 1 (get bpy.data.objects["Rig"].data.bones["nope"]): KeyError: 'bpy_prop_collection[key]: key "nope" not found'`
	if m := missingKey.FindStringSubmatch(bone); m != nil && m[2] == m[3] {
		t.Fatalf("bone error read as a missing object: %v", m)
	}
	got := nearest("Arm Lft", []string{"Arm L", "Arm R", "Head", "Shirt", "arm lft"}, 3)
	if len(got) == 0 || got[0] != "arm lft" || !slices.Contains(got, "Arm L") || slices.Contains(got, "Shirt") {
		t.Fatalf("nearest: %v", got)
	}
}
