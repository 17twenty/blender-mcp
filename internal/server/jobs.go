package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Background jobs. An MCP client may kill a tool call after a fixed time
// (10 minutes for some) even while progress notifications flow, which cut
// off a spring bake on a real character. The long tools therefore take
// background: true: the call starts a job and returns its id at once, and
// blender_job_status / blender_job_cancel follow it.
//
// One job runs at a time, and while it runs every other call that reaches
// Blender is refused (Server.call): the add-on runs one request at a time
// on Blender's main thread, so a queued call would wait as long as the job
// and hit the same client timeout, and one run between the job's chunks
// would change the scene mid-bake.

const (
	jobRunning   = "running"
	jobDone      = "done"
	jobFailed    = "failed"
	jobCancelled = "cancelled"

	maxJobWait  = 50 // seconds blender_job_status may block
	keptJobs    = 20 // finished jobs kept for status
	jobToolName = "blender_job_status"
)

// backgrounder is a tool input with a background option.
type backgrounder interface{ inBackground() bool }

type job struct {
	id      int
	tool    string
	started time.Time
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}

	mu        sync.Mutex
	state     string
	fraction  float64 // -1 until the tool reports one
	message   string
	ended     time.Time
	result    json.RawMessage
	err       string
	cancelled bool
}

// setProgress records a progress report; frac < 0 keeps the last fraction.
func (j *job) setProgress(frac float64, msg string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if frac >= 0 {
		j.fraction = min(frac, 1)
	}
	if msg != "" {
		j.message = msg
	}
}

// busy is the refusal given to a Blender call while j runs.
func (j *job) busy() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	what := j.tool
	switch {
	case j.fraction >= 0 && j.message != "":
		what += fmt.Sprintf(", %.0f%%: %s", 100*j.fraction, j.message)
	case j.fraction >= 0:
		what += fmt.Sprintf(", %.0f%%", 100*j.fraction)
	case j.message != "":
		what += ": " + j.message
	}
	return fmt.Errorf("Blender is busy with job %d (%s); poll blender_job_status or blender_job_cancel", j.id, what)
}

