package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type empty struct{}

// handler is a tool body returning JSON-able output.
type handler[In any] func(ctx context.Context, req *mcp.CallToolRequest, in In) (any, error)

func add[In any](s *Server, t *mcp.Tool, fn handler[In]) {
	if t.Annotations == nil || !t.Annotations.ReadOnlyHint {
		s.mutating = append(s.mutating, t.Name)
	}
	mcp.AddTool(s.ms, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		// Checked on the arguments as sent, not the typed struct, so a
		// map-valued field is seen with its caller's keys.
		if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 {
			var raw any
			if err := json.Unmarshal(req.Params.Arguments, &raw); err == nil {
				if err := s.opts.checkInput(raw); err != nil {
					return nil, nil, err
				}
			}
		}
		if b, ok := any(in).(backgrounder); ok && b.inBackground() && jobOf(ctx) == nil {
			out, err := s.startJob(ctx, req, t.Name, func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				out, err := fn(ctx, req, in)
				if err != nil {
					return nil, s.explainMissing(ctx, req, explainDrop(t.Name, err))
				}
				return out, nil
			})
			if err != nil {
				return nil, nil, err
			}
			return nil, out, nil
		}
		out, err := fn(ctx, req, in)
		if err != nil {
			return nil, nil, s.explainMissing(ctx, req, explainDrop(t.Name, err))
		}
		if data, err := json.Marshal(out); err == nil && len(data) > maxToolResult {
			return nil, nil, fmt.Errorf("the result is %.1f MB of JSON, over the %d MB a tool result may be (a client drops the whole connection on a frame much larger, and the JSON is sent twice: as text and as structured content). Ask for less: a slice, fewer props, the packed mesh tools, or write it to a file with blender_execute_python and read that",
				float64(len(data))/(1<<20), maxToolResult>>20)
		}
		return nil, out, nil
	})
}

// maxToolResult bounds a tool's JSON. The Go SDK's client refuses inbound
// frames over 16 MB and closes the session: a 65 MB execute_python result
// did that, ending every later call too, instead of failing the one.
const maxToolResult = 4 << 20

// explainDrop turns a connection that died under a call into advice. Bare,
// it read "blender connection closed: EOF", which in the T-pose build hid
// that join_objects had crashed the whole app and lost unsaved work.
func explainDrop(tool string, err error) error {
	if !errors.Is(err, bridge.ErrClosed) {
		return err
	}
	return fmt.Errorf("%s: the connection to Blender dropped while this call was running, so Blender may have crashed (%w). "+
		"Unsaved work in that Blender is lost unless File > Recover > Last Session or Auto Save has it. "+
		"Live mode: reopen Blender and reconnect; headless: the next call starts a fresh, empty Blender. "+
		"If this call is what crashed it, change the arguments before retrying", tool, err)
}

var (
	readOnly    = &mcp.ToolAnnotations{ReadOnlyHint: true}
	destructive = &mcp.ToolAnnotations{DestructiveHint: ptr(true)}
)

func ptr[T any](v T) *T { return &v }

// Groups are the units BLENDER_MCP_TOOLS selects. Every tool costs schema
// tokens in every request whether or not the session models anything, so
// a client that only renders or only exports can load just that (ahujasid
// #347: their 20-odd tools already cost about 6.9k tokens).
var Groups = []struct {
	Name     string
	register func(*Server)
	// OptIn groups are left out of "all": they reach third-party services,
	// which a user should choose rather than discover (ahujasid #111).
	OptIn bool
}{
	{"scene", (*Server).registerScene, false},
	{"objects", (*Server).registerObjects, false},
	{"mesh", func(s *Server) {
		s.registerMesh()
		s.registerLoft()
		s.registerHair()
		s.registerSoftDeform()
		s.registerShapeKey()
	}, false},
	{"modifiers", (*Server).registerModifiers, false},
	{"materials", (*Server).registerMaterials, false},
	{"nodes", (*Server).registerNodes, false},
	{"camera", func(s *Server) { s.registerCameraLight(); s.registerCameraExtras(); s.registerLightProbe() }, false},
	{"animation", (*Server).registerAnimation, false},
	{"io", (*Server).registerIO, false},
	{"capture", func(s *Server) { s.registerCapture(); s.registerSheet(); s.registerRenderAnimation() }, false},
	{"physics", (*Server).registerPhysics, false},
	{"shapes", (*Server).registerShapes, false},
	{"checks", (*Server).registerChecks, false},
	{"rigging", func(s *Server) {
		s.registerRigging()
		s.registerSkinning()
		s.registerUnrig()
		s.registerHairRig()
		s.registerFitColliders()
		s.registerPaintRegion()
	}, false},
	// Matching a model to reference images, as the T-pose build needed.
	{"reference", func(s *Server) {
		s.registerCompare()
		s.registerProject()
		s.registerBake()
		s.registerReference()
		s.registerInflate()
		s.registerMeasure()
		s.registerProjectionFit()
		s.registerIntersections()
	}, false},
	{"generic", func(s *Server) { s.registerGeneric(); s.registerDocs() }, false},
	{"assets", (*Server).registerAssets, true},
}

