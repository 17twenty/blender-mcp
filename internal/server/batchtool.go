package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// blender_batch runs many tool calls in one MCP call. Each inner call goes
// through an in-memory client session on this same server, so it meets
// exactly what a call from the agent meets: the receiving middleware, the
// SDK's schema validation, add's checkInput, explainMissing and the size
// cap. There is no rollback: it stops at the first failure and reports how
// far it got.

type batchCall struct {
	Tool string         `json:"tool" jsonschema:"tool name as listed, e.g. blender_create_object (the blender_ prefix may be left off)"`
	Args map[string]any `json:"args,omitempty" jsonschema:"that tool's arguments. Any value may be {\"$result\": \"label.path\"} to use an earlier call's result: \"cam.name\" is the name field of the call labelled cam, \"cam\" its whole result, \"objs.objects.0\" the first list item"`
	As   string         `json:"as,omitempty" jsonschema:"label for this call's result, for $result references and return"`
}

type batchIn struct {
	Calls      []batchCall `json:"calls" jsonschema:"the calls, run in order"`
	Return     []string    `json:"return,omitempty" jsonschema:"labels whose full results to return (\"*\" for all); the rest get a short summary"`
	Background bool        `json:"background,omitempty" jsonschema:"start as a background job and return {job_id} at once; follow it with blender_job_status and blender_job_cancel. Use it when the call may run for minutes: clients cut calls off after a fixed time"`
}

func (in batchIn) inBackground() bool { return in.Background }

type batchOut struct {
	OK        bool           `json:"ok"`
	Status    string         `json:"status"`
	Completed int            `json:"completed"`
	Total     int            `json:"total"`
	Calls     []batchSummary `json:"calls"`
	Failed    *batchFailure  `json:"failed,omitempty"`
	NotRun    []string       `json:"not_run,omitempty"`
	Results   map[string]any `json:"results,omitempty"`
	Notes     []string       `json:"notes,omitempty"`
}

type batchSummary struct {
	Index  int    `json:"index"`
	Tool   string `json:"tool"`
	As     string `json:"as,omitempty"`
	Output any    `json:"output,omitempty"`
}

type batchFailure struct {
	Index int    `json:"index"`
	Tool  string `json:"tool"`
	As    string `json:"as,omitempty"`
	Args  any    `json:"args"`
	Error string `json:"error"`
}

const (
	maxBatchCalls = 500
	quietLimit    = 200
	batchTool     = "blender_batch"
)

// batchRefused are tools a batch will not run. A file switch or a new file
// mid-batch leaves every later name pointing at a scene that is gone, and
// the image tools have nowhere to keep their picture (a batch returns no
// images).
var batchRefused = map[string]string{
	batchTool:                  "a batch cannot contain another batch; put the calls in this one",
	"blender_open_file":        "opening a file mid-batch replaces the scene every later call names; open it with its own call, then batch",
	"blender_new_file":         "a new file mid-batch replaces the scene every later call names; call it on its own, then batch",
	"blender_viewport_capture": "a batch returns no images and this tool cannot save one to a path; call it on its own (or use blender_render with a path inside the batch)",
	"blender_contact_sheet":    "a batch returns no images and this tool cannot save one to a path; call it on its own",
}

// batchRefusedOps are blender_call_operator operators refused for the same
// reason: they switch, reset or close the file.
var batchRefusedOps = []string{
	"wm.open_mainfile", "wm.read_homefile", "wm.read_factory_settings", "wm.revert_mainfile",
	"wm.recover_last_session", "wm.recover_auto_save", "wm.quit_blender",
}

// batchImageTools return an image; in a batch they are given a path so the
// picture is kept on disk and the path reported instead.
var batchImageTools = map[string]bool{"blender_render": true, "blender_compare_to_reference": true}

var batchLabel = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

