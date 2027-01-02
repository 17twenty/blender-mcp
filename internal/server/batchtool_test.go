package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeBatchServer is a Server with a few stand-in tools registered through
// add, as the real ones are, so blender_batch is tested against the real
// dispatch path without Blender. ran records the calls that reached a
// handler, in order.
type fakeBatchServer struct {
	s   *Server
	cs  *mcp.ClientSession
	mu  sync.Mutex
	ran []string
	// names makes blender_make behave like Blender: a taken name gets .001.
	names map[string]bool
}

type fakeMakeIn struct {
	Name     string    `json:"name"`
	Location []float64 `json:"location,omitempty"`
}

type fakeMoveIn struct {
	Name     string    `json:"name"`
	Location []float64 `json:"location"`
}

type fakeFailIn struct {
	Why string `json:"why,omitempty"`
}

type fakeCountIn struct {
	N int `json:"n" jsonschema:"how many"`
}

func newFakeBatch(t *testing.T, onProgress func(*mcp.ProgressNotificationParams)) *fakeBatchServer {
	t.Helper()
	ms := mcp.NewServer(&mcp.Implementation{Name: "fake"}, nil)
	f := &fakeBatchServer{names: map[string]bool{}}
	s := &Server{ms: ms, opts: Options{Python: true}, version: "test"}
	f.s = s
	ms.AddReceivingMiddleware(unwrapParams, s.pythonOff)
	record := func(name string) {
		f.mu.Lock()
		f.ran = append(f.ran, name)
		f.mu.Unlock()
	}
	add(s, &mcp.Tool{Name: "blender_make", Description: "make"}, func(ctx context.Context, req *mcp.CallToolRequest, in fakeMakeIn) (any, error) {
		record("make " + in.Name)
		f.mu.Lock()
		defer f.mu.Unlock()
		name := in.Name
		for i := 1; f.names[name]; i++ {
			name = fmt.Sprintf("%s.%03d", in.Name, i)
		}
		f.names[name] = true
		return map[string]any{"name": name, "location": in.Location, "vertices": 8}, nil
	})
	add(s, &mcp.Tool{Name: "blender_move", Description: "move"}, func(ctx context.Context, req *mcp.CallToolRequest, in fakeMoveIn) (any, error) {
		record(fmt.Sprintf("move %s %v", in.Name, in.Location))
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.names[in.Name] {
			return nil, fmt.Errorf("no object %q", in.Name)
		}
		return map[string]any{"name": in.Name, "location": in.Location}, nil
	})
	add(s, &mcp.Tool{Name: "blender_fail", Description: "fail"}, func(ctx context.Context, req *mcp.CallToolRequest, in fakeFailIn) (any, error) {
		record("fail")
		return nil, errors.New("it broke: " + in.Why + "\nsecond line of detail")
	})
	add(s, &mcp.Tool{Name: "blender_count", Description: "count", Annotations: readOnly}, func(ctx context.Context, req *mcp.CallToolRequest, in fakeCountIn) (any, error) {
		record(fmt.Sprint("count ", in.N))
		if tok := req.Params.GetProgressToken(); tok != nil {
			for i := 1; i <= 2; i++ {
				_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: tok, Progress: float64(i), Message: fmt.Sprintf("step %d", i)})
			}
		}
		return map[string]any{"count": in.N, "long": strings.Repeat("y", 500)}, nil
	})
	add(s, &mcp.Tool{Name: "blender_open_file", Description: "open"}, func(ctx context.Context, req *mcp.CallToolRequest, in fileIn) (any, error) {
		record("open")
		return map[string]any{}, nil
	})
	s.registerBatch()

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := ms.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	opts := &mcp.ClientOptions{}
	if onProgress != nil {
		opts.ProgressNotificationHandler = func(_ context.Context, r *mcp.ProgressNotificationClientRequest) { onProgress(r.Params) }
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, opts).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	f.cs = cs
	return f
}