// CoreGroups is BLENDER_MCP_TOOLS=core: enough to build, light, look at
// and export a scene, with the generic tools for the rest.
var CoreGroups = []string{"scene", "objects", "materials", "camera", "io", "capture", "generic"}

func (s *Server) register() {
	for _, g := range Groups {
		if s.opts.Groups == nil && !g.OptIn || s.opts.Groups[g.Name] {
			g.register(s)
		}
	}
	// Whatever groups are on: it only runs the tools that are.
	s.registerBatch()
	s.registerJobs()
}

// ---------------------------------------------------------------------------
// Scene and file
// ---------------------------------------------------------------------------

type fileIn struct {
	Path string `json:"path" jsonschema:"path to a .blend file"`
}

type saveIn struct {
	Path string `json:"path,omitempty" jsonschema:"save as this .blend; omit to save the open file in place"`
}

type newFileIn struct {
	Empty bool `json:"empty,omitempty" jsonschema:"start with nothing in the scene, instead of the default cube, camera and light"`
}

type listObjectsIn struct {
	Type string `json:"type,omitempty" jsonschema:"only objects of this type: MESH, CAMERA, LIGHT, EMPTY, ARMATURE, CURVE, ..."`
}

type frameIn struct {
	Current *int `json:"current,omitempty" jsonschema:"go to this frame"`
	Start   *int `json:"start,omitempty"`
	End     *int `json:"end,omitempty"`
	FPS     *int `json:"fps,omitempty"`
}

type renderSettingsIn struct {
	Engine               string `json:"engine,omitempty" jsonschema:"BLENDER_EEVEE, CYCLES or BLENDER_WORKBENCH"`
	ResolutionX          int    `json:"resolution_x,omitempty"`
	ResolutionY          int    `json:"resolution_y,omitempty"`
	ResolutionPercentage int    `json:"resolution_percentage,omitempty"`
	FPS                  int    `json:"fps,omitempty"`
	Samples              int    `json:"samples,omitempty" jsonschema:"render samples for the engine in use (Cycles samples or EEVEE TAA samples)"`
	FilmTransparent      *bool  `json:"film_transparent,omitempty" jsonschema:"render the background transparent"`
	Device               string `json:"device,omitempty" jsonschema:"CPU or GPU: the device Cycles renders on (the scene's setting; GPU needs a GPU ticked in Preferences > System, which this does not change)"`
}

const scenePath = "bpy.context.scene"

var objectSummary = map[string]string{
	"name":           "name",
	"type":           "type",
	"location":       "location",
	"rotation_euler": "rotation_euler",
	"scale":          "scale",
	"visible":        "=_o.visible_get()",
	"parent":         "parent.name",
}