func (s *Server) registerBatch() {
	add(s, &mcp.Tool{
		Name: batchTool,
		Description: "Run many tool calls in order in one call, with short results: for building a scene or applying a list of edits without a turn per call. " +
			"calls: [{tool, args, as}]; a later call's args may use {\"$result\": \"label.field\"} for an earlier result, e.g. the real name Blender gave (Cube.001). " +
			"Every call is checked first (tool name, arguments, labels) and nothing runs if any is wrong. " +
			"NO ROLLBACK: it stops at the first failing call; calls before it stay done (each is its own undo step). The result says ok, how many completed, a summary per call, and for the failure its index (1-based), tool, args and error. " +
			"return: [labels] gives those calls' full results. Images are not returned: a render inside a batch is saved to its path; given none, to a temporary file that is deleted when the batch ends unless its label is in return (then the returned result gives the path). " +
			"Not allowed inside: blender_batch, blender_open_file, blender_new_file, blender_viewport_capture, blender_contact_sheet.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in batchIn) (any, error) {
		return s.runBatch(ctx, req, in)
	})
}

// batchPlan is one validated call, ready to run.
type batchPlan struct {
	index int // 1-based
	tool  string
	as    string
	args  map[string]any
}

func (s *Server) runBatch(ctx context.Context, req *mcp.CallToolRequest, in batchIn) (*batchOut, error) {
	if len(in.Calls) == 0 {
		return nil, errors.New("calls is empty: give at least one {tool, args}")
	}
	if len(in.Calls) > maxBatchCalls {
		return nil, fmt.Errorf("%d calls is over the %d a batch may hold; split it", len(in.Calls), maxBatchCalls)
	}

	var (
		mu       sync.Mutex
		current  string
		progress float64
	)
	var token any
	if req != nil && req.Params != nil {
		token = req.Params.GetProgressToken()
	}
	// As a background job, progress goes to the job: the fraction of
	// calls done, counting the running call's own progress.
	sink := jobSink(ctx)
	var doneCalls, inner float64
	notify := func(msg string) {
		if sink != nil {
			mu.Lock()
			frac := -1.0
			if n := float64(len(in.Calls)); n > 0 {
				frac = (doneCalls + inner) / n
			}
			mu.Unlock()
			sink(frac, msg)
			return
		}
		if token == nil || req.Session == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		progress++
		_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: progress, Message: msg})
	}

	cs, closeSession, err := s.innerSession(ctx, func(p *mcp.ProgressNotificationParams) {
		mu.Lock()
		c := current
		mu.Unlock()
		if p.Total > 0 {
			mu.Lock()
			inner = min(p.Progress/p.Total, 1)
			mu.Unlock()
		}
		msg := p.Message
		if msg == "" && p.Total > 0 {
			msg = fmt.Sprintf("%g/%g", p.Progress, p.Total)
		}
		notify(c + ": " + msg)
	})
	if err != nil {
		return nil, fmt.Errorf("starting the batch: %w", err)
	}
	defer closeSession()

	schemas := map[string]*jsonschema.Schema{}
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("listing tools for the batch: %w", err)
		}
		var sch jsonschema.Schema
		if data, err := json.Marshal(t.InputSchema); err == nil && json.Unmarshal(data, &sch) == nil {
			schemas[t.Name] = &sch
		}
	}

	plans, err := s.planBatch(in, schemas)
	if err != nil {
		return nil, err
	}

	out := &batchOut{Total: len(plans), Calls: []batchSummary{}}
	results := map[string]any{}
	returned := func(as string) bool {
		return as != "" && (slices.Contains(in.Return, as) || slices.Contains(in.Return, "*"))
	}
	// Images given a temporary path live in one per-batch dir. They stay
	// readable by later calls ($result paths) until the batch ends; then
	// only those whose results are returned are kept.
	var tmpDir string
	defer func() {
		if tmpDir != "" && keepReturnedImages(tmpDir, out.Results) == 0 {
			os.RemoveAll(tmpDir)
		}
	}()
	for i, p := range plans {
		args, rerr := resolveBatchRefs(p.args, results)
		temp := false
		if rerr == nil && batchImageTools[p.tool] {
			if path, _ := args["path"].(string); path == "" {
				if tmpDir == "" {
					tmpDir, rerr = os.MkdirTemp("", "blender-mcp-batch-")
				}
				if rerr == nil {
					temp = true
					args["path"] = filepath.Join(tmpDir, fmt.Sprintf("%02d-%s.png", p.index, strings.TrimPrefix(p.tool, "blender_")))
				}
			}
		}
		if rerr != nil {
			fillFailure(out, plans, i, p.args, rerr.Error())
			return out, nil
		}
		label := fmt.Sprintf("call %d/%d %s", p.index, len(plans), p.tool)
		mu.Lock()
		current = label
		doneCalls, inner = float64(i), 0
		mu.Unlock()
		notify(label)

		// A call inside a batch runs inline: a job started from here
		// would have the batch's next calls refused as busy.
		delete(args, "background")
		params := &mcp.CallToolParams{Name: p.tool, Arguments: args}
		if token != nil || sink != nil {
			params.SetProgressToken(p.index)
		}
		res, cerr := cs.CallTool(ctx, params)
		if cerr == nil && res.IsError {
			cerr = errors.New(resultText(res))
		}
		if cerr != nil {
			fillFailure(out, plans, i, args, cerr.Error())
			return out, nil
		}
		value := resultValue(res, args)
		if p.as != "" {
			results[p.as] = value
		}
		summary := quiet(value)
		if temp && !returned(p.as) {
			summary = tempSummary(summary)
		}
		out.Calls = append(out.Calls, batchSummary{Index: p.index, Tool: p.tool, As: p.as, Output: summary})
		out.Completed++
		if returned(p.as) {
			if out.Results == nil {
				out.Results = map[string]any{}
			}
			out.Results[p.as] = value
		}
	}
	out.OK = true
	out.Status = fmt.Sprintf("ok: all %d calls done", len(plans))
	if tmpDir != "" {
		if keepReturnedImages(tmpDir, out.Results) > 0 {
			out.Notes = append(out.Notes, "returned images were kept under "+tmpDir+" (see each result's path); the other images made without a path were temporary and are deleted")
		} else {
			out.Notes = append(out.Notes, "images rendered without a path were temporary and are deleted; give a path, or list the call's label in return, to keep one")
		}
	}
	return out, nil
}