// batch runs blender_batch and returns whether it was an error result, its
// text and its decoded JSON.
func (f *fakeBatchServer) batch(t *testing.T, args map[string]any, progress bool) (bool, string, map[string]any) {
	t.Helper()
	params := &mcp.CallToolParams{Name: "blender_batch", Arguments: args}
	if progress {
		params.SetProgressToken("outer")
	}
	res, err := f.cs.CallTool(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(res)
	var m map[string]any
	_ = json.Unmarshal([]byte(text), &m)
	return res.IsError, text, m
}

func calls(cs ...map[string]any) map[string]any {
	a := make([]any, len(cs))
	for i, c := range cs {
		a[i] = c
	}
	return map[string]any{"calls": a}
}

func ref(r string) map[string]any { return map[string]any{"$result": r} }

func TestBatchRunsInOrderWithReferences(t *testing.T) {
	f := newFakeBatch(t, nil)
	isErr, text, out := f.batch(t, calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "Thing"}, "as": "a"},
		map[string]any{"tool": "make", "args": map[string]any{"name": "Thing"}, "as": "b"},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": ref("b.name"), "location": []any{1, 2, 3}}},
	), false)
	if isErr || out["ok"] != true {
		t.Fatalf("batch failed: %s", text)
	}
	if !strings.HasPrefix(text, `{"ok":true,"status":"ok: all 3 calls done"`) {
		t.Errorf("first field should say ok: %s", text)
	}
	want := []string{"make Thing", "make Thing", "move Thing.001 [1 2 3]"}
	if fmt.Sprint(f.ran) != fmt.Sprint(want) {
		t.Errorf("ran %v, want %v", f.ran, want)
	}
	cs := out["calls"].([]any)
	if len(cs) != 3 || batchNum(out["completed"]) != 3 {
		t.Fatalf("calls: %s", text)
	}
	second := cs[1].(map[string]any)
	if second["tool"] != "blender_make" || second["as"] != "b" || second["index"] != 2.0 {
		t.Errorf("summary of call 2: %v", second)
	}
	if o := second["output"].(map[string]any); o["name"] != "Thing.001" || o["vertices"] != nil {
		t.Errorf("quiet output should be just the name: %v", o)
	}
	if out["results"] != nil {
		t.Errorf("no return asked, but results: %v", out["results"])
	}
}

func TestBatchReturnGivesFullResults(t *testing.T) {
	f := newFakeBatch(t, nil)
	args := calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A"}, "as": "a"},
		map[string]any{"tool": "blender_count", "args": map[string]any{"n": 3}, "as": "c"},
	)
	args["return"] = []any{"a"}
	_, text, out := f.batch(t, args, false)
	res := out["results"].(map[string]any)
	if full := res["a"].(map[string]any); full["vertices"] != 8.0 {
		t.Errorf("full result of a: %v", full)
	}
	if res["c"] != nil {
		t.Errorf("c was not asked for: %s", text)
	}
	// blender_count has no quiet field and a long one: its summary is the
	// start of its JSON, cut short.
	o, ok := out["calls"].([]any)[1].(map[string]any)["output"].(string)
	if !ok || len([]rune(o)) > quietLimit+1 || !strings.HasSuffix(o, "…") {
		t.Errorf("summary of a long result should be cut to ~%d chars: %q", quietLimit, o)
	}
}