func (s *Server) registerScene() {
	add(s, &mcp.Tool{
		Name:        "blender_status",
		Description: "Which Blender is connected (version, GUI or headless, open file, unsaved changes, mode). Starts a headless Blender if none is running.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (any, error) {
		var out map[string]any
		err := s.call(ctx, req, "status", nil, &out)
		return out, err
	})

	// The original server's health check, kept so its prompts and scripts
	// work. Like it, this never fails: no Blender is {"connected": false}.
	add(s, &mcp.Tool{
		Name:        "blender_check_connection",
		Description: "Whether Blender is reachable: blender_status plus connected; connected false with the reason instead of an error.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (any, error) {
		var out map[string]any
		if err := s.call(ctx, req, "status", nil, &out); err != nil {
			return map[string]any{"connected": false, "reason": err.Error()}, nil
		}
		out["connected"] = true
		return out, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_get_scene_info",
		Description: "The current scene: frame range, fps, render engine and resolution, active camera, collections, and every object's type, transform, visibility and parent.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (any, error) {
		res, err := s.batch(ctx, req, "",
			bridge.Get(scenePath).Props(map[string]string{
				"scene_name":    "name",
				"file":          "=bpy.data.filepath",
				"frame_current": "frame_current",
				"frame_start":   "frame_start",
				"frame_end":     "frame_end",
				"fps":           "render.fps",
				"engine":        "render.engine",
				"resolution":    "=[_o.render.resolution_x, _o.render.resolution_y]",
				"camera":        "camera.name",
			}),
			bridge.List(scenePath+".objects").Props(objectSummary),
			bridge.List("bpy.data.collections", "name"),
		)
		if err != nil {
			return nil, err
		}
		info, err := decode[map[string]any](res[0])
		if err != nil {
			return nil, err
		}
		objs, err := decode[[]map[string]any](res[1])
		if err != nil {
			return nil, err
		}
		colls, err := names(res[2])
		info["collections"] = colls
		info["object_count"] = len(objs)
		info["objects"] = objs
		return info, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_list_objects",
		Description: "Names and types of the scene's objects, optionally of one type.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in listObjectsIn) (any, error) {
		res, err := s.batch(ctx, req, "", bridge.List(scenePath+".objects", "name", "type"))
		if err != nil {
			return nil, err
		}
		objs, err := decode[[]map[string]any](res[0])
		if err != nil || in.Type == "" {
			return objs, err
		}
		kept := []map[string]any{}
		for _, o := range objs {
			if strings.EqualFold(fmt.Sprint(o["type"]), in.Type) {
				kept = append(kept, o)
			}
		}
		return kept, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_new_file",
		Description: "Start a new file, discarding unsaved changes in the current one.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in newFileIn) (any, error) {
		_, err := s.batch(ctx, req, "", bridge.Op("wm.read_homefile", map[string]any{"use_empty": in.Empty}))
		return map[string]any{"new_file": true, "empty": in.Empty}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_open_file",
		Description: "Open a .blend file, discarding unsaved changes in the current one.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in fileIn) (any, error) {
		_, err := s.batch(ctx, req, "", bridge.Op("wm.open_mainfile", map[string]any{"filepath": absPath(in.Path)}))
		return map[string]any{"file": absPath(in.Path)}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_save_file",
		Description: "Save the open .blend, or save it under a new path.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in saveIn) (any, error) {
		step := bridge.Op("wm.save_mainfile", map[string]any{})
		if in.Path != "" {
			step = bridge.Op("wm.save_as_mainfile", map[string]any{"filepath": absPath(in.Path)})
		}
		res, err := s.batch(ctx, req, "", step, bridge.Get("bpy.data.filepath"))
		if err != nil {
			if in.Path == "" {
				err = fmt.Errorf("%w (a file that has never been saved needs a path)", err)
			}
			return nil, err
		}
		return map[string]any{"file": json.RawMessage(res[1])}, nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_frame",
		Description: "Set the current frame, the frame range, or the frame rate.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in frameIn) (any, error) {
		vals := map[string]any{}
		steps := []bridge.Step{}
		if in.Start != nil {
			vals["frame_start"] = *in.Start
		}
		if in.End != nil {
			vals["frame_end"] = *in.End
		}
		if in.FPS != nil {
			vals["render.fps"] = *in.FPS
		}
		if len(vals) > 0 {
			steps = append(steps, bridge.Set(scenePath, vals))
		}
		if in.Current != nil {
			// frame_set, not frame_current: it re-evaluates animation.
			steps = append(steps, bridge.Call(scenePath+".frame_set", *in.Current))
		}
		steps = append(steps, bridge.Get(scenePath, "frame_current", "frame_start", "frame_end", "render.fps"))
		res, err := s.batch(ctx, req, "set frame", steps...)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(res[len(res)-1]), nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_render_settings",
		Description: "Render engine, Cycles device (CPU/GPU), resolution, frame rate, samples and transparent background. The result's cycles_device says which device Cycles will actually render on.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in renderSettingsIn) (any, error) {
		// The original's bounds (fps 1-240, resolution 1 or more). Here a
		// negative value was silently skipped and fps 1000 accepted.
		switch {
		case in.FPS < 0 || in.FPS > 240:
			return nil, fmt.Errorf("fps is %d; it must be between 1 and 240", in.FPS)
		case in.ResolutionX < 0 || in.ResolutionY < 0:
			return nil, fmt.Errorf("resolution must be 1 pixel or more, got %dx%d", in.ResolutionX, in.ResolutionY)
		case in.ResolutionPercentage < 0:
			return nil, fmt.Errorf("resolution_percentage must be 1 or more, got %d", in.ResolutionPercentage)
		}
		vals := map[string]any{}
		if in.Engine != "" {
			vals["render.engine"] = strings.ToUpper(in.Engine)
		}
		if in.Device != "" {
			d := strings.ToUpper(strings.TrimSpace(in.Device))
			if d != "CPU" && d != "GPU" {
				return nil, fmt.Errorf("device %q: want CPU or GPU", in.Device)
			}
			vals["cycles.device"] = d
		}
		if in.ResolutionX > 0 {
			vals["render.resolution_x"] = in.ResolutionX
		}
		if in.ResolutionY > 0 {
			vals["render.resolution_y"] = in.ResolutionY
		}
		if in.ResolutionPercentage > 0 {
			vals["render.resolution_percentage"] = in.ResolutionPercentage
		}
		if in.FPS > 0 {
			vals["render.fps"] = in.FPS
		}
		if in.FilmTransparent != nil {
			vals["render.film_transparent"] = *in.FilmTransparent
		}
		summary := bridge.Get(scenePath).Props(map[string]string{
			"engine":                "render.engine",
			"resolution_x":          "render.resolution_x",
			"resolution_y":          "render.resolution_y",
			"resolution_percentage": "render.resolution_percentage",
			"fps":                   "render.fps",
			"film_transparent":      "render.film_transparent",
		})
		res, err := s.batch(ctx, req, "render settings", bridge.Set(scenePath, vals), summary)
		if err != nil {
			return nil, err
		}
		got, err := decode[map[string]any](res[1])
		if err != nil {
			return nil, err
		}
		if in.Samples > 0 {
			// Samples live on the engine's own settings, so which property
			// depends on the engine this call may just have set.
			prop := "eevee.taa_render_samples"
			if got["engine"] == "CYCLES" {
				prop = "cycles.samples"
			}
			if _, err := s.batch(ctx, req, "render samples", bridge.Set(scenePath, map[string]any{prop: in.Samples})); err != nil {
				return nil, err
			}
			got["samples"] = in.Samples
		}
		if d, err := s.cyclesDevice(ctx, req); err == nil {
			got["cycles_device"] = d
		}
		return got, nil
	})
}