// tempDeleted stands in for the path in the summary of a temporary image
// that the batch deletes when it ends.
const tempDeleted = "temporary, deleted after the batch (give a path or list this label in return to keep it)"

func tempSummary(summary any) any {
	m, ok := summary.(map[string]any)
	if !ok {
		return summary
	}
	c := make(map[string]any, len(m))
	for k, v := range m {
		if k != "path" {
			c[k] = v
		}
	}
	c["image"] = tempDeleted
	return c
}

// keepReturnedImages deletes the files in dir that no returned result
// names by path, and reports how many remain.
func keepReturnedImages(dir string, results map[string]any) int {
	named := map[string]bool{}
	for _, v := range results {
		if m, ok := v.(map[string]any); ok {
			if p, ok := m["path"].(string); ok {
				named[filepath.Clean(p)] = true
			}
		}
	}
	entries, _ := os.ReadDir(dir)
	n := 0
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if named[p] {
			n++
			continue
		}
		os.RemoveAll(p)
	}
	return n
}

// innerSession connects a client to this server in memory. Its calls take
// the same path as the agent's; progress they report goes to onProgress.
func (s *Server) innerSession(ctx context.Context, onProgress func(*mcp.ProgressNotificationParams)) (*mcp.ClientSession, func(), error) {
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.ms.Connect(ctx, st, nil)
	if err != nil {
		return nil, nil, err
	}
	unbind := func() {}
	if j := jobOf(ctx); j != nil {
		// Calls on this session are the job's own: allowed while it runs.
		unbind = s.jobs.bindSession(ss, j)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: batchTool, Version: s.version}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
			if r != nil && r.Params != nil {
				onProgress(r.Params)
			}
		},
	})
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		ss.Close()
		unbind()
		return nil, nil, err
	}
	return cs, func() { cs.Close(); ss.Close(); unbind() }, nil
}

