package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

func TestExplainDrop(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want []string // substrings; nil means the error passes through unchanged
	}{
		{"connection dropped", fmt.Errorf("%w: %v", bridge.ErrClosed, io.EOF),
			[]string{"blender_join_objects:", "may have crashed", "Unsaved work", "blender connection closed: EOF"}},
		{"wrapped twice", fmt.Errorf("join: %w", fmt.Errorf("%w: %v", bridge.ErrClosed, io.EOF)),
			[]string{"may have crashed"}},
		{"ordinary tool error", errors.New(`object "Nope" not found`), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := explainDrop("blender_join_objects", tc.err)
			if tc.want == nil {
				if got != tc.err {
					t.Fatalf("got %v, want the error unchanged", got)
				}
				return
			}
			if !errors.Is(got, bridge.ErrClosed) {
				t.Errorf("explained error no longer wraps ErrClosed")
			}
			for _, w := range tc.want {
				if !strings.Contains(got.Error(), w) {
					t.Errorf("%q missing %q", got, w)
				}
			}
		})
	}
}

// TestCrashMidCall kills a headless Blender in the middle of a tool call,
// as the join_objects crash did to the live app, and checks the agent is
// told so, and that the next call gets a working Blender again.
func TestCrashMidCall(t *testing.T) {
	if os.Getenv("BLENDER_MCP_INTEGRATION") == "" {
		t.Skip("set BLENDER_MCP_INTEGRATION=1 to run against a real Blender")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	m := bridge.NewManager(bridge.Config{Mode: bridge.ModeHeadless, Log: testLog{t}})
	defer m.Close()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := New(m, "test", Options{Python: true}).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(name string, args map[string]any) (string, bool) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var text string
		for _, c := range res.Content {
			if c, ok := c.(*mcp.TextContent); ok {
				text += c.Text
			}
		}
		return text, res.IsError
	}

	for _, tc := range []struct {
		name    string
		tool    string
		args    map[string]any
		wantErr []string
	}{
		{"warm up", "blender_status", nil, nil},
		{"Blender dies mid-call", "blender_execute_python", map[string]any{"code": "import os\nos._exit(1)"},
			[]string{"blender_execute_python:", "may have crashed", "Unsaved work", "fresh, empty Blender"}},
		{"next call recovers", "blender_list_objects", map[string]any{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, isErr := call(tc.tool, tc.args)
			if isErr != (tc.wantErr != nil) {
				t.Fatalf("isError = %v: %s", isErr, text)
			}
			for _, w := range tc.wantErr {
				if !strings.Contains(text, w) {
					t.Errorf("error %q missing %q", text, w)
				}
			}
		})
	}
}