// ---------------------------------------------------------------------------
// Capture
// ---------------------------------------------------------------------------

type renderIn struct {
	Camera               string `json:"camera,omitempty" jsonschema:"camera object to render from; default the scene camera"`
	Engine               string `json:"engine,omitempty" jsonschema:"CYCLES, EEVEE or WORKBENCH (Blender's BLENDER_EEVEE / BLENDER_WORKBENCH also work); default the scene's"`
	ResolutionPercentage int    `json:"resolution_percentage,omitempty" jsonschema:"percentage of the resolution, 1-100; lower is faster"`
	ResolutionX          int    `json:"resolution_x,omitempty" jsonschema:"width in pixels for this render only (the scene's is put back afterwards)"`
	ResolutionY          int    `json:"resolution_y,omitempty" jsonschema:"height in pixels for this render only"`
	Path                 string `json:"path,omitempty" jsonschema:"also keep the full-size PNG at this path"`
}

// renderEngines maps the names people use to Blender's identifiers. Blender
// itself only knows BLENDER_EEVEE, and "EEVEE" failed with a raw TypeError.
var renderEngines = map[string]string{
	"CYCLES": "CYCLES", "EEVEE": "BLENDER_EEVEE", "BLENDER_EEVEE": "BLENDER_EEVEE", "BLENDER_EEVEE_NEXT": "BLENDER_EEVEE",
	"WORKBENCH": "BLENDER_WORKBENCH", "BLENDER_WORKBENCH": "BLENDER_WORKBENCH",
}

