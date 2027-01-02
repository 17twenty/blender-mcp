package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

func TestDescribeDevice(t *testing.T) {
	m2 := []string{"Apple M2 (GPU - 10 cores)"}
	for _, c := range []struct {
		scene, typ string
		gpus       []string
		cpu        bool
		want       string
	}{
		{"CPU", "NONE", nil, false, "CPU"},
		{"CPU", "METAL", m2, false, "CPU (a METAL GPU, Apple M2 (GPU - 10 cores), is enabled in Preferences but the scene's device is CPU"},
		{"GPU", "METAL", m2, false, "GPU (METAL: Apple M2 (GPU - 10 cores))"},
		{"GPU", "METAL", m2, true, "GPU (METAL: Apple M2 (GPU - 10 cores)) + CPU"},
		{"GPU", "NONE", nil, false, "CPU (the scene's device is GPU, but no GPU is enabled"},
		// Factory settings on a Mac: compute type METAL, nothing ticked
		// (TestCyclesDeviceFactoryGPUFallback measures that this renders on CPU).
		{"GPU", "METAL", nil, false, "CPU (the scene's device is GPU, but no GPU is enabled in Preferences > System > Cycles Render Devices, so Cycles renders on the CPU, with no warning or error)"},
		{"GPU", "METAL", nil, true, "CPU (the scene's device is GPU, but no GPU is enabled"},
	} {
		if got := describeDevice(c.scene, c.typ, c.gpus, c.cpu); !strings.HasPrefix(got, c.want) {
			t.Errorf("describeDevice(%s, %s, %v, %v) = %q, want prefix %q", c.scene, c.typ, c.gpus, c.cpu, got, c.want)
		}
	}
}

// progressSession is newSession with a client that asks for, and records,
// progress notifications.
func progressSession(t *testing.T, ctx context.Context) (*session, func() []*mcp.ProgressNotificationParams) {
	t.Helper()
	if os.Getenv("BLENDER_MCP_INTEGRATION") == "" {
		t.Skip("set BLENDER_MCP_INTEGRATION=1 to run against a real Blender")
	}
	m := bridge.NewManager(bridge.Config{Mode: bridge.ModeHeadless, Log: testLog{t}})
	t.Cleanup(m.Close)
	ct, st := mcp.NewInMemoryTransports()
	if _, err := New(m, "test", Options{Python: true}).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []*mcp.ProgressNotificationParams
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			got = append(got, r.Params)
			mu.Unlock()
		},
	}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return &session{t: t, ctx: ctx, cs: cs}, func() []*mcp.ProgressNotificationParams {
		mu.Lock()
		defer mu.Unlock()
		return append([]*mcp.ProgressNotificationParams(nil), got...)
	}
}

func (s *session) callWithProgress(name string, args map[string]any) reply {
	s.t.Helper()
	params := &mcp.CallToolParams{Name: name, Arguments: args}
	params.SetProgressToken(name)
	res, err := s.cs.CallTool(s.ctx, params)
	if err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
	r := reply{isErr: res.IsError}
	for _, c := range res.Content {
		if c, ok := c.(*mcp.TextContent); ok {
			r.text += c.Text
		}
	}
	_ = json.Unmarshal([]byte(r.text), &r.json)
	return r
}

// sceneState is what render_animation must leave as it found it.
func sceneState(s *session) string {
	s.t.Helper()
	r := s.must("blender_get", map[string]any{"path": "bpy.context.scene", "props": []string{
		"frame_current", "camera", "render.filepath", "render.image_settings.file_format",
		"render.resolution_x", "render.resolution_y", "render.resolution_percentage", "render.engine",
	}})
	n := s.must("blender_get", map[string]any{"path": "bpy.data.scenes"})
	s.t.Logf("scenes: %s", n.text)
	return r.text + " " + n.text
}