// TestBatchStopsAtFirstFailure: call 3 of 5 fails; 1 and 2 ran and stay
// done, 4 and 5 never reach a handler, and the report says all of that.
func TestBatchStopsAtFirstFailure(t *testing.T) {
	f := newFakeBatch(t, nil)
	isErr, text, out := f.batch(t, calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A"}, "as": "a"},
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "B"}},
		map[string]any{"tool": "blender_fail", "args": map[string]any{"why": "on purpose"}, "as": "boom"},
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "D"}},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": ref("a.name"), "location": []any{0, 0, 1}}, "as": "e"},
	), false)
	if isErr {
		t.Fatalf("a failed batch is a normal result the agent reads, not a tool error: %s", text)
	}
	if !strings.HasPrefix(text, `{"ok":false,"status":"FAILED at call 3 of 5 (blender_fail): it broke: on purpose. calls 1-2 took effect and were NOT undone; calls 4-5 did not run"`) {
		t.Errorf("first fields should make the failure plain: %s", text)
	}
	if fmt.Sprint(f.ran) != "[make A make B fail]" {
		t.Errorf("ran %v; calls 4-5 must not run", f.ran)
	}
	if batchNum(out["completed"]) != 2 || batchNum(out["total"]) != 5 || len(out["calls"].([]any)) != 2 {
		t.Errorf("progress: %s", text)
	}
	fail := out["failed"].(map[string]any)
	if fail["index"] != 3.0 || fail["tool"] != "blender_fail" || fail["as"] != "boom" ||
		fail["error"] != "it broke: on purpose\nsecond line of detail" || fail["args"].(map[string]any)["why"] != "on purpose" {
		t.Errorf("failed: %v", fail)
	}
	if nr := fmt.Sprint(out["not_run"]); nr != "[4 blender_make 5 blender_move (e)]" {
		t.Errorf("not_run: %s", nr)
	}
}

func TestBatchFailureReportsResolvedArgs(t *testing.T) {
	f := newFakeBatch(t, nil)
	_, text, out := f.batch(t, calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A"}, "as": "a"},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": "Nope", "location": []any{0, 0, 1}}},
	), false)
	if out["ok"] != false || !strings.Contains(text, `FAILED at call 2 of 2 (blender_move): no object \"Nope\". call 1 took effect and was NOT undone; it was the last call`) {
		t.Errorf("report: %s", text)
	}
}

func TestBatchFirstCallFailing(t *testing.T) {
	f := newFakeBatch(t, nil)
	_, text, _ := f.batch(t, calls(
		map[string]any{"tool": "blender_fail"},
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A"}},
	), false)
	if !strings.Contains(text, `"status":"FAILED at call 1 of 2 (blender_fail): it broke: . Nothing took effect; call 2 did not run"`) {
		t.Errorf("report: %s", text)
	}
}