func renderEngine(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if e, ok := renderEngines[strings.ToUpper(strings.TrimSpace(name))]; ok {
		return e, nil
	}
	return "", fmt.Errorf("engine %q: want CYCLES, EEVEE or WORKBENCH", name)
}

type viewportIn struct {
	Shading string `json:"shading,omitempty" jsonschema:"WIREFRAME, SOLID, MATERIAL or RENDERED (GUI only; stays set)"`
	View    string `json:"view,omitempty" jsonschema:"CAMERA, FRONT, BACK, LEFT, RIGHT, TOP, BOTTOM, ALL (frame everything) or SELECTED (GUI only)"`
}

type captureOut struct {
	Path string `json:"path"`
}

func (s *Server) registerCapture() {
	mcp.AddTool(s.ms, &mcp.Tool{
		Name:        "blender_render",
		Description: "Render the scene through a camera and return the image (at most 2000 px a side). Long renders report progress rather than timing out.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in renderIn) (*mcp.CallToolResult, any, error) {
		in.Path = absPath(in.Path)
		eng, err := renderEngine(in.Engine)
		if err != nil {
			return nil, nil, err
		}
		in.Engine = eng
		restore, err := s.overrideResolution(ctx, req, in.ResolutionX, in.ResolutionY)
		if err != nil {
			return nil, nil, err
		}
		defer restore()
		caption := "render"
		if d := s.engineDevice(ctx, req, in.Engine); d != "" {
			caption = "render, Cycles on " + d
		}
		var out captureOut
		if err := s.call(ctx, req, "render", in, &out); err != nil {
			return nil, nil, err
		}
		res, err := imageResult(out.Path, in.Path != "", caption)
		return res, nil, err
	})

	mcp.AddTool(s.ms, &mcp.Tool{
		Name:        "blender_viewport_capture",
		Description: "Screenshot the 3D viewport, to see the scene as the user does; optionally switch shading or view angle first. Headless Blender has no viewport, so there it is a fast Workbench render through the scene camera.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in viewportIn) (*mcp.CallToolResult, any, error) {
		conn, err := s.blender.Conn(ctx)
		if err != nil {
			return nil, nil, err
		}
		var out captureOut
		caption := "viewport"
		if conn.Hello.Background {
			caption = "workbench render (headless: no viewport)"
			err = s.call(ctx, req, "render", renderIn{Engine: "BLENDER_WORKBENCH", ResolutionPercentage: 50}, &out)
		} else {
			err = s.call(ctx, req, "screenshot", in, &out)
		}
		if err != nil {
			return nil, nil, err
		}
		res, err := imageResult(out.Path, false, caption)
		return res, nil, err
	})
}

// ---------------------------------------------------------------------------
// Generic access: for what the dedicated tools do not cover
// ---------------------------------------------------------------------------

type getIn struct {
	Path  string   `json:"path" jsonschema:"a bpy expression, e.g. bpy.data.objects[\"Cube\"].modifiers[\"Bevel\"] or bpy.context.scene.render"`
	Props []string `json:"props,omitempty" jsonschema:"properties to read, e.g. [\"width\", \"segments\"]; omit for the value itself"`
	Depth int      `json:"depth,omitempty" jsonschema:"how deep nested structs and collections are expanded (default 2)"`
}

type setIn struct {
	Path   string         `json:"path" jsonschema:"a bpy expression for the struct to change"`
	Values map[string]any `json:"values" jsonschema:"property → value; nested paths allowed (\"inputs['Scale'].default_value\")"`
}

type callOpIn struct {
	Operator        string         `json:"operator" jsonschema:"bpy.ops name without the prefix, e.g. object.shade_smooth or mesh.subdivide"`
	Kwargs          map[string]any `json:"kwargs,omitempty"`
	ActiveObject    string         `json:"active_object,omitempty" jsonschema:"object the operator acts on"`
	SelectedObjects []string       `json:"selected_objects,omitempty" jsonschema:"objects treated as selected for the operator"`
	Mode            string         `json:"mode,omitempty" jsonschema:"run in this mode (EDIT, POSE, SCULPT, ...) and switch back after"`
}

type executePythonIn struct {
	Code string `json:"code" jsonschema:"Python run inside Blender with bpy and mathutils imported. Printed output is returned; so is the value of a variable named _result."`
}