// TestRenderAnimation renders three tiny frames with an MP4, resumes, and
// checks the scene is as it was, after success and after a failure.
func TestRenderAnimation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s, progress := progressSession(t, ctx)
	dir := filepath.Join(t.TempDir(), "anim")

	s.must("blender_set_frame", map[string]any{"current": 7})
	s.must("blender_set", map[string]any{"path": "bpy.context.scene.render", "values": map[string]any{"filepath": "/tmp/keep_me_", "image_settings.file_format": "JPEG"}})
	before := sceneState(s)

	args := map[string]any{"directory": dir, "frame_start": 1, "frame_end": 3, "engine": "WORKBENCH",
		"resolution_x": 32, "resolution_y": 32, "mp4": true}
	r := s.callWithProgress("blender_render_animation", args)
	if r.isErr {
		t.Fatal(r.text)
	}
	if r.json["rendered"] != 3.0 || r.json["skipped"] != 0.0 || r.json["engine"] != "BLENDER_WORKBENCH" {
		t.Errorf("result %s", r.text)
	}
	if _, ok := r.json["cycles_device"]; ok {
		t.Errorf("Workbench render reported a Cycles device: %s", r.text)
	}
	for _, f := range []string{"f0001.png", "f0002.png", "f0003.png"} {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width != 32 || cfg.Height != 32 {
			t.Errorf("%s: %dx%d %v, want 32x32 PNG", f, cfg.Width, cfg.Height, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*partial*")); len(left) > 0 {
		t.Errorf("partial frames left: %v", left)
	}
	mp4, err := os.ReadFile(filepath.Join(dir, "animation.mp4"))
	if err != nil || len(mp4) < 12 || string(mp4[4:8]) != "ftyp" {
		t.Errorf("animation.mp4: %d bytes, %v; want an MP4 (ftyp box)", len(mp4), err)
	}
	if probe, err := exec.LookPath("ffprobe"); err == nil {
		out, err := exec.Command(probe, "-v", "error", "-count_frames", "-select_streams", "v:0",
			"-show_entries", "stream=codec_name,width,height,nb_read_frames", "-of", "csv=p=0", filepath.Join(dir, "animation.mp4")).Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != "h264,32,32,3" {
			t.Errorf("ffprobe animation.mp4: %q %v, want h264,32,32,3", got, err)
		}
	}
	if r.json["mp4"] != filepath.Join(dir, "animation.mp4") {
		t.Errorf("mp4 = %v", r.json["mp4"])
	}
	if after := sceneState(s); after != before {
		t.Errorf("scene changed:\nbefore %s\nafter  %s", before, after)
	}
	ps := progress()
	if len(ps) < 3 {
		t.Errorf("%d progress notifications, want one per frame at least", len(ps))
	}
	for _, p := range ps {
		t.Logf("progress %.3f/%v %s", p.Progress, p.Total, p.Message)
	}
	for i := 1; i < len(ps); i++ {
		if ps[i].Progress <= ps[i-1].Progress {
			t.Errorf("progress fell or stalled: %v then %v (%q)", ps[i-1].Progress, ps[i].Progress, ps[i].Message)
		}
	}

	// A rerun resumes: only the missing frame is rendered.
	if err := os.Remove(filepath.Join(dir, "f0002.png")); err != nil {
		t.Fatal(err)
	}
	delete(args, "mp4")
	r = s.must("blender_render_animation", args)
	if r.json["rendered"] != 1.0 || r.json["skipped"] != 2.0 {
		t.Errorf("resume: %s, want 1 rendered, 2 skipped", r.text)
	}
	r = s.must("blender_render_animation", args)
	if r.json["rendered"] != 0.0 || r.json["skipped"] != 3.0 {
		t.Errorf("rerun: %s, want all 3 skipped", r.text)
	}

	// A failing render leaves the scene as it was too.
	args["overwrite"] = true
	args["camera"] = "NoSuchCamera"
	if r = s.call("blender_render_animation", args); !r.isErr {
		t.Errorf("render from a missing camera succeeded: %s", r.text)
	} else if !strings.Contains(r.text, "NoSuchCamera") || !strings.Contains(r.text, "frame 1") {
		t.Errorf("failure %q should name the camera and the frame", r.text)
	}
	if after := sceneState(s); after != before {
		t.Errorf("scene changed after a failure:\nbefore %s\nafter  %s", before, after)
	}
}

// TestCyclesDevice sets the Cycles device and checks every render tool
// says which device Cycles renders on.
func TestCyclesDevice(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s := newSession(t, ctx)

	if r := s.call("blender_set_render_settings", map[string]any{"device": "TPU"}); !r.isErr {
		t.Errorf("device TPU accepted: %s", r.text)
	}
	r := s.must("blender_set_render_settings", map[string]any{"engine": "CYCLES", "samples": 1, "device": "cpu"})
	if d, _ := r.json["cycles_device"].(string); !strings.HasPrefix(d, "CPU") {
		t.Errorf("device CPU: cycles_device %q", d)
	}
	r = s.must("blender_set_render_settings", map[string]any{"device": "GPU"})
	gpu, _ := r.json["cycles_device"].(string)
	if !strings.HasPrefix(gpu, "GPU (") && !strings.HasPrefix(gpu, "CPU (the scene's device is GPU") {
		t.Errorf("device GPU: cycles_device %q", gpu)
	}
	t.Logf("with device GPU, Cycles renders on: %s", gpu)
	if got := s.must("blender_get", map[string]any{"path": "bpy.context.scene.cycles.device"}).text; !strings.Contains(got, "GPU") {
		t.Errorf("scene cycles.device = %s", got)
	}

	img := s.call("blender_render", map[string]any{"resolution_x": 32, "resolution_y": 32})
	if img.isErr || !strings.Contains(img.text, "Cycles on "+gpu) {
		t.Errorf("blender_render caption %q, want it to name %q", img.text, gpu)
	}
	r = s.must("blender_render_animation", map[string]any{"directory": t.TempDir(), "frame_start": 1, "frame_end": 1,
		"resolution_x": 32, "resolution_y": 32})
	if r.json["cycles_device"] != gpu || r.json["engine"] != "CYCLES" {
		t.Errorf("render_animation: %s, want cycles_device %q", r.text, gpu)
	}
}

// gpuFallbackCheck renders 16x16 with Cycles and the scene's device set to
// os.environ["DEVICE"], in a Blender started with --factory-startup so no
// GPU is ticked and the user's preferences are not read. It never ticks a
// device, and exits 3 without rendering if one is ticked anyway.
const gpuFallbackCheck = `import bpy, os, sys
prefs = bpy.context.preferences.addons["cycles"].preferences
ticked = [d.name for d in prefs.devices if d.use and d.type != "CPU"]
print("FALLBACK compute_device_type=%s ticked=%s" % (prefs.compute_device_type, ticked))
if ticked:
    sys.exit(3)
sc = bpy.context.scene
sc.render.engine = "CYCLES"
sc.cycles.device = os.environ["DEVICE"]
sc.cycles.samples = 1
sc.render.resolution_x = sc.render.resolution_y = 16
sc.render.resolution_percentage = 100
sc.render.filepath = os.environ["OUT"]
bpy.ops.render.render(write_still=True)
print("FALLBACK rendered device=%s" % sc.cycles.device)
`

// TestCyclesDeviceFactoryGPUFallback measures what Cycles does with the scene's
// device GPU and no GPU ticked in the preferences: it renders on the CPU,
// without an error or warning, and logs the same devices and kernels as
// with device CPU. describeDevice says that for this state.
// It sets the scene's device to GPU (nothing ticked, so Cycles only lists
// the GPU), so it is named to fall under -skip 'TestCyclesDevice' while a
// live GPU render must not be disturbed; run it on its own with -run.
func TestCyclesDeviceFactoryGPUFallback(t *testing.T) {
	// A measurement of one machine's Cycles (its device list and log lines,
	// taken on macOS with Metal), not a check CI can make: it runs only
	// when asked for.
	if os.Getenv("BLENDER_MCP_GPU_CHECK") == "" {
		t.Skip("set BLENDER_MCP_GPU_CHECK=1 (with BLENDER_MCP_INTEGRATION=1) to measure this machine's GPU fallback")
	}
	if os.Getenv("BLENDER_MCP_INTEGRATION") == "" {
		t.Skip("set BLENDER_MCP_INTEGRATION=1 to run against a real Blender")
	}
	exe, err := bridge.FindBlender()
	if err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := func(device string) (deviceLines []string, prefsLine string) {
		out := filepath.Join(t.TempDir(), device+".png")
		cmd := exec.CommandContext(ctx, exe, "--background", "--factory-startup", "--python-exit-code", "1",
			"--python-expr", gpuFallbackCheck, "--debug-cycles")
		cmd.Env = append(os.Environ(), "DEVICE="+device, "OUT="+out)
		log, err := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code == 3 {
			t.Fatalf("a GPU is ticked even with --factory-startup; not rendering:\n%s", log)
		}
		if err != nil {
			t.Fatalf("device %s: render failed: %v\n%s", device, err, log)
		}
		if st, err := os.Stat(out); err != nil || st.Size() == 0 {
			t.Fatalf("device %s: no image written: %v", device, err)
		}
		for _, l := range strings.Split(string(log), "\n") {
			if strings.HasPrefix(l, "FALLBACK compute_device_type=") {
				prefsLine = l
			}
			if strings.Contains(strings.ToLower(l), "warning") {
				t.Errorf("device %s: warning: %s", device, l)
			}
			// Cycles' device and kernel choice, without the timestamp.
			if _, rest, ok := strings.Cut(l, "cycles "); ok && (strings.Contains(rest, "device") || strings.Contains(rest, "kernel")) &&
				!strings.Contains(rest, "memory") && !strings.Contains(rest, "sent to the device") {
				deviceLines = append(deviceLines, strings.TrimSpace(rest))
			}
		}
		return deviceLines, prefsLine
	}
	gpu, prefs := run("GPU")
	cpu, _ := run("CPU")
	t.Logf("%s; device GPU logs %q", prefs, gpu)
	if !slices.Contains(gpu, "| Using default CPU kernels.") || !slices.Equal(gpu, cpu) {
		t.Errorf("device GPU with no GPU ticked should run as device CPU does:\n GPU: %q\n CPU: %q", gpu, cpu)
	}
	typ, _, _ := strings.Cut(strings.TrimPrefix(prefs, "FALLBACK compute_device_type="), " ")
	if got := describeDevice("GPU", typ, nil, false); !strings.HasPrefix(got, "CPU (the scene's device is GPU") {
		t.Errorf("describeDevice for this state = %q, want the CPU fallback", got)
	}
}