// TestBatchValidatesEverythingFirst: all bad calls are reported together
// and no handler runs, not even the valid first call.
func TestBatchValidatesEverythingFirst(t *testing.T) {
	f := newFakeBatch(t, nil)
	args := calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A"}, "as": "a"},
		map[string]any{"tool": "blender_mkae", "args": map[string]any{"name": "B"}},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": "A"}},                                        // location missing
		map[string]any{"tool": "blender_count", "args": map[string]any{"n": "three"}},                                      // wrong type
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "C", "colour": "red"}},                       // unknown argument
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": ref("zz.name"), "location": []any{0, 0, 0}}}, // unknown label
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": ref("late.name"), "location": []any{0, 0, 0}}},
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "L"}, "as": "late"},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": ref("self.name"), "location": []any{0, 0, 0}}, "as": "self"},
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "M"}, "as": "a"},         // duplicate label
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "N"}, "as": "bad.label"}, // dot in label
		map[string]any{"tool": "blender_batch", "args": map[string]any{"calls": []any{}}},
		map[string]any{"tool": "open_file", "args": map[string]any{"path": "/tmp/x.blend"}},
	)
	args["return"] = []any{"nobody"}
	isErr, text, _ := f.batch(t, args, false)
	if !isErr {
		t.Fatalf("an invalid batch should be refused: %s", text)
	}
	if len(f.ran) != 0 {
		t.Fatalf("nothing may run when a call is invalid; ran %v", f.ran)
	}
	for _, want := range []string{
		"NOTHING was run: 12 problem(s)",
		`call 2 (blender_mkae): no such tool on this server; did you mean "blender_make"`,
		"call 3 (blender_move): arguments:",
		"location",
		"call 4 (blender_count): arguments:",
		"call 5 (blender_make): arguments:",
		"colour",
		`call 6 (blender_move): $result "zz.name": no call is labelled "zz"`,
		`call 7 (blender_move): $result "late.name": "late" is call 8's label, which runs later`,
		`call 9 (blender_move): $result "self.name": "self" is this call's own label`,
		`call 10 (blender_make): label "a" is already call 1's`,
		`call 11 (blender_make): label "bad.label"`,
		"call 12 (blender_batch): not allowed in a batch: a batch cannot contain another batch",
		"call 13 (blender_open_file): not allowed in a batch: opening a file",
		`return "nobody": no call is labelled "nobody"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "call 1 (") || strings.Contains(text, "call 8 (") {
		t.Errorf("valid calls reported as problems:\n%s", text)
	}
}

// TestBatchPlaceholdersPassSchema: a reference stands where a typed value
// goes (an array, a number) and the up-front check still passes; the real
// value is checked when the call runs.
func TestBatchPlaceholdersPassSchema(t *testing.T) {
	f := newFakeBatch(t, nil)
	_, text, out := f.batch(t, calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A", "location": []any{1, 2, 3}}, "as": "a"},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": ref("a.name"), "location": ref("a.location")}},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": "A", "location": []any{ref("a.location.2"), 0, 0}}},
		// Resolves to a string where the schema wants an integer: the
		// tool's own validation refuses it when the call runs.
		map[string]any{"tool": "blender_count", "args": map[string]any{"n": ref("a.name")}},
	), false)
	if fmt.Sprint(f.ran) != "[make A move A [1 2 3] move A [3 0 0]]" {
		t.Errorf("ran %v (%s)", f.ran, text)
	}
	fail, _ := out["failed"].(map[string]any)
	if fail == nil || fail["index"] != 4.0 || !strings.Contains(fail["error"].(string), "n") {
		t.Errorf("call 4 should fail in the tool's schema validation: %s", text)
	}
	if fail != nil && fail["args"].(map[string]any)["n"] != "A" {
		t.Errorf("failed args should show the resolved value: %v", fail["args"])
	}
}

func TestBatchUnknownPathFailsThatCall(t *testing.T) {
	f := newFakeBatch(t, nil)
	_, text, out := f.batch(t, calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A"}, "as": "a"},
		map[string]any{"tool": "blender_move", "args": map[string]any{"name": ref("a.nmae"), "location": []any{0, 0, 1}}},
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "B"}},
	), false)
	fail, _ := out["failed"].(map[string]any)
	if fail == nil || fail["index"] != 2.0 || !strings.Contains(fail["error"].(string), `$result "a.nmae": a has no field "nmae" (it has: location, name, vertices)`) {
		t.Errorf("report: %s", text)
	}
	if fmt.Sprint(f.ran) != "[make A]" {
		t.Errorf("ran %v", f.ran)
	}
	// The args are reported as given, reference and all.
	if r, _ := fail["args"].(map[string]any)["name"].(map[string]any); r["$result"] != "a.nmae" {
		t.Errorf("args: %v", fail["args"])
	}
}

func TestBatchParamsWrapperAccepted(t *testing.T) {
	f := newFakeBatch(t, nil)
	_, text, out := f.batch(t, calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"params": map[string]any{"name": "W"}}},
	), false)
	if out["ok"] != true || fmt.Sprint(f.ran) != "[make W]" {
		t.Errorf("the {params: ...} shape a normal call accepts should work in a batch too: %s", text)
	}
}

func TestBatchForwardsProgress(t *testing.T) {
	var mu sync.Mutex
	var msgs []string
	var last float64
	monotonic := true
	f := newFakeBatch(t, func(p *mcp.ProgressNotificationParams) {
		mu.Lock()
		defer mu.Unlock()
		if p.ProgressToken != "outer" || p.Progress <= last {
			monotonic = false
		}
		last = p.Progress
		msgs = append(msgs, p.Message)
	})
	_, text, out := f.batch(t, calls(
		map[string]any{"tool": "blender_make", "args": map[string]any{"name": "A"}},
		map[string]any{"tool": "blender_count", "args": map[string]any{"n": 1}},
	), true)
	if out["ok"] != true {
		t.Fatal(text)
	}
	// Notifications are asynchronous; the batch's own result can land first.
	deadline := 0
	for {
		mu.Lock()
		n := len(msgs)
		mu.Unlock()
		if n >= 4 || deadline > 200 {
			break
		}
		deadline++
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	got := strings.Join(msgs, " | ")
	for _, want := range []string{"call 1/2 blender_make", "call 2/2 blender_count", "call 2/2 blender_count: step 1", "call 2/2 blender_count: step 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("progress %q missing %q", got, want)
		}
	}
	if !monotonic {
		t.Errorf("progress must use the outer token and increase: %q", got)
	}
}

func TestBatchQuiet(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{map[string]any{"name": "Cam.001", "type": "CAMERA", "lens": 50}, `{"name":"Cam.001"}`},
		{map[string]any{"deleted": []any{"A", "B"}, "count": 2}, `{"deleted":["A","B"]}`},
		{map[string]any{"path": "/tmp/r.png", "text": "render 64x64"}, `{"path":"/tmp/r.png"}`},
		{map[string]any{"ok": true}, `"{\"ok\":true}"`},
		{map[string]any{"names": []any{strings.Repeat("n", 300)}}, ""}, // too long: cut JSON
	} {
		got, _ := json.Marshal(quiet(c.in))
		if c.want == "" {
			if s := quiet(c.in).(string); !strings.HasSuffix(s, "…") || len([]rune(s)) != quietLimit+1 {
				t.Errorf("quiet(%v) = %q, want a cut string", c.in, s)
			}
			continue
		}
		if string(got) != c.want {
			t.Errorf("quiet(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestBatchLookupRef(t *testing.T) {
	results := map[string]any{
		"cam":  map[string]any{"name": "Cam.001", "location": []any{1.0, 2.0, 3.0}},
		"list": map[string]any{"objects": []any{map[string]any{"name": "A"}}},
		"txt":  "hello",
	}
	for ref, want := range map[string]any{
		"cam.name":            "Cam.001",
		"cam.location.1":      2.0,
		"list.objects.0.name": "A",
		"txt":                 "hello",
	} {
		got, err := lookupRef(ref, results)
		if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %v, %v; want %v", ref, got, err, want)
		}
	}
	if got, _ := lookupRef("cam", results); got.(map[string]any)["name"] != "Cam.001" {
		t.Errorf("a bare label is the whole result: %v", got)
	}
	for ref, want := range map[string]string{
		"nope.name":         `no earlier call is labelled "nope"`,
		"cam.lens":          `cam has no field "lens" (it has: location, name)`,
		"cam.location.3":    `cam.location is a list of 3; "3" is not an index`,
		"cam.location.x":    `"x" is not an index`,
		"cam.name.first":    `cam.name is "Cam.001", which has no field "first"`,
		"list.objects.0.id": `list.objects.0 has no field "id"`,
	} {
		_, err := lookupRef(ref, results)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ref, err, want)
		}
	}
	// Nested references inside lists and maps are resolved; other maps are
	// left alone.
	got, err := resolveBatchRefs(map[string]any{
		"loc":  []any{ref("cam.location.0"), 0.0},
		"opts": map[string]any{"target": ref("cam.name"), "$result": "x", "other": 1},
	}, results)
	if err != nil || fmt.Sprint(got) != "map[loc:[1 0] opts:map[$result:x other:1 target:Cam.001]]" {
		t.Errorf("resolve: %v %v", got, err)
	}
}

func batchNum(v any) float64 { f, _ := v.(float64); return f }