type jobView struct {
	JobID    int             `json:"job_id"`
	Tool     string          `json:"tool"`
	State    string          `json:"state"`
	Progress *jobProgress    `json:"progress,omitempty"`
	Started  string          `json:"started"`
	Elapsed  float64         `json:"elapsed_seconds"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    string          `json:"error,omitempty"`
}

type jobProgress struct {
	Fraction *float64 `json:"fraction,omitempty"`
	Message  string   `json:"message,omitempty"`
}

func (j *job) view(full bool) jobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	end := j.ended
	if end.IsZero() {
		end = time.Now()
	}
	v := jobView{JobID: j.id, Tool: j.tool, State: j.state, Started: j.started.Format(time.RFC3339),
		Elapsed: float64(end.Sub(j.started).Round(100*time.Millisecond)) / float64(time.Second), Error: j.err}
	if j.fraction >= 0 || j.message != "" {
		v.Progress = &jobProgress{Message: j.message}
		if j.fraction >= 0 {
			f := j.fraction
			v.Progress.Fraction = &f
		}
	}
	if full {
		v.Result = j.result
	}
	return v
}

type jobTable struct {
	mu       sync.Mutex
	next     int
	running  *job
	jobs     []*job // oldest first
	sessions map[*mcp.ServerSession]*job
}

func (t *jobTable) current() *job {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running
}

func (t *jobTable) get(id int) *job {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, j := range t.jobs {
		if j.id == id {
			return j
		}
	}
	return nil
}

func (t *jobTable) bindSession(ss *mcp.ServerSession, j *job) func() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = map[*mcp.ServerSession]*job{}
	}
	t.sessions[ss] = j
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.sessions, ss)
	}
}

func (t *jobTable) sessionJob(ss *mcp.ServerSession) *job {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[ss]
}

type jobKey struct{}
type jobSinkKey struct{}

// jobOf is the job ctx runs for, if any: its Blender calls are allowed.
func jobOf(ctx context.Context) *job {
	j, _ := ctx.Value(jobKey{}).(*job)
	return j
}

// jobSink is where a tool running as a job reports progress instead of
// sending notifications (the call that started it has returned).
func jobSink(ctx context.Context) func(frac float64, msg string) {
	f, _ := ctx.Value(jobSinkKey{}).(func(float64, string))
	return f
}

// startJob runs fn in the background and returns at once. fn gets a
// context of its own: the request's ends when the starting call returns.
func (s *Server) startJob(ctx context.Context, req *mcp.CallToolRequest, tool string, fn func(context.Context, *mcp.CallToolRequest) (any, error)) (any, error) {
	t := &s.jobs
	t.mu.Lock()
	if r := t.running; r != nil {
		t.mu.Unlock()
		return nil, r.busy()
	}
	t.next++
	j := &job{id: t.next, tool: tool, started: time.Now(), state: jobRunning, fraction: -1, done: make(chan struct{})}
	j.ctx, j.cancel = context.WithCancel(context.WithoutCancel(ctx))
	t.running = j
	t.jobs = append(t.jobs, j)
	if n := len(t.jobs) - keptJobs; n > 0 {
		t.jobs = append([]*job(nil), t.jobs[n:]...)
	}
	t.mu.Unlock()

	// The job's request has no progress token: nothing may be sent for a
	// call that has already been answered. Progress goes to the job.
	jreq := &mcp.CallToolRequest{Session: req.Session, Params: &mcp.CallToolParamsRaw{Name: tool}}
	if req.Params != nil {
		jreq.Params.Arguments = req.Params.Arguments
	}
	jctx := context.WithValue(j.ctx, jobKey{}, j)
	jctx = context.WithValue(jctx, jobSinkKey{}, j.setProgress)
	go func() {
		var (
			out any
			err error
		)
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("the job panicked: %v", r)
				}
			}()
			out, err = fn(jctx, jreq)
		}()
		var raw json.RawMessage
		if err == nil {
			raw, err = json.Marshal(out)
			if err == nil && len(raw) > maxToolResult {
				raw, err = nil, fmt.Errorf("the result is %.1f MB of JSON, over the %d MB a tool result may be", float64(len(raw))/(1<<20), maxToolResult>>20)
			}
		}
		j.mu.Lock()
		j.ended = time.Now()
		// A cancelled tool may still return a result (a batch reports the
		// calls it completed); it is kept, but the job counts as cancelled.
		switch {
		case j.cancelled || (err != nil && errors.Is(err, context.Canceled)):
			j.state, j.result = jobCancelled, raw
			if err != nil {
				j.err = err.Error()
			}
		case err == nil:
			j.state, j.result = jobDone, raw
			j.fraction = 1
		default:
			j.state, j.err = jobFailed, err.Error()
		}
		j.mu.Unlock()
		t.mu.Lock()
		if t.running == j {
			t.running = nil
		}
		t.mu.Unlock()
		j.cancel()
		close(j.done)
	}()
	return map[string]any{"job_id": j.id, "tool": tool, "state": jobRunning,
		"note": "started in the background; poll blender_job_status with job_id (wait_seconds blocks until it ends), or blender_job_cancel. Other Blender calls are refused until it ends."}, nil
}

// jobSessions gives a tool call arriving on a background batch's inner
// session its job's context, so its Blender calls are allowed and it
// stops when the job is cancelled.
func (s *Server) jobSessions(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Session == nil {
			return next(ctx, method, req)
		}
		j := s.jobs.sessionJob(call.Session)
		if j == nil {
			return next(ctx, method, req)
		}
		ctx, cancel := context.WithCancel(context.WithValue(ctx, jobKey{}, j))
		defer cancel()
		stop := context.AfterFunc(j.ctx, cancel)
		defer stop()
		return next(ctx, method, req)
	}
}

type jobStatusIn struct {
	JobID       int `json:"job_id,omitempty" jsonschema:"the job; omit to list recent jobs"`
	WaitSeconds int `json:"wait_seconds,omitempty" jsonschema:"block up to this many seconds (max 50) until the job ends, so polling is cheap"`
}

type jobCancelIn struct {
	JobID int `json:"job_id" jsonschema:"the job to cancel"`
}

func (s *Server) registerJobs() {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	add(s, &mcp.Tool{
		Name: jobToolName,
		Description: "State of a background job (a long tool called with background: true): running, done, failed or cancelled; progress (fraction, message); start and elapsed time; and once done the tool's normal result, or its error. " +
			"wait_seconds (max 50) blocks until the job ends or the wait runs out. With no job_id, lists recent jobs. While a job runs, other Blender calls are refused; this one always works.",
		Annotations: ro,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in jobStatusIn) (any, error) {
		if in.JobID == 0 {
			s.jobs.mu.Lock()
			list := append([]*job(nil), s.jobs.jobs...)
			s.jobs.mu.Unlock()
			views := []jobView{}
			for i := len(list) - 1; i >= 0; i-- {
				views = append(views, list[i].view(false))
			}
			return map[string]any{"jobs": views}, nil
		}
		j := s.jobs.get(in.JobID)
		if j == nil {
			return nil, fmt.Errorf("no job %d (only the last %d are kept); call blender_job_status without job_id to list them", in.JobID, keptJobs)
		}
		if w := min(in.WaitSeconds, maxJobWait); w > 0 {
			timer := time.NewTimer(time.Duration(w) * time.Second)
			defer timer.Stop()
			select {
			case <-j.done:
			case <-timer.C:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return j.view(true), nil
	})
	add(s, &mcp.Tool{
		Name: "blender_job_cancel",
		Description: "Cancel a background job. It stops at its next safe point and ends as cancelled: blender_spring_bake leaves the armature as it was, blender_render_animation keeps the frames already written (call it again to resume). " +
			"Returns the job's state; poll blender_job_status (wait_seconds) to see it end.",
		Annotations: ro,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in jobCancelIn) (any, error) {
		j := s.jobs.get(in.JobID)
		if j == nil {
			return nil, fmt.Errorf("no job %d; call blender_job_status without job_id to list jobs", in.JobID)
		}
		j.mu.Lock()
		if j.state == jobRunning {
			j.cancelled = true
		}
		j.mu.Unlock()
		j.cancel()
		// Usually ends within moments; give it a little time to say so.
		select {
		case <-j.done:
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
		return j.view(false), nil
	})
}
