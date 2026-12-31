package server

import (
	"context"
	"encoding/json"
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

// session is a server on its own headless Blender, for tests that need a
// fresh scene or that kill Blender, apart from the main integration run.
type session struct {
	t   *testing.T
	ctx context.Context
	cs  *mcp.ClientSession
}

type reply struct {
	text  string
	isErr bool
	json  map[string]any
	image []byte
}

func newSession(t *testing.T, ctx context.Context) *session {
	t.Helper()
	return newSessionWith(t, ctx, Options{Python: true})
}

func newSessionWith(t *testing.T, ctx context.Context, opts Options) *session {
	t.Helper()
	if os.Getenv("BLENDER_MCP_INTEGRATION") == "" {
		t.Skip("set BLENDER_MCP_INTEGRATION=1 to run against a real Blender")
	}
	m := bridge.NewManager(bridge.Config{Mode: bridge.ModeHeadless, Log: testLog{t}})
	t.Cleanup(m.Close)
	ct, st := mcp.NewInMemoryTransports()
	if _, err := New(m, "test", opts).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return &session{t, ctx, cs}
}

func (s *session) call(name string, args map[string]any) reply {
	s.t.Helper()
	res, err := s.cs.CallTool(s.ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
	r := reply{isErr: res.IsError}
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			r.text += c.Text
		case *mcp.ImageContent:
			r.image = c.Data
		}
	}
	_ = json.Unmarshal([]byte(r.text), &r.json)
	return r
}

// must calls a tool that has to succeed.
func (s *session) must(name string, args map[string]any) reply {
	s.t.Helper()
	r := s.call(name, args)
	if r.isErr {
		s.t.Fatalf("%s: %s", name, r.text)
	}
	return r
}

// TestCrashMidCall kills a headless Blender in the middle of a tool call,
// as the join_objects crash did to the live app, and checks the agent is
// told so, and that the next call gets a working Blender again.
func TestCrashMidCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	call := func(name string, args map[string]any) (string, bool) {
		r := s.call(name, args)
		return r.text, r.isErr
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
