package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

func TestUnwrapParams(t *testing.T) {
	for _, tc := range []struct {
		name, args, want string
	}{
		{"the original's shape", `{"params":{"name":"Cube"}}`, `{"name":"Cube"}`},
		{"empty params", `{"params":{}}`, `{}`},
		{"already flat", `{"name":"Cube"}`, `{"name":"Cube"}`},
		{"params beside another key is left alone", `{"params":{"a":1},"name":"Cube"}`, `{"params":{"a":1},"name":"Cube"}`},
		{"params that is not an object is left alone", `{"params":"x"}`, `{"params":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "blender_get", Arguments: json.RawMessage(tc.args)}}
			var got string
			_, _ = unwrapParams(func(_ context.Context, _ string, r mcp.Request) (mcp.Result, error) {
				got = string(r.(*mcp.CallToolRequest).Params.Arguments)
				return &mcp.CallToolResult{}, nil
			})(context.Background(), "tools/call", req)
			if got != tc.want {
				t.Errorf("arguments %s, want %s", got, tc.want)
			}
		})
	}
}

// TestNoToolTakesParams keeps unwrapParams safe: if a tool ever had a real
// argument called params, a call passing only it would be unwrapped.
func TestNoToolTakesParams(t *testing.T) {
	ctx := context.Background()
	m := bridge.NewManager(bridge.Config{Mode: bridge.ModeLive, Port: 1})
	ct, st := mcp.NewInMemoryTransports()
	all := map[string]bool{}
	for _, g := range Groups {
		all[g.Name] = true
	}
	if _, err := New(m, "test", Options{Python: true, Groups: all}).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		raw, _ := json.Marshal(tool.InputSchema)
		var sch struct {
			Properties map[string]any `json:"properties"`
		}
		_ = json.Unmarshal(raw, &sch)
		if _, ok := sch.Properties["params"]; ok {
			t.Errorf("%s has an argument named params, which unwrapParams would swallow", tool.Name)
		}
		if tool.Name == checkConnection {
			t.Errorf("%s should stay unlisted: it is an alias", checkConnection)
		}
	}
}

func TestAsCheckConnection(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   *mcp.CallToolResult
		want map[string]any
	}{
		{"connected", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"blender":"5.3.1","background":true}`}}},
			map[string]any{"connected": true, "blender": "5.3.1", "background": true}},
		// The original never failed this call; it said connected false.
		{"no Blender", &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "no Blender add-on on 127.0.0.1:9878"}}},
			map[string]any{"connected": false, "reason": "no Blender add-on on 127.0.0.1:9878"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asCheckConnection(tc.in)
			if tc.in.IsError {
				t.Error("check_connection should not fail")
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(tc.in.Content[0].(*mcp.TextContent).Text), &got); err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v (%v)", k, got[k], v, got)
				}
			}
		})
	}
}

func TestPBRValidate(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name string
		p    pbr
		want string // "" means valid
	}{
		{"the original's whole range", pbr{Metallic: f(0), Roughness: f(1), Alpha: f(0.5), IOR: f(1.45), EmissionStrength: f(0)}, ""},
		{"nothing set", pbr{}, ""},
		{"roughness above 1", pbr{Roughness: f(7)}, "roughness is 7; it must be between 0 and 1"},
		{"metallic below 0", pbr{Metallic: f(-0.1)}, "metallic is -0.1"},
		{"alpha above 1", pbr{Alpha: f(1.5)}, "alpha is 1.5"},
		{"negative ior", pbr{IOR: f(-1)}, "ior is -1; it must be 0 or more"},
		{"negative emission strength", pbr{EmissionStrength: f(-2)}, "emission_strength is -2"},
		{"our extras too", pbr{Coat: f(2)}, "coat is 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.p.validate()
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
