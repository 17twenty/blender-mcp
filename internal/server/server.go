// Package server is the MCP server: tool definitions over a bridge.Manager.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/imagecap"
)

// Server holds the bridge the tools call through.
type Server struct {
	blender  *bridge.Manager
	ms       *mcp.Server
	opts     Options
	version  string
	mutating []string // tools that change the scene or the disk
	jobs     jobTable
}

// New builds the MCP server with the tools opts allows.
func New(m *bridge.Manager, version string, opts Options) *mcp.Server {
	text := instructions
	if opts.Python {
		text += pythonInstructions
	}
	ms := mcp.NewServer(&mcp.Implementation{Name: "blender-mcp", Version: version}, &mcp.ServerOptions{
		Instructions: text,
	})
	s := &Server{blender: m, ms: ms, opts: opts, version: version}
	ms.AddReceivingMiddleware(unwrapParams, s.pythonOff, s.jobSessions)
	s.register()
	if !opts.Python {
		ms.RemoveTools("blender_execute_python")
	}
	if opts.ReadOnly {
		ms.RemoveTools(s.mutating...)
	}
	return ms
}

// unwrapParams accepts the original server's call shape. Every tool there
// took one pydantic model argument named params, so its calls arrive as
// {"params": {"name": "Cube"}}; ours are flat, and schema validation
// refused the wrapper ("unexpected additional properties") before any
// handler ran, breaking replayed prompts and scripts. No tool here has an
// argument called params (TestNoToolTakesParams), so a sole params object
// is never a real argument.
func unwrapParams(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		call.Params.Arguments = normalizeArgs(call.Params.Name, call.Params.Arguments)
		return next(ctx, method, req)
	}
}

// normalizeArgs is unwrapParams' rewrite of one call's arguments, shared
// with blender_batch so its up-front check sees what the tool will.
func normalizeArgs(tool string, args json.RawMessage) json.RawMessage {
	if len(args) == 0 {
		return args
	}
	var outer map[string]json.RawMessage
	if json.Unmarshal(args, &outer) == nil && len(outer) == 1 {
		if inner, ok := outer["params"]; ok && len(bytes.TrimSpace(inner)) > 0 && bytes.TrimSpace(inner)[0] == '{' {
			args = inner
		}
	}
	if tool == "blender_link_nodes" {
		args = socketIndexesAsStrings(args)
	}
	return args
}

// socketIndexesAsStrings turns from_socket: 0 into "0". Sockets are named
// by string, and an index is the only way to reach a socket whose name is
// shared, so agents pass it as a number; schema validation refused that
// before the call ran.
func socketIndexesAsStrings(args json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return args
	}
	changed := false
	for _, k := range []string{"from_socket", "to_socket"} {
		if f, ok := m[k].(float64); ok && f == float64(int(f)) {
			m[k] = strconv.Itoa(int(f))
			changed = true
		}
	}
	if !changed {
		return args
	}
	out, err := json.Marshal(m)
	if err != nil {
		return args
	}
	return out
}

// pythonOff answers a call to blender_execute_python when
// BLENDER_MCP_PYTHON=off. The tool is unlisted then, and the SDK's bare
// "unknown tool" left an agent with an old prompt no way forward.
func (s *Server) pythonOff(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if s.opts.Python || !ok || call.Params == nil || call.Params.Name != "blender_execute_python" {
			return next(ctx, method, req)
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "blender_execute_python is turned off on this server (BLENDER_MCP_PYTHON=off). " +
			"Use the dedicated tools; blender_get, blender_set and blender_call_operator reach any other data or operator by plain path. " +
			"If raw Python is really needed, ask the user: they can remove BLENDER_MCP_PYTHON=off from the server's configuration."}}}, nil
	}
}

const instructions = `Drives Blender. Uses a running Blender that has the Blender MCP add-on enabled, or starts a headless one when none is open.
Call blender_status first to see which you have. In headless mode there is no viewport: blender_viewport_capture falls back to a quick Workbench render through the scene camera.
Look at your work often with blender_viewport_capture or blender_render; captures come back as images no larger than 2000 px on a side.
Rotations in tool inputs are degrees unless the field says radians. Blender is Z-up; glTF export converts to Godot's Y-up.
In the GUI, each tool call is one undo step, so the user can Ctrl-Z anything you did.
blender_get / blender_set / blender_call_operator reach any data or operator the dedicated tools do not cover.`

const pythonInstructions = ` blender_execute_python runs arbitrary bpy code and is the last resort.`