func fillFailure(out *batchOut, plans []batchPlan, i int, args any, msg string) {
	p := plans[i]
	out.OK = false
	out.Failed = &batchFailure{Index: p.index, Tool: p.tool, As: p.as, Args: args, Error: msg}
	for _, q := range plans[i+1:] {
		out.NotRun = append(out.NotRun, describeCall(q.index, q.tool, q.as))
	}
	first, _, _ := strings.Cut(msg, "\n")
	done := fmt.Sprintf("calls 1-%d took effect and were NOT undone", i)
	if i == 1 {
		done = "call 1 took effect and was NOT undone"
	}
	rest := fmt.Sprintf("calls %d-%d did not run", p.index+1, len(plans))
	switch {
	case p.index == len(plans):
		rest = "it was the last call"
	case p.index+1 == len(plans):
		rest = fmt.Sprintf("call %d did not run", len(plans))
	}
	out.Status = fmt.Sprintf("FAILED at call %d of %d (%s): %s. %s; %s", p.index, len(plans), p.tool, first, done, rest)
	if i == 0 {
		out.Status = fmt.Sprintf("FAILED at call 1 of %d (%s): %s. Nothing took effect; %s", len(plans), p.tool, first, rest)
	}
}

func describeCall(index int, tool, as string) string {
	if as != "" {
		return fmt.Sprintf("%d %s (%s)", index, tool, as)
	}
	return fmt.Sprintf("%d %s", index, tool)
}

