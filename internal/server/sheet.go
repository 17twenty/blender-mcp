package server

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/imagecap"
)

type sheetIn struct {
	Objects []string `json:"objects,omitempty" jsonschema:"what to frame; default every visible mesh"`
	Views   []string `json:"views,omitempty" jsonschema:"FRONT, BACK, LEFT, RIGHT, TOP, BOTTOM (orthographic) and ISO (three-quarter perspective); default FRONT, RIGHT, TOP, ISO, or just ISO with frames"`
	Frames  []int    `json:"frames,omitempty" jsonschema:"animation frames to show, each in every view, e.g. [1, 12, 24, 36] for a walk cycle or a turntable; the framing covers the subject at all of them"`
	Size    int      `json:"size,omitempty" jsonschema:"pixels per view (default 512)"`
	Engine  string   `json:"engine,omitempty" jsonschema:"BLENDER_WORKBENCH (default: fast, solid colours) or BLENDER_EEVEE (lit materials, slower)"`
}

// maxSheetTiles bounds views x frames: each tile is a render.
const maxSheetTiles = 36

// sheetViews: the direction from the target to the camera, and the two
// world axes the view's picture spans (for orthographic framing).
var sheetViews = map[string]struct {
	dir  vec3
	axes [2]int
}{
	"FRONT":  {vec3{0, -1, 0}, [2]int{0, 2}},
	"BACK":   {vec3{0, 1, 0}, [2]int{0, 2}},
	"RIGHT":  {vec3{1, 0, 0}, [2]int{1, 2}},
	"LEFT":   {vec3{-1, 0, 0}, [2]int{1, 2}},
	"TOP":    {vec3{0, 0, 1}, [2]int{0, 1}},
	"BOTTOM": {vec3{0, 0, -1}, [2]int{0, 1}},
	"ISO":    {vec3{1, -1, 0.75}, [2]int{}},
}

const sheetCam = "MCP Contact Sheet Camera"

// sheetTile renders one view of the sheet with its camera.
func (s *Server) sheetTile(ctx context.Context, req *mcp.CallToolRequest, cam, v string, center, ext vec3, radius float64, engine string) (imagecap.Tile, error) {
	sv := sheetViews[v]
	dir := sv.dir.unit()
	data := map[string]any{"clip_start": radius * 0.01}
	var dist float64
	if v == "ISO" {
		// 50 mm on a 36 mm sensor: a 39.6° field of view.
		fov := 2 * math.Atan(18.0/50.0)
		dist = radius / math.Sin(fov/2) * 1.1
		data["type"], data["lens"] = "PERSP", 50.0
	} else {
		dist = radius * 3
		data["type"] = "ORTHO"
		data["ortho_scale"] = math.Max(math.Max(ext[sv.axes[0]], ext[sv.axes[1]])*1.15, 0.01)
	}
	data["clip_end"] = dist + radius*4
	pos := center.add(dir.scale(dist))
	rot, err := lookAtEuler(pos, center)
	if err != nil {
		return imagecap.Tile{}, err
	}
	steps := append([]bridge.Step{
		bridge.Set(cam+".data", data),
		bridge.Set(cam, map[string]any{"location": pos[:]}),
	}, setRotation(cam, rot[:])...)
	if _, err := s.batch(ctx, req, "", steps...); err != nil {
		return imagecap.Tile{}, err
	}
	var out captureOut
	if err := s.call(ctx, req, "render", renderIn{Camera: sheetCam, Engine: engine, ResolutionPercentage: 100}, &out); err != nil {
		return imagecap.Tile{}, err
	}
	png, err := os.ReadFile(out.Path)
	os.Remove(out.Path)
	if err != nil {
		return imagecap.Tile{}, err
	}
	label := strings.ToLower(v) + " (ortho)"
	if v == "ISO" {
		label = "three-quarter"
	}
	return imagecap.Tile{Label: label, PNG: png}, nil
}

func (s *Server) registerSheet() {
	mcp.AddTool(s.ms, &mcp.Tool{
		Name:        "blender_contact_sheet",
		Description: "See objects from several labelled angles in one image (front, right, top and a three-quarter view by default): the quick way to check proportions, alignment and whether things sit on the ground. Works headless. The scene's own camera and settings are left as they were.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in sheetIn) (*mcp.CallToolResult, any, error) {
		res, err := s.contactSheet(ctx, req, in)
		return res, nil, err
	})
}

