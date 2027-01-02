package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBatchIntegration runs blender_batch against a real headless Blender:
// a forced rename is followed by its $result reference, and a render inside
// the batch is saved to a file instead of inlined.
func TestBatchIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_new_file", map[string]any{"empty": true})

	r := s.call("blender_batch", calls(
		map[string]any{"tool": "blender_create_camera", "args": map[string]any{"name": "Cam", "location": []any{6, -6, 4}, "look_at": []any{0, 0, 0}}, "as": "cam"},
		map[string]any{"tool": "blender_create_object", "args": map[string]any{"type": "CUBE", "name": "Thing"}, "as": "first"},
		map[string]any{"tool": "create_object", "args": map[string]any{"type": "CUBE", "name": "Thing"}, "as": "second"},
		map[string]any{"tool": "blender_set_transform", "args": map[string]any{"name": map[string]any{"$result": "second.name"}, "location": []any{3, 0, 0}}, "as": "moved"},
		map[string]any{"tool": "blender_render", "args": map[string]any{"camera": map[string]any{"$result": "cam.name"}, "engine": "WORKBENCH", "resolution_x": 64, "resolution_y": 48, "path": filepath.Join(t.TempDir(), "shot.png")}, "as": "shot"},
	))
	if r.isErr || r.json["ok"] != true {
		t.Fatalf("batch: %s", r.text)
	}
	if r.image != nil {
		t.Error("a batch must not inline images")
	}
	t.Logf("batch result: %s", r.text)
	sums := r.json["calls"].([]any)
	out := func(i int) map[string]any { o, _ := sums[i].(map[string]any)["output"].(map[string]any); return o }
	if out(1)["name"] != "Thing" || out(2)["name"] != "Thing.001" {
		t.Errorf("summaries should carry the names Blender gave: %v / %v", out(1), out(2))
	}
	path, _ := out(4)["path"].(string)
	if path == "" {
		t.Fatalf("the render's summary should give its saved path: %v", sums[4])
	}
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Errorf("render file %s: %v", path, err)
	}

	first := s.must("blender_get_object_info", map[string]any{"name": "Thing"})
	second := s.must("blender_get_object_info", map[string]any{"name": "Thing.001"})
	if loc := fmt.Sprint(first.json["location"]); loc != "[0 0 0]" {
		t.Errorf("Thing moved: %s", loc)
	}
	if loc := fmt.Sprint(second.json["location"]); loc != "[3 0 0]" {
		t.Errorf("Thing.001 should be at [3 0 0] through its reference: %s", loc)
	}
}

// TestBatchIntegrationStopsAtFailure: call 3 of 5 fails. Calls 1-2 stay in
// the scene, 4-5 never ran, and the report says so.
func TestBatchIntegrationStopsAtFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_new_file", map[string]any{"empty": true})

	r := s.call("blender_batch", calls(
		map[string]any{"tool": "blender_create_object", "args": map[string]any{"name": "One"}},
		map[string]any{"tool": "blender_create_object", "args": map[string]any{"name": "Two"}},
		map[string]any{"tool": "blender_set_transform", "args": map[string]any{"name": "Missing", "location": []any{1, 1, 1}}},
		map[string]any{"tool": "blender_create_object", "args": map[string]any{"name": "Four"}},
		map[string]any{"tool": "blender_create_object", "args": map[string]any{"name": "Five"}},
	))
	if r.isErr {
		t.Fatalf("a failed batch is a normal result: %s", r.text)
	}
	t.Logf("batch result: %s", r.text)
	if r.json["ok"] != false || !strings.HasPrefix(r.text, `{"ok":false,"status":"FAILED at call 3 of 5 (blender_set_transform): `) ||
		!strings.Contains(r.text, "calls 1-2 took effect and were NOT undone; calls 4-5 did not run") {
		t.Errorf("status: %s", r.text)
	}
	fail := r.json["failed"].(map[string]any)
	if fail["index"] != 3.0 || !strings.Contains(fail["error"].(string), `"Missing"`) {
		t.Errorf("failed: %v", fail)
	}
	if fmt.Sprint(r.json["not_run"]) != "[4 blender_create_object 5 blender_create_object]" {
		t.Errorf("not_run: %v", r.json["not_run"])
	}

	list := s.must("blender_list_objects", map[string]any{})
	for _, name := range []string{"One", "Two"} {
		if !strings.Contains(list.text, `"`+name+`"`) {
			t.Errorf("%s should exist: %s", name, list.text)
		}
	}
	for _, name := range []string{"Four", "Five"} {
		if strings.Contains(list.text, `"`+name+`"`) {
			t.Errorf("%s should not have been created: %s", name, list.text)
		}
	}
}

// batchTempDirs lists the per-batch temporary image directories.
func batchTempDirs(t *testing.T) map[string]bool {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(os.TempDir(), "blender-mcp-batch-*"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, d := range m {
		out[d] = true
	}
	return out
}

// TestBatchIntegrationTempImages: a render given no path inside a batch
// is written to a temporary file. By default (its label not in return) the
// file and its directory are gone when the batch ends; a render whose label
// is in return keeps its file, and the returned result gives its path.
func TestBatchIntegrationTempImages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s := newSession(t, ctx)
	s.must("blender_new_file", map[string]any{})
	render := map[string]any{"engine": "WORKBENCH", "resolution_x": 16, "resolution_y": 16}

	before := batchTempDirs(t)
	r := s.call("blender_batch", calls(
		map[string]any{"tool": "blender_render", "args": render, "as": "a"},
		map[string]any{"tool": "blender_render", "args": render},
	))
	if r.isErr || r.json["ok"] != true {
		t.Fatalf("batch: %s", r.text)
	}
	t.Logf("default batch: %s", r.text)
	for d := range batchTempDirs(t) {
		if !before[d] {
			left, _ := os.ReadDir(d)
			t.Errorf("temporary dir %s left behind with %d file(s)", d, len(left))
			os.RemoveAll(d)
		}
	}

	before = batchTempDirs(t)
	r = s.call("blender_batch", map[string]any{"calls": []any{
		map[string]any{"tool": "blender_render", "args": render, "as": "kept"},
		map[string]any{"tool": "blender_render", "args": render, "as": "dropped"},
	}, "return": []any{"kept"}})
	if r.isErr || r.json["ok"] != true {
		t.Fatalf("batch: %s", r.text)
	}
	t.Logf("returned batch: %s", r.text)
	kept, _ := r.json["results"].(map[string]any)["kept"].(map[string]any)
	path, _ := kept["path"].(string)
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Errorf("a returned render's file should stay: %q: %v", path, err)
	}
	for d := range batchTempDirs(t) {
		if before[d] {
			continue
		}
		left, _ := os.ReadDir(d)
		if len(left) != 1 || filepath.Join(d, left[0].Name()) != path {
			t.Errorf("only the returned render should be left in %s: %v", d, left)
		}
		os.RemoveAll(d)
	}
}