// planBatch checks every call before any runs and reports all the bad ones.
func (s *Server) planBatch(in batchIn, schemas map[string]*jsonschema.Schema) ([]batchPlan, error) {
	names := make([]string, 0, len(schemas))
	for n := range schemas {
		names = append(names, n)
	}
	slices.Sort(names)

	var problems []string
	bad := func(i int, tool, format string, a ...any) {
		problems = append(problems, fmt.Sprintf("call %d (%s): %s", i+1, tool, fmt.Sprintf(format, a...)))
	}
	labels := map[string]int{} // label -> 1-based index, so far
	anyLabel := map[string]int{}
	for i, c := range in.Calls {
		if _, ok := anyLabel[c.As]; !ok && c.As != "" {
			anyLabel[c.As] = i + 1
		}
	}
	plans := make([]batchPlan, 0, len(in.Calls))
	for i, c := range in.Calls {
		tool := strings.TrimSpace(c.Tool)
		if _, ok := schemas[tool]; !ok && !strings.HasPrefix(tool, "blender_") {
			if _, ok := schemas["blender_"+tool]; ok || batchRefused["blender_"+tool] != "" {
				tool = "blender_" + tool
			}
		}
		if c.As != "" {
			if !batchLabel.MatchString(c.As) {
				bad(i, tool, "label %q: use letters, digits, _ and - (no dots; dots separate the path in $result)", c.As)
			} else if j, dup := labels[c.As]; dup {
				bad(i, tool, "label %q is already call %d's", c.As, j)
			}
		}
		args := c.Args
		if args == nil {
			args = map[string]any{}
		}
		plan := batchPlan{index: i + 1, tool: tool, as: c.As, args: args}
		// Labels count from here on even if this call is bad, so one typo
		// does not also report every later reference to it.
		if c.As != "" {
			if _, dup := labels[c.As]; !dup {
				labels[c.As] = i + 1
			}
		}

		if reason := batchRefused[tool]; reason != "" {
			bad(i, tool, "not allowed in a batch: %s", reason)
			continue
		}
		sch, ok := schemas[tool]
		if !ok {
			switch {
			case tool == "":
				bad(i, "?", "tool is empty")
			case tool == "blender_execute_python" && !s.opts.Python:
				bad(i, tool, "raw Python is off on this server (BLENDER_MCP_PYTHON=off)")
			default:
				msg := "no such tool on this server"
				if close := nearest(tool, names, 3); len(close) > 0 {
					msg += "; did you mean " + quoteList(close) + "?"
				}
				bad(i, tool, "%s", msg)
			}
			continue
		}
		if tool == "blender_call_operator" {
			if op, _ := args["operator"].(string); slices.Contains(batchRefusedOps, op) {
				bad(i, tool, "operator %s is not allowed in a batch: it switches, resets or closes the file, so every later call would name a scene that is gone", op)
				continue
			}
		}
		// Normalised as the middleware will, then checked with each $result
		// stood in for by a value its slot accepts: the reference itself is
		// checked when it is resolved, and the call's own validation sees
		// the real value.
		if data, err := json.Marshal(args); err == nil {
			var norm map[string]any
			if json.Unmarshal(normalizeArgs(tool, data), &norm) == nil && norm != nil {
				args = norm
				plan.args = norm
			}
		}
		var refProblems []string
		walkRefs(args, func(ref string) {
			label, _, _ := strings.Cut(ref, ".")
			j, ok := labels[label]
			switch {
			case !ok && anyLabel[label] > 0:
				refProblems = append(refProblems, fmt.Sprintf("$result %q: %q is call %d's label, which runs later; a reference can only use an earlier result", ref, label, anyLabel[label]))
			case !ok:
				refProblems = append(refProblems, fmt.Sprintf("$result %q: no call is labelled %q (give a call \"as\": %q)", ref, label, label))
			case j >= i+1:
				refProblems = append(refProblems, fmt.Sprintf("$result %q: %q is this call's own label; a reference can only use an earlier result", ref, label))
			}
		})
		if len(refProblems) > 0 {
			bad(i, tool, "%s", strings.Join(refProblems, "; "))
			continue
		}
		if err := validateArgs(sch, args); err != nil {
			bad(i, tool, "arguments: %s", strings.ReplaceAll(err.Error(), "\n", " "))
			continue
		}
		plans = append(plans, plan)
	}
	for _, r := range in.Return {
		if r == "*" {
			continue
		}
		if _, ok := labels[r]; !ok {
			problems = append(problems, fmt.Sprintf("return %q: no call is labelled %q", r, r))
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("batch refused, NOTHING was run: %d problem(s):\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
	return plans, nil
}

// refOf reports whether v is a {"$result": "..."} reference.
func refOf(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return "", false
	}
	r, ok := m["$result"].(string)
	return r, ok
}

func walkRefs(v any, fn func(string)) {
	if r, ok := refOf(v); ok {
		fn(r)
		return
	}
	switch t := v.(type) {
	case map[string]any:
		for _, e := range t {
			walkRefs(e, fn)
		}
	case []any:
		for _, e := range t {
			walkRefs(e, fn)
		}
	}
}

// validateArgs checks args against a tool's input schema, with each
// reference replaced by a placeholder its slot accepts.
func validateArgs(sch *jsonschema.Schema, args map[string]any) error {
	rs, err := sch.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return err
	}
	inst := withPlaceholders(args, sch)
	return rs.Validate(inst)
}

func withPlaceholders(v any, sch *jsonschema.Schema) any {
	if _, ok := refOf(v); ok {
		return placeholder(sch)
	}
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, e := range t {
			var sub *jsonschema.Schema
			if sch != nil {
				sub = sch.Properties[k]
				if sub == nil {
					sub = sch.AdditionalProperties
				}
			}
			m[k] = withPlaceholders(e, sub)
		}
		return m
	case []any:
		a := make([]any, len(t))
		for i, e := range t {
			var sub *jsonschema.Schema
			if sch != nil {
				if i < len(sch.PrefixItems) {
					sub = sch.PrefixItems[i]
				} else {
					sub = sch.Items
				}
			}
			a[i] = withPlaceholders(e, sub)
		}
		return a
	}
	return v
}

// placeholder is a value sch accepts, standing in for a reference until it
// is resolved.
func placeholder(sch *jsonschema.Schema) any {
	if sch == nil {
		return "x"
	}
	if len(sch.Default) > 0 {
		var d any
		if json.Unmarshal(sch.Default, &d) == nil {
			return d
		}
	}
	if sch.Const != nil {
		return *sch.Const
	}
	if len(sch.Enum) > 0 {
		return sch.Enum[0]
	}
	typ := sch.Type
	if typ == "" {
		for _, t := range sch.Types {
			if t != "null" {
				typ = t
				break
			}
		}
	}
	switch typ {
	case "string":
		n := 1
		if sch.MinLength != nil {
			n = max(n, *sch.MinLength)
		}
		return strings.Repeat("x", n)
	case "integer", "number":
		if sch.Minimum != nil {
			return *sch.Minimum
		}
		return 0.0
	case "boolean":
		return false
	case "array":
		n := 0
		if sch.MinItems != nil {
			n = *sch.MinItems
		}
		a := make([]any, n)
		for i := range a {
			a[i] = placeholder(sch.Items)
		}
		return a
	case "object":
		return map[string]any{}
	case "null":
		return nil
	}
	return "x"
}