// call runs one add-on command and decodes its result into out (nil to
// discard). Progress lines from the add-on are forwarded as MCP progress
// notifications when the client asked for them, which is what keeps a long
// render from looking hung.
func (s *Server) call(ctx context.Context, req *mcp.CallToolRequest, command string, params, out any) error {
	if j := s.jobs.current(); j != nil && jobOf(ctx) != j {
		return j.busy()
	}
	conn, err := s.blender.Conn(ctx)
	if err != nil {
		return err
	}
	onProgress, _ := ctx.Value(progressHookKey{}).(func(bridge.Progress))
	if sink := jobSink(ctx); onProgress == nil && sink != nil {
		onProgress = func(p bridge.Progress) {
			frac := -1.0
			if p.Total > 0 {
				frac = p.Progress / p.Total
			}
			sink(frac, p.Message)
		}
	}
	if onProgress == nil && req != nil && req.Params != nil && req.Session != nil {
		if token := req.Params.GetProgressToken(); token != nil {
			n := 0.0
			onProgress = func(p bridge.Progress) {
				// MCP requires progress to increase with every notification;
				// the add-on's figure may repeat (render stats carry none).
				n = max(n+1, p.Progress)
				_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: token,
					Progress:      n,
					Total:         p.Total,
					Message:       p.Message,
				})
			}
		}
	}
	raw, err := conn.Call(ctx, command, params, onProgress)
	if err != nil {
		var re *bridge.RemoteError
		if errors.As(err, &re) && re.Traceback != "" {
			return fmt.Errorf("%s\n\n%s", re.Message, strings.TrimSpace(re.Traceback))
		}
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type progressHookKey struct{}

// withProgress routes the add-on's progress lines for calls made under ctx
// to fn instead of straight to the client. A tool that makes many long
// calls (render_animation: one render per frame) uses it to fold each
// call's progress into its own, so the figure the client sees keeps rising
// across calls rather than restarting at every one.
func withProgress(ctx context.Context, fn func(bridge.Progress)) context.Context {
	return context.WithValue(ctx, progressHookKey{}, fn)
}

// batch runs steps in one main-thread hop and returns each step's result.
// undo names the GUI undo step, so one Ctrl-Z reverts one tool call; ""
// for read-only batches.
func (s *Server) batch(ctx context.Context, req *mcp.CallToolRequest, undo string, steps ...bridge.Step) ([]json.RawMessage, error) {
	return s.call2(ctx, req, undo, 0, steps...)
}

// datablockRefs maps the reference forms a tool input may use for Blender
// data to the bpy expression each stands for. Models do not write bpy
// paths reliably; {"$object": "Cutter"} they do.
var datablockRefs = map[string]func(string) string{
	"$object":     bridge.Obj,
	"$material":   func(n string) string { return bridge.Item("bpy.data.materials", n) },
	"$collection": func(n string) string { return bridge.Item("bpy.data.collections", n) },
	"$node_group": func(n string) string { return bridge.Item("bpy.data.node_groups", n) },
	"$image": func(p string) string {
		return "bpy.data.images.load(" + bridge.Py(absPath(p)) + ", check_existing=True)"
	},
}

// resolveRefs rewrites {"$object": name} and friends, anywhere in v, into
// {"$ref": path} for the shim.
func resolveRefs(v any) any {
	switch t := v.(type) {
	case map[string]any:
		if len(t) == 1 {
			for k, x := range t {
				if f, ok := datablockRefs[k]; ok {
					if name, ok := x.(string); ok {
						return bridge.Ref(f(name))
					}
				}
			}
		}
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = resolveRefs(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = resolveRefs(x)
		}
		return out
	}
	return v
}

const refsHelp = ` To point at Blender data, use {"$object": "Name"}, {"$material": "Name"}, {"$collection": "Name"}, {"$node_group": "Name"} or {"$image": "/path/to/file.png"} (loaded on first use).`

// absPath makes a path absolute against this process's working directory.
// Blender's own working directory is wherever it was launched from, which
// for a GUI Blender is rarely the agent's project.
func absPath(p string) string {
	if p == "" || strings.HasPrefix(p, "//") {
		return p // "//" is Blender's own relative-to-the-.blend form
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// decode unmarshals one batch result.
func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	err := json.Unmarshal(raw, &v)
	return v, err
}

// imageResult reads a PNG the add-on wrote, fits it, and deletes it unless
// the caller asked for it to be kept at that path.
func imageResult(path string, keep bool, caption string) (*mcp.CallToolResult, error) {
	data, err := os.ReadFile(path)
	if !keep {
		defer os.Remove(path)
	}
	if err != nil {
		return nil, fmt.Errorf("reading capture: %w", err)
	}
	img, err := imagecap.Fit(data)
	if err != nil {
		return nil, err
	}
	text := fmt.Sprintf("%s (%dx%d", caption, img.Width, img.Height)
	if img.Scaled() {
		text += fmt.Sprintf(", scaled from %dx%d", img.SrcW, img.SrcH)
	}
	text += ")"
	if keep {
		text += "; full-size file at " + path
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: text},
		&mcp.ImageContent{Data: img.Data, MIMEType: img.MIMEType},
	}}, nil
}

// names decodes a List step of "name" props into the names.
func names(raw json.RawMessage) ([]string, error) {
	items, err := decode[[]struct {
		Name string `json:"name"`
	}](raw)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Name
	}
	return out, nil
}

// degrees converts radians to degrees, rounded to 4 places as the
// transform reports always were.
func degrees(r []float64) []float64 {
	out := make([]float64, len(r))
	for i, a := range r {
		out[i] = math.Round(a*180/math.Pi*1e4) / 1e4
	}
	return out
}

// worldCorners transforms a bound_box (8 local corners) by matrix_world.
func worldCorners(mw [][]float64, box [][]float64) [][]float64 {
	out := make([][]float64, 0, len(box))
	for _, c := range box {
		if len(c) != 3 || len(mw) != 4 {
			continue
		}
		p := make([]float64, 3)
		for r := range 3 {
			p[r] = mw[r][0]*c[0] + mw[r][1]*c[1] + mw[r][2]*c[2] + mw[r][3]
		}
		out = append(out, p)
	}
	return out
}
