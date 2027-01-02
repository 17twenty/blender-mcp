package server

import "testing"

func TestParseGroups(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    []string // nil = all
		wantErr bool
	}{
		{in: "", want: nil},
		{in: "all", want: nil},
		{in: "core", want: CoreGroups},
		{in: "core,physics", want: append(append([]string{}, CoreGroups...), "physics")},
		{in: " Capture , IO ", want: []string{"capture", "io"}},
		{in: "capture,lasers", wantErr: true},
		{in: "core,assets", want: append(append([]string{}, CoreGroups...), "assets")},
	} {
		got, err := ParseGroups(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("%q: err = %v", tc.in, err)
			continue
		}
		if tc.wantErr {
			continue
		}
		if tc.want == nil {
			if got != nil {
				t.Errorf("%q: got %v, want all", tc.in, got)
			}
			continue
		}
		if len(got) != len(tc.want) {
			t.Errorf("%q: got %v, want %v", tc.in, got, tc.want)
		}
		for _, g := range tc.want {
			if !got[g] {
				t.Errorf("%q: missing %s", tc.in, g)
			}
		}
	}
}
