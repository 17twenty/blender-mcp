package server

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

func toolListBytes(t *testing.T, opts Options) (int, map[string]int) {
	t.Helper()
	ctx := context.Background()
	m := bridge.NewManager(bridge.Config{Mode: bridge.ModeLive, Port: 1})
	ct, st := mcp.NewInMemoryTransports()
	if _, err := New(m, "test", opts).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	per := map[string]int{}
	total := 0
	for _, tool := range res.Tools {
		b, _ := json.Marshal(tool)
		per[tool.Name] = len(b)
		total += len(b)
	}
	return total, per
}

func TestToolListSize(t *testing.T) {
	core, _ := ParseGroups("core")
	for _, tc := range []struct {
		name   string
		opts   Options
		budget int // bytes; a regression guard, not a target
	}{
		// 58k: +4k over 54k for the T-pose build's missing tools (loft,
		// compare_to_reference, project_texture, reference_image,
		// inflate_silhouette). They sit outside core, which keeps its budget.
		{"all", Options{Python: true}, 58_000},
		{"core", Options{Python: true, Groups: core}, 29_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			total, per := toolListBytes(t, tc.opts)
			names := make([]string, 0, len(per))
			for n := range per {
				names = append(names, n)
			}
			sort.Slice(names, func(i, j int) bool { return per[names[i]] > per[names[j]] })
			t.Logf("%d tools, %d bytes (~%d tokens at 4 bytes/token)", len(per), total, total/4)
			for _, n := range names[:5] {
				t.Logf("  %5d  %s", per[n], n)
			}
			if total > tc.budget {
				t.Errorf("tool list is %d bytes, over the %d budget: every byte is sent on every request", total, tc.budget)
			}
		})
	}
}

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
