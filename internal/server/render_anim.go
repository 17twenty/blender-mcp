package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// ---------------------------------------------------------------------------
// Which device Cycles renders on
// ---------------------------------------------------------------------------

const cyclesPrefs = `bpy.context.preferences.addons["cycles"].preferences`

// cyclesDevice says which device Cycles will render the scene on, the way
// Cycles itself decides it: the scene's device (CPU by default, whatever
// the preferences say) and, for GPU, a device of the preferences' compute
// type that is ticked. A scene set to GPU with no such device renders on
// the CPU with no warning or error (measured on Blender 5.3.1, factory
// settings: compute type METAL, no device ticked; a 16x16 render succeeds
// and Cycles logs the same devices and CPU kernels as with device CPU; see
// TestCyclesDeviceFactoryGPUFallback), so that is said too. It only reads the
// preferences.
func (s *Server) cyclesDevice(ctx context.Context, req *mcp.CallToolRequest) (string, error) {
	res, err := s.batch(ctx, req, "",
		bridge.Get(scenePath).Props(map[string]string{"device": "cycles.device"}),
		bridge.Get(cyclesPrefs).Props(map[string]string{"type": "compute_device_type"}),
		bridge.List(cyclesPrefs+".devices", "name", "type", "use"))
	if err != nil {
		return "", err
	}
	scene, err := decode[struct{ Device string }](res[0])
	if err != nil {
		return "", err
	}
	prefs, err := decode[struct{ Type string }](res[1])
	if err != nil {
		return "", err
	}
	devices, err := decode[[]struct {
		Name string
		Type string
		Use  bool
	}](res[2])
	if err != nil {
		return "", err
	}
	var gpus []string
	cpuToo := false
	for _, d := range devices {
		switch {
		case !d.Use:
		case d.Type == "CPU":
			cpuToo = true
		case prefs.Type != "" && prefs.Type != "NONE" && d.Type == prefs.Type:
			gpus = append(gpus, d.Name)
		}
	}
	return describeDevice(scene.Device, prefs.Type, gpus, cpuToo), nil
}

func describeDevice(scene, computeType string, gpus []string, cpuToo bool) string {
	if strings.EqualFold(scene, "GPU") {
		if len(gpus) == 0 {
			return "CPU (the scene's device is GPU, but no GPU is enabled in Preferences > System > Cycles Render Devices, so Cycles renders on the CPU, with no warning or error)"
		}
		d := fmt.Sprintf("GPU (%s: %s)", computeType, strings.Join(gpus, ", "))
		if cpuToo {
			d += " + CPU"
		}
		return d
	}
	if len(gpus) > 0 {
		return fmt.Sprintf("CPU (a %s GPU, %s, is enabled in Preferences but the scene's device is CPU; blender_set_render_settings device=GPU renders on it)", computeType, strings.Join(gpus, ", "))
	}
	return "CPU"
}

// engineDevice is cyclesDevice when engine (or, if "", the scene's) is
// Cycles, else "": EEVEE and Workbench have no device choice.
func (s *Server) engineDevice(ctx context.Context, req *mcp.CallToolRequest, engine string) string {
	if engine == "" {
		res, err := s.batch(ctx, req, "", bridge.Get(scenePath+".render", "engine"))
		if err != nil {
			return ""
		}
		got, err := decode[struct{ Engine string }](res[0])
		if err != nil {
			return ""
		}
		engine = got.Engine
	}
	if engine != "CYCLES" {
		return ""
	}
	d, err := s.cyclesDevice(ctx, req)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return d
}

