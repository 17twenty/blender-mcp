package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// waitJob polls blender_job_status with wait_seconds until the job ends.
func (s *session) waitJob(id any) reply {
	s.t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		r := s.must("blender_job_status", map[string]any{"job_id": id, "wait_seconds": 50})
		if r.json["state"] != "running" {
			return r
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("job %v still running: %s", id, r.text)
		}
	}
}

func startedJob(t *testing.T, r reply, tool string) any {
	t.Helper()
	if r.json["job_id"] == nil || r.json["tool"] != tool {
		t.Fatalf("want {job_id, tool: %s} at once: %s", tool, r.text)
	}
	return r.json["job_id"]
}

func TestBackgroundJobs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	base := newSession(t, ctx)
	dir := t.TempDir()
	anim := func(sub string, end int, engine string, size int, bg bool) map[string]any {
		a := map[string]any{"directory": filepath.Join(dir, sub), "frame_start": 1, "frame_end": end, "engine": engine, "resolution_x": size, "resolution_y": size}
		if bg {
			a["background"] = true
		}
		return a
	}

	t.Run("render_animation in the background matches the direct call", func(t *testing.T) {
		s := &session{t: t, ctx: base.ctx, cs: base.cs}
		direct := s.must("blender_render_animation", anim("direct", 3, "WORKBENCH", 16, false))
		began := time.Now()
		start := s.must("blender_render_animation", anim("bg", 3, "WORKBENCH", 16, true))
		id := startedJob(t, start, "blender_render_animation")
		if d := time.Since(began); d > 5*time.Second {
			t.Errorf("starting took %s; it should return at once", d)
		}
		r := s.waitJob(id)
		if r.json["state"] != "done" {
			t.Fatalf("want done: %s", r.text)
		}
		res, _ := r.json["result"].(map[string]any)
		if !slices.Equal(sortedKeys(res), sortedKeys(direct.json)) || res["rendered"] != direct.json["rendered"] || res["rendered"] != 3.0 {
			t.Errorf("job result %v, want the direct call's fields %v", res, direct.json)
		}
		if r.json["started"] == nil || r.json["elapsed_seconds"] == nil {
			t.Errorf("want started and elapsed_seconds: %s", r.text)
		}
		if p, _ := r.json["progress"].(map[string]any); p == nil || p["fraction"] != 1.0 {
			t.Errorf("want progress fraction 1 when done: %s", r.text)
		}
		for _, f := range []string{"f0001.png", "f0002.png", "f0003.png"} {
			if _, err := os.Stat(filepath.Join(dir, "bg", f)); err != nil {
				t.Errorf("frame missing: %v", err)
			}
		}

		// A finished job stays readable, and the list shows it.
		again := s.must("blender_job_status", map[string]any{"job_id": id})
		if again.json["state"] != "done" || again.json["result"] == nil {
			t.Errorf("finished job no longer readable: %s", again.text)
		}
		list := s.must("blender_job_status", map[string]any{})
		if jobs, _ := list.json["jobs"].([]any); len(jobs) == 0 || !strings.Contains(list.text, "blender_render_animation") {
			t.Errorf("want the job listed: %s", list.text)
		}
	})

	t.Run("other Blender calls are refused while a job runs", func(t *testing.T) {
		s := &session{t: t, ctx: base.ctx, cs: base.cs}
		start := s.must("blender_batch", map[string]any{"background": true, "calls": []map[string]any{
			{"tool": "blender_execute_python", "args": map[string]any{"code": "import time\ntime.sleep(4)"}},
			{"tool": "blender_create_object", "args": map[string]any{"type": "CUBE", "name": "JobCube"}},
		}})
		id := startedJob(t, start, "blender_batch")
		busy := s.call("blender_list_objects", map[string]any{})
		if !busy.isErr || !strings.Contains(busy.text, "Blender is busy with job") || !strings.Contains(busy.text, "blender_batch") || !strings.Contains(busy.text, "blender_job_status") {
			t.Errorf("want the busy refusal: %s", busy.text)
		}
		second := s.call("blender_render_animation", anim("second", 1, "WORKBENCH", 16, true))
		if !second.isErr || !strings.Contains(second.text, "busy") {
			t.Errorf("want a second job refused as busy: %s", second.text)
		}
		st := s.must("blender_job_status", map[string]any{"job_id": id})
		if st.json["state"] != "running" {
			t.Errorf("want running: %s", st.text)
		}
		r := s.waitJob(id)
		res, _ := r.json["result"].(map[string]any)
		if r.json["state"] != "done" || res["ok"] != true {
			t.Fatalf("want the batch done with both calls: %s", r.text)
		}
		// The batch's own calls ran; afterwards Blender is free again.
		objs := s.must("blender_list_objects", map[string]any{})
		if !strings.Contains(objs.text, "JobCube") {
			t.Errorf("the batch's cube is missing: %s", objs.text)
		}
	})

	t.Run("a cancelled job ends as cancelled", func(t *testing.T) {
		s := &session{t: t, ctx: base.ctx, cs: base.cs}
		const frames = 200
		start := s.must("blender_render_animation", anim("cancel", frames, "CYCLES", 32, true))
		id := startedJob(t, start, "blender_render_animation")
		// Let it write a frame first: progress arrives while frame 1 is still
		// rendering, and on a loaded machine cancelling then leaves nothing on
		// disk, which is right but not what this checks.
		deadline := time.Now().Add(2 * time.Minute)
		for {
			st := s.must("blender_job_status", map[string]any{"job_id": id})
			if st.json["state"] != "running" {
				t.Fatalf("ended before it could be cancelled: %s", st.text)
			}
			if done, _ := filepath.Glob(filepath.Join(dir, "cancel", "f*.png")); len(done) > 0 {
				t.Logf("progress before cancel: %v", st.json["progress"])
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no frame written: %s", st.text)
			}
			time.Sleep(200 * time.Millisecond)
		}
		s.must("blender_job_cancel", map[string]any{"job_id": id})
		r := s.waitJob(id)
		if r.json["state"] != "cancelled" || r.json["error"] == nil {
			t.Fatalf("want cancelled with the error: %s", r.text)
		}
		got, _ := filepath.Glob(filepath.Join(dir, "cancel", "f*.png"))
		if len(got) == 0 || len(got) >= frames {
			t.Errorf("want the finished frames kept and the rest not rendered: %d of %d on disk", len(got), frames)
		}
		if r := s.call("blender_list_objects", map[string]any{}); r.isErr {
			t.Errorf("Blender still refused after the job ended: %s", r.text)
		}
	})
}