func (s *Server) registerGeneric() {
	add(s, &mcp.Tool{
		Name:        "blender_get",
		Description: "Read any Blender data by bpy path. Structs come back as {\"$ref\": path}, which can be read further. Use when no dedicated tool covers it.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in getIn) (any, error) {
		if err := s.opts.checkPath(in.Path); err != nil {
			return nil, err
		}
		for _, p := range in.Props {
			if err := s.opts.checkProp(p); err != nil {
				return nil, err
			}
		}
		step := bridge.Get(in.Path, in.Props...)
		res, err := s.call2(ctx, req, "", in.Depth, step)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(res[0]), nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_set",
		Description: "Set any Blender properties by bpy path. Use when no dedicated tool covers it." + refsHelp,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in setIn) (any, error) {
		if err := s.opts.checkPath(in.Path); err != nil {
			return nil, err
		}
		vals, _ := resolveRefs(in.Values).(map[string]any)
		_, err := s.batch(ctx, req, "set "+in.Path, bridge.Set(in.Path, vals))
		return map[string]any{"set": in.Path, "values": in.Values}, err
	})

	add(s, &mcp.Tool{
		Name:        "blender_call_operator",
		Description: "Run any bpy.ops operator, with the objects it should act on and the mode it needs (e.g. mesh.* operators need mode EDIT). Use when no dedicated tool covers it." + refsHelp,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in callOpIn) (any, error) {
		if err := s.opts.checkOperator(in.Operator); err != nil {
			return nil, err
		}
		kwargs, _ := resolveRefs(orEmpty(in.Kwargs)).(map[string]any)
		step := bridge.Op(in.Operator, kwargs).Ctx(selection(in.ActiveObject, in.SelectedObjects))
		if in.Mode != "" {
			step = step.Mode(strings.ToUpper(in.Mode))
		}
		res, err := s.batch(ctx, req, in.Operator, step)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(res[0]), nil
	})

	add(s, &mcp.Tool{
		Name:        "blender_execute_python",
		Description: "Run arbitrary Python (bpy) inside Blender: the escape hatch for anything no other tool covers. It can change or destroy the scene, so save first.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in executePythonIn) (any, error) {
		res, err := s.batch(ctx, req, "execute python", bridge.Exec(in.Code))
		if err != nil {
			return nil, err
		}
		return json.RawMessage(res[0]), nil
	})
}

// call2 is batch with a result depth.
func (s *Server) call2(ctx context.Context, req *mcp.CallToolRequest, undo string, depth int, steps ...bridge.Step) ([]json.RawMessage, error) {
	params := map[string]any{"steps": steps, "undo": undo}
	if depth > 0 {
		params["depth"] = depth
	}
	var out []json.RawMessage
	err := s.call(ctx, req, "batch", params, &out)
	return out, err
}

// batchWrites is batch for steps that only write (set, keyframe_insert,
// ...) and read nothing derived: Blender skips its depsgraph update
// between the steps, which on a big scene cost far more than the steps.
func (s *Server) batchWrites(ctx context.Context, req *mcp.CallToolRequest, undo string, steps ...bridge.Step) ([]json.RawMessage, error) {
	var out []json.RawMessage
	err := s.call(ctx, req, "batch", map[string]any{"steps": steps, "undo": undo, "update": false}, &out)
	return out, err
}

// selection is an operator context override acting on active (and, if
// given, the selected objects; else just active).
func selection(active string, selected []string) map[string]any {
	ctx := map[string]any{}
	if active != "" {
		ctx["active_object"] = bridge.Ref(bridge.Obj(active))
	}
	if len(selected) == 0 && active != "" {
		selected = []string{active}
	}
	if len(selected) > 0 {
		// Repeats must go: an object listed twice in selected_objects made
		// object.join crash Blender outright (join with `into` also in
		// `objects`, found in the T-pose build).
		selected = dedupe(selected)
		refs := make([]any, len(selected))
		for i, n := range selected {
			refs[i] = bridge.Ref(bridge.Obj(n))
		}
		ctx["selected_objects"] = refs
		ctx["selected_editable_objects"] = refs
	}
	return ctx
}

// dedupe drops repeated names, keeping the first of each in order.
func dedupe(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