// overrideResolution sets the scene's resolution for one render and
// returns what puts it back (a no-op when neither is given).
func (s *Server) overrideResolution(ctx context.Context, req *mcp.CallToolRequest, x, y int) (func(), error) {
	if x < 0 || y < 0 || x > 16384 || y > 16384 {
		return nil, fmt.Errorf("resolution %dx%d: want 1-16384 pixels a side", x, y)
	}
	if x == 0 && y == 0 {
		return func() {}, nil
	}
	res, err := s.batch(ctx, req, "", bridge.Get(scenePath+".render", "resolution_x", "resolution_y"))
	if err != nil {
		return nil, err
	}
	was, err := decode[struct {
		X int `json:"resolution_x"`
		Y int `json:"resolution_y"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	set := map[string]any{}
	if x > 0 {
		set["resolution_x"] = x
	}
	if y > 0 {
		set["resolution_y"] = y
	}
	if _, err := s.batch(ctx, req, "", bridge.Set(scenePath+".render", set)); err != nil {
		return nil, err
	}
	return func() {
		_, _ = s.batch(context.WithoutCancel(ctx), req, "", bridge.Set(scenePath+".render", map[string]any{"resolution_x": was.X, "resolution_y": was.Y}))
	}, nil
}

// ---------------------------------------------------------------------------
// Animation
// ---------------------------------------------------------------------------

type renderAnimationIn struct {
	Directory            string `json:"directory" jsonschema:"folder for the frames (created if missing); frame N is written as fNNNN.png (f0001.png ...)"`
	FrameStart           *int   `json:"frame_start,omitempty" jsonschema:"first frame; default the scene's frame_start"`
	FrameEnd             *int   `json:"frame_end,omitempty" jsonschema:"last frame, inclusive; default the scene's frame_end"`
	Camera               string `json:"camera,omitempty" jsonschema:"camera object to render from; default the scene camera (camera markers still switch it per frame)"`
	Engine               string `json:"engine,omitempty" jsonschema:"CYCLES, EEVEE or WORKBENCH; default the scene's"`
	ResolutionPercentage int    `json:"resolution_percentage,omitempty" jsonschema:"percentage of the resolution, 1-100; lower is faster"`
	ResolutionX          int    `json:"resolution_x,omitempty" jsonschema:"width in pixels for these renders only"`
	ResolutionY          int    `json:"resolution_y,omitempty" jsonschema:"height in pixels for these renders only"`
	Overwrite            bool   `json:"overwrite,omitempty" jsonschema:"render every frame again; by default frames already in the directory are kept, so a rerun resumes where the last one stopped"`
	MP4                  bool   `json:"mp4,omitempty" jsonschema:"also encode the range's frames into DIRECTORY/animation.mp4 (H.264, at the scene's frame rate) with Blender's own FFmpeg output"`
	Background           bool   `json:"background,omitempty" jsonschema:"start as a background job and return {job_id} at once; follow it with blender_job_status and blender_job_cancel. Use it when the call may run for minutes: clients cut calls off after a fixed time"`
}

func (in renderAnimationIn) inBackground() bool { return in.Background }

type renderAnimationOut struct {
	Directory    string  `json:"directory"`
	Pattern      string  `json:"pattern"`
	FrameStart   int     `json:"frame_start"`
	FrameEnd     int     `json:"frame_end"`
	Rendered     int     `json:"rendered"`
	Skipped      int     `json:"skipped"`
	Engine       string  `json:"engine"`
	CyclesDevice string  `json:"cycles_device,omitempty"`
	Seconds      float64 `json:"seconds"`
	MP4          string  `json:"mp4,omitempty"`
}

func framePath(dir string, f int) string { return filepath.Join(dir, fmt.Sprintf("f%04d.png", f)) }

// frameDone is a frame already on disk: a PNG whose header reads. Frames
// are written under a temporary name and renamed when complete, so a
// partial one only exists after a crash mid-write; the check costs little.
func frameDone(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = png.DecodeConfig(f)
	return err == nil
}

func (s *Server) registerRenderAnimation() {
	add(s, &mcp.Tool{
		Name: "blender_render_animation",
		Description: "Render a frame range to PNG frames (DIRECTORY/f0001.png ...), one render per frame with progress as it goes, so long animations do not time out. " +
			"Frames already in the directory are skipped: if a run is cut short, call it again to resume. Optionally encodes an MP4 from the frames. " +
			"The scene's frame, camera, resolution, output path and file format are put back afterwards, also when it fails.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in renderAnimationIn) (any, error) {
		if in.Directory == "" {
			return nil, errors.New("directory is required: the folder the frames are written to")
		}
		if strings.HasPrefix(in.Directory, "//") {
			return nil, fmt.Errorf("directory %q: give an absolute path (or ~/...), not Blender's //relative form; the server checks which frames exist", in.Directory)
		}
		dir := absPath(in.Directory)
		eng, err := renderEngine(in.Engine)
		if err != nil {
			return nil, err
		}
		if in.ResolutionPercentage < 0 || in.ResolutionPercentage > 100 {
			return nil, fmt.Errorf("resolution_percentage is %d: want 1-100", in.ResolutionPercentage)
		}

		res, err := s.batch(ctx, req, "", bridge.Get(scenePath).Props(map[string]string{
			"frame_current": "frame_current", "frame_start": "frame_start", "frame_end": "frame_end",
			"engine": "render.engine", "camera": "camera",
		}))
		if err != nil {
			return nil, err
		}
		scene, err := decode[struct {
			Current int             `json:"frame_current"`
			Start   int             `json:"frame_start"`
			End     int             `json:"frame_end"`
			Engine  string          `json:"engine"`
			Camera  json.RawMessage `json:"camera"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		start, end := scene.Start, scene.End
		if in.FrameStart != nil {
			start = *in.FrameStart
		}
		if in.FrameEnd != nil {
			end = *in.FrameEnd
		}
		if start < 0 || end < start {
			return nil, fmt.Errorf("frame range %d-%d: want 0 <= frame_start <= frame_end", start, end)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if eng == "" {
			eng = scene.Engine
		}

		// The render command puts back the engine, output path and file
		// format itself; the frame and camera are this tool's to restore.
		camera := any(nil)
		if len(scene.Camera) > 0 && string(scene.Camera) != "null" {
			camera = scene.Camera
		}
		defer s.batch(context.WithoutCancel(ctx), req, "",
			bridge.Call(scenePath+".frame_set", scene.Current),
			bridge.Set(scenePath, map[string]any{"camera": camera}))
		restore, err := s.overrideResolution(ctx, req, in.ResolutionX, in.ResolutionY)
		if err != nil {
			return nil, err
		}
		defer restore()

		var todo []int
		for f := start; f <= end; f++ {
			if in.Overwrite || !frameDone(framePath(dir, f)) {
				todo = append(todo, f)
			}
		}
		out := renderAnimationOut{
			Directory: dir, Pattern: filepath.Join(dir, "f####.png"), FrameStart: start, FrameEnd: end,
			Skipped: end - start + 1 - len(todo), Engine: eng,
			CyclesDevice: s.engineDevice(ctx, req, eng),
		}
		total := float64(end - start + 1)
		done := float64(out.Skipped)
		began := time.Now()
		if out.Skipped > 0 {
			s.progress(ctx, req, done, total, fmt.Sprintf("%d of %d frames already on disk, skipped", out.Skipped, int(total)))
		}
		for i, f := range todo {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("stopped after %d of %d frames (call again to resume): %w", out.Rendered, len(todo), err)
			}
			label := fmt.Sprintf("frame %d (%d of %d to render)", f, i+1, len(todo))
			lines := 0
			// Strictly rising and below done+1, which the finished frame
			// then reports: MCP wants every notification to increase.
			rctx := withProgress(ctx, func(p bridge.Progress) {
				lines++
				s.progress(ctx, req, done+1-1/float64(lines+1), total, label+": "+p.Message)
			})
			if _, err := s.batch(ctx, req, "", bridge.Call(scenePath+".frame_set", f)); err != nil {
				return nil, err
			}
			final := framePath(dir, f)
			partial := filepath.Join(dir, fmt.Sprintf(".f%04d.partial.png", f))
			var got captureOut
			if err := s.call(rctx, req, "render", renderIn{Camera: in.Camera, Engine: eng, ResolutionPercentage: in.ResolutionPercentage, Path: partial}, &got); err != nil {
				_ = os.Remove(partial)
				return nil, fmt.Errorf("%s: %w (frames before it are on disk; call again to resume)", label, err)
			}
			if err := os.Rename(partial, final); err != nil {
				return nil, err
			}
			out.Rendered++
			done++
			s.progress(ctx, req, done, total, label+" written")
		}
		out.Seconds = float64(time.Since(began).Round(10*time.Millisecond)) / float64(time.Second)
		if in.MP4 {
			mp4, err := s.encodeMP4(ctx, req, dir, start, end)
			if err != nil {
				return nil, fmt.Errorf("the frames are in %s, but encoding the MP4 failed: %w", dir, err)
			}
			out.MP4 = mp4
		}
		return out, nil
	})
}