// resolveBatchRefs returns a copy of args with every reference replaced by the
// value it names. An unknown label or path is an error.
func resolveBatchRefs(args map[string]any, results map[string]any) (map[string]any, error) {
	v, err := resolveValue(args, results)
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

func resolveValue(v any, results map[string]any) (any, error) {
	if ref, ok := refOf(v); ok {
		return lookupRef(ref, results)
	}
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, e := range t {
			r, err := resolveValue(e, results)
			if err != nil {
				return nil, err
			}
			m[k] = r
		}
		return m, nil
	case []any:
		a := make([]any, len(t))
		for i, e := range t {
			r, err := resolveValue(e, results)
			if err != nil {
				return nil, err
			}
			a[i] = r
		}
		return a, nil
	}
	return v, nil
}

func lookupRef(ref string, results map[string]any) (any, error) {
	parts := strings.Split(ref, ".")
	cur, ok := results[parts[0]]
	if !ok {
		return nil, fmt.Errorf("$result %q: no earlier call is labelled %q", ref, parts[0])
	}
	for i, seg := range parts[1:] {
		at := strings.Join(parts[:i+1], ".")
		switch t := cur.(type) {
		case map[string]any:
			next, ok := t[seg]
			if !ok {
				keys := make([]string, 0, len(t))
				for k := range t {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				return nil, fmt.Errorf("$result %q: %s has no field %q (it has: %s)", ref, at, seg, strings.Join(keys, ", "))
			}
			cur = next
		case []any:
			n, err := strconv.Atoi(seg)
			if err != nil || n < 0 || n >= len(t) {
				return nil, fmt.Errorf("$result %q: %s is a list of %d; %q is not an index into it", ref, at, len(t), seg)
			}
			cur = t[n]
		default:
			return nil, fmt.Errorf("$result %q: %s is %s, which has no field %q", ref, at, short(cur, 60), seg)
		}
	}
	return cur, nil
}

// resultText joins a result's text content.
func resultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// resultValue is what a call's label stands for: its structured result,
// else its text (parsed if JSON). Images are dropped; a path the image was
// saved to is kept instead.
func resultValue(res *mcp.CallToolResult, args map[string]any) any {
	if res.StructuredContent != nil {
		return res.StructuredContent
	}
	text := resultText(res)
	hasImage := slices.ContainsFunc(res.Content, func(c mcp.Content) bool { _, ok := c.(*mcp.ImageContent); return ok })
	if !hasImage {
		var v any
		if json.Unmarshal([]byte(text), &v) == nil {
			return v
		}
		return map[string]any{"text": text}
	}
	m := map[string]any{"text": text}
	if p, _ := args["path"].(string); p != "" {
		m["path"] = p
	}
	return m
}

// quietKeys are the fields a quiet summary keeps: what the call made,
// removed or wrote.
var quietKeys = []string{"name", "names", "created", "deleted", "removed", "renamed", "path", "object", "objects"}

// quiet is a call's short output: its quietKeys fields when it has any and
// they are short, else the start of its JSON.
func quiet(v any) any {
	if m, ok := v.(map[string]any); ok {
		picked := map[string]any{}
		for _, k := range quietKeys {
			if e, ok := m[k]; ok {
				picked[k] = e
			}
		}
		if len(picked) > 0 {
			if data, err := json.Marshal(picked); err == nil && len(data) <= quietLimit {
				return picked
			}
		}
	}
	return short(v, quietLimit)
}

func short(v any, n int) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	r := []rune(string(data))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
