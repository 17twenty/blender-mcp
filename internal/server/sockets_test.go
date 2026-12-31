package server

import (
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