// encodeMP4 turns DIR/f<start>.png..f<end>.png into DIR/animation.mp4 with
// Blender's FFmpeg output: an image strip in a throwaway scene's sequencer,
// rendered as an animation, then the scene removed. The user's scene is
// not touched, and no ffmpeg binary is needed: Blender ships its own.
func (s *Server) encodeMP4(ctx context.Context, req *mcp.CallToolRequest, dir string, start, end int) (string, error) {
	first := framePath(dir, start)
	f, err := os.Open(first)
	if err != nil {
		return "", err
	}
	cfg, err := png.DecodeConfig(f)
	f.Close()
	if err != nil {
		return "", fmt.Errorf("%s: %w", first, err)
	}
	// H.264 wants even dimensions; a pixel off the odd edge is not missed.
	w, h := cfg.Width&^1, cfg.Height&^1
	if w == 0 || h == 0 {
		return "", fmt.Errorf("frames are %dx%d, too small to encode", cfg.Width, cfg.Height)
	}
	res, err := s.batch(ctx, req, "",
		bridge.Get(scenePath+".render", "fps", "fps_base"),
		bridge.Call("bpy.data.scenes.new", "blender_mcp_encode"))
	if err != nil {
		return "", err
	}
	rate, err := decode[struct {
		FPS  int     `json:"fps"`
		Base float64 `json:"fps_base"`
	}](res[0])
	if err != nil {
		return "", err
	}
	ref, err := decode[struct {
		Ref string `json:"$ref"`
	}](res[1])
	if err != nil || ref.Ref == "" {
		return "", fmt.Errorf("creating the encode scene returned %s", res[1])
	}
	enc := ref.Ref
	defer s.batch(context.WithoutCancel(ctx), req, "", bridge.Call("bpy.data.scenes.remove", bridge.Ref(enc)))

	mp4 := filepath.Join(dir, "animation.mp4")
	n := end - start + 1
	steps := []bridge.Step{
		bridge.Call(enc + ".sequence_editor_create"),
		bridge.Call(enc+".sequence_editor.strips.new_image", "frames", first, 1, 1),
	}
	for fr := start + 1; fr <= end; fr++ {
		steps = append(steps, bridge.Call(enc+`.sequence_editor.strips["frames"].elements.append`, filepath.Base(framePath(dir, fr))))
	}
	steps = append(steps,
		bridge.Set(enc, map[string]any{"frame_start": 1, "frame_end": n}),
		bridge.Set(enc+".render", map[string]any{
			"resolution_x": w, "resolution_y": h, "resolution_percentage": 100,
			"fps": rate.FPS, "fps_base": rate.Base, "use_sequencer": true, "filepath": mp4,
		}),
		// media_type first: in Blender 5 it gates which file formats exist.
		bridge.Set(enc+".render.image_settings", map[string]any{"media_type": "VIDEO"}),
		bridge.Set(enc+".render.image_settings", map[string]any{"file_format": "FFMPEG"}),
		bridge.Set(enc+".render.ffmpeg", map[string]any{"format": "MPEG4", "codec": "H264", "constant_rate_factor": "HIGH"}),
		bridge.Get(enc+".name"),
	)
	got, err := s.batch(ctx, req, "", steps...)
	if err != nil {
		return "", err
	}
	name, err := decode[string](got[len(got)-1])
	if err != nil {
		return "", err
	}
	_ = os.Remove(mp4) // FFmpeg output would otherwise fail or append
	s.progress(ctx, req, float64(n)+0.5, float64(n)+1, fmt.Sprintf("encoding %d frames to %s", n, mp4))
	if _, err := s.batch(ctx, req, "", bridge.Op("render.render", map[string]any{"animation": true, "scene": name})); err != nil {
		return "", err
	}
	if st, err := os.Stat(mp4); err != nil || st.Size() == 0 {
		return "", fmt.Errorf("Blender reported no error but %s was not written", mp4)
	}
	return mp4, nil
}