func (s *Server) contactSheet(ctx context.Context, req *mcp.CallToolRequest, in sheetIn) (*mcp.CallToolResult, error) {
	views := in.Views
	if len(views) == 0 {
		views = []string{"FRONT", "RIGHT", "TOP", "ISO"}
		if len(in.Frames) > 0 {
			views = []string{"ISO"}
		}
	}
	for i, v := range views {
		views[i] = strings.ToUpper(v)
		if _, ok := sheetViews[views[i]]; !ok {
			return nil, fmt.Errorf("view %q: want FRONT, BACK, LEFT, RIGHT, TOP, BOTTOM or ISO", v)
		}
	}
	if n := len(views) * max(len(in.Frames), 1); n > maxSheetTiles {
		return nil, fmt.Errorf("%d views x %d frames is %d renders; at most %d in one sheet", len(views), len(in.Frames), n, maxSheetTiles)
	}
	size := in.Size
	if size == 0 {
		size = 512
		if len(in.Frames) > 0 {
			size = 320 // more tiles: keep the sheet a readable size
		}
	}
	size = min(max(size, 64), 1024)
	engine, err := renderEngine(or(in.Engine, "WORKBENCH"))
	if err != nil {
		return nil, err
	}

	// Save what the renders change; put it back however this ends.
	res, err := s.batch(ctx, req, "", bridge.Get(scenePath).Props(map[string]string{
		"camera": "camera.name",
		"rx":     "render.resolution_x",
		"ry":     "render.resolution_y",
		"color":  "display.shading.color_type",
		"frame":  "frame_current",
	}))
	if err != nil {
		return nil, err
	}
	saved, err := decode[struct {
		Camera *string `json:"camera"`
		RX     int     `json:"rx"`
		RY     int     `json:"ry"`
		Color  string  `json:"color"`
		Frame  int     `json:"frame"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	frames := in.Frames
	if len(frames) == 0 {
		frames = []int{saved.Frame}
	}
	// Frame the subject wherever it goes: bounds at one frame cut off a
	// walk cycle's stride or a door's swing.
	var lo, hi vec3
	for i, f := range frames {
		if len(in.Frames) > 0 {
			if _, err := s.batch(ctx, req, "", bridge.Call(scenePath+".frame_set", f)); err != nil {
				return nil, err
			}
		}
		l, h, err := s.worldBounds(ctx, req, in.Objects)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			lo, hi = l, h
		}
		for k := 0; k < 3; k++ {
			lo[k], hi[k] = math.Min(lo[k], l[k]), math.Max(hi[k], h[k])
		}
	}
	center := lo.add(hi).scale(0.5)
	ext := hi.sub(lo)
	radius := math.Max(ext.len()/2, 0.01)

	defer func() {
		restore := []bridge.Step{
			bridge.Set(scenePath, map[string]any{"render.resolution_x": saved.RX, "render.resolution_y": saved.RY, "display.shading.color_type": saved.Color}),
			bridge.Call(scenePath+".frame_set", saved.Frame),
		}
		if saved.Camera != nil {
			restore = append(restore, bridge.Set(scenePath, map[string]any{"camera": bridge.Ref(bridge.Obj(*saved.Camera))}))
		}
		bg := context.WithoutCancel(ctx)
		if res, err := s.batch(bg, req, "", bridge.List("bpy.data.objects", "name"), bridge.List("bpy.data.cameras", "name")); err == nil {
			objs, _ := names(res[0])
			cams, _ := names(res[1])
			// The object first: removing the camera data under it would
			// leave an empty behind.
			if slices.Contains(objs, sheetCam) {
				restore = append(restore, bridge.Call("bpy.data.objects.remove", bridge.Ref(bridge.Obj(sheetCam))))
			}
			if slices.Contains(cams, sheetCam) {
				restore = append(restore, bridge.Call("bpy.data.cameras.remove", bridge.Ref(bridge.Item("bpy.data.cameras", sheetCam))))
			}
		}
		_, _ = s.batch(bg, req, "", restore...)
	}()

	cam := bridge.Obj(sheetCam)
	if _, err := s.batch(ctx, req, "",
		bridge.Call("bpy.data.cameras.new", sheetCam),
		bridge.Call("bpy.data.objects.new", sheetCam, bridge.Ref("$0")),
		bridge.Call("bpy.context.scene.collection.objects.link", bridge.Ref("$1")),
		bridge.Set(scenePath, map[string]any{
			"render.resolution_x": size, "render.resolution_y": size,
			// Workbench shows image textures (marble, leather), not one grey.
			"display.shading.color_type": "TEXTURE",
		}),
	); err != nil {
		return nil, err
	}

	var tiles []imagecap.Tile
	total := len(views) * len(frames)
	for fi, f := range frames {
		if len(in.Frames) > 0 {
			if _, err := s.batch(ctx, req, "", bridge.Call(scenePath+".frame_set", f)); err != nil {
				return nil, err
			}
		}
		for vi, v := range views {
			tile, err := s.sheetTile(ctx, req, cam, v, center, ext, radius, engine)
			if err != nil {
				return nil, err
			}
			if len(in.Frames) > 0 {
				tile.Label += fmt.Sprintf(", frame %d", f)
			}
			tiles = append(tiles, tile)
			s.progress(ctx, req, float64(fi*len(views)+vi+1), float64(total), tile.Label)
		}
	}
	sheet, err := imagecap.Sheet(tiles)
	if err != nil {
		return nil, err
	}
	img, err := imagecap.Fit(sheet)
	if err != nil {
		return nil, err
	}
	shown := strings.Join(views, ", ")
	if len(in.Frames) > 0 {
		shown += fmt.Sprintf(" at frames %v", in.Frames)
	}
	caption := fmt.Sprintf("contact sheet: %s (%dx%d); frames %.3g x %.3g x %.3g m centred on [%.3g, %.3g, %.3g]",
		shown, img.Width, img.Height, ext[0], ext[1], ext[2], center[0], center[1], center[2])
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: caption},
		&mcp.ImageContent{Data: img.Data, MIMEType: img.MIMEType},
	}}, nil
}

// worldBounds is the world-space bounding box of objects (default: every
// visible mesh in the scene).
func (s *Server) worldBounds(ctx context.Context, req *mcp.CallToolRequest, objects []string) (vec3, vec3, error) {
	if len(objects) == 0 {
		res, err := s.batch(ctx, req, "", bridge.List(scenePath+".objects").Props(map[string]string{
			"name": "name", "type": "type", "visible": "=_o.visible_get()",
		}))
		if err != nil {
			return vec3{}, vec3{}, err
		}
		all, err := decode[[]struct {
			Name    string `json:"name"`
			Type    string `json:"type"`
			Visible bool   `json:"visible"`
		}](res[0])
		if err != nil {
			return vec3{}, vec3{}, err
		}
		for _, o := range all {
			if o.Type == "MESH" && o.Visible {
				objects = append(objects, o.Name)
			}
		}
		if len(objects) == 0 {
			return vec3{}, vec3{}, fmt.Errorf("no visible meshes to frame; name the objects")
		}
	}
	var steps []bridge.Step
	for _, o := range objects {
		steps = append(steps, bridge.Get(bridge.Obj(o), "matrix_world", "bound_box").Depth(3))
	}
	res, err := s.batch(ctx, req, "", steps...)
	if err != nil {
		return vec3{}, vec3{}, err
	}
	lo := vec3{math.Inf(1), math.Inf(1), math.Inf(1)}
	hi := vec3{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
	for _, r := range res {
		got, err := decode[struct {
			MW  [][]float64 `json:"matrix_world"`
			Box [][]float64 `json:"bound_box"`
		}](r)
		if err != nil {
			return vec3{}, vec3{}, err
		}
		for _, c := range worldCorners(got.MW, got.Box) {
			for i := range 3 {
				lo[i], hi[i] = math.Min(lo[i], c[i]), math.Max(hi[i], c[i])
			}
		}
	}
	return lo, hi, nil
}
