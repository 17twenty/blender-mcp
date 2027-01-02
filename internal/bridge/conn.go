// Package bridge is the Go end of the add-on's socket: one persistent,
// multiplexed connection per Blender, and the logic that finds or starts a
// Blender to connect to.
package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Protocol is the wire version this binary speaks; the add-on reports its
// own in the hello line. 2: the generic batch shim (tools moved to Go).
// 3: token authentication before any command.
// 4: the bulk `array` step, and edit-mode operators refused on hidden
// objects.
// 5: null-safe plain props (no eval), and the `nested` step.
// 6: the reload command; stopping the server drops its clients.
// 7: no list cap (64 MB reply limit instead); NaN-safe replies; exec
// results at full depth, tracebacks of the agent's code, exit() caught.
// 8: edit-mode ops select only their own objects while in the mode.
// 9: the dir step, for API lookup.
const Protocol = 9

// Hello is the add-on's first line on a new connection, plus the open file,
// which the add-on reveals only after authentication.
type Hello struct {
	Protocol   int    `json:"protocol"`
	Blender    string `json:"blender"`
	Background bool   `json:"background"`
	File       string `json:"-"`
}

// Progress is one progress line for a request in flight.
type Progress struct {
	Progress float64 `json:"progress"`
	Total    float64 `json:"total"`
	Message  string  `json:"message"`
}

// RemoteError is a command that ran and raised inside Blender.
type RemoteError struct {
	Message   string
	Traceback string
}

func (e *RemoteError) Error() string { return e.Message }

// ErrClosed is returned for calls on, or pending on, a connection that has
// gone away (Blender quit, or the headless process died).
var ErrClosed = errors.New("blender connection closed")

// replyID finds a reply's id in a line that failed to parse.
var replyID = regexp.MustCompile(`"id":\s*(\d+)`)

type message struct {
	ID        *int64          `json:"id"`
	Type      string          `json:"type"`
	OK        bool            `json:"ok"`
	Result    json.RawMessage `json:"result"`
	Error     string          `json:"error"`
	Traceback string          `json:"traceback"`
	Progress
}

type call struct {
	result   chan message
	progress chan Progress
}

// Conn is one connection to the add-on. Calls may be made concurrently; the
// add-on runs them one at a time on Blender's main thread, in arrival order.
type Conn struct {
	nc    net.Conn
	Hello Hello

	wmu    sync.Mutex
	nextID atomic.Int64

	mu      sync.Mutex
	pending map[int64]*call
	err     error
	done    chan struct{}
}

// Dial connects to an add-on, reads its hello line and authenticates with
// token. The add-on serves nothing until it has the token, so a connection
// Dial returns is ready for calls.
func Dial(ctx context.Context, addr, token string) (*Conn, error) {
	return dial(ctx, addr, token, false)
}

// dial is Dial; anyProtocol accepts an add-on of another protocol, for
// Reload, which must talk to the stale add-on it is replacing.
func dial(ctx context.Context, addr, token string, anyProtocol bool) (*Conn, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c, err := newConn(nc, anyProtocol)
	if err != nil {
		return nil, err
	}
	actx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := c.Call(actx, "auth", map[string]string{"token": token}, nil)
	if err != nil {
		c.Close()
		var re *RemoteError
		if errors.As(err, &re) {
			return nil, fmt.Errorf("%s: %w", re.Message, ErrUnauthorised)
		}
		return nil, fmt.Errorf("authenticating: %w", err)
	}
	var info struct {
		File string `json:"file"`
	}
	_ = json.Unmarshal(raw, &info)
	c.Hello.File = info.File
	return c, nil
}

// ErrUnauthorised is a Blender that refused the token.
var ErrUnauthorised = errors.New("unauthorised")

// ReloadProtocol is the first add-on protocol with the reload command.
const ReloadProtocol = 6

// ProtocolError is an add-on speaking a different protocol. The GUI add-on
// is a copy installed into Blender, so it lags the binary until it is
// reinstalled; the headless one is embedded and always matches.
type ProtocolError struct{ AddOn int }

func (e *ProtocolError) Error() string {
	next := "then restart Blender (this add-on predates `blender-mcp reload`)"
	if e.AddOn >= ReloadProtocol {
		next = "then run `blender-mcp reload` to load it into the running Blender without a restart, or restart Blender"
	}
	return fmt.Sprintf("the Blender add-on speaks protocol %d but this blender-mcp speaks %d: rerun `blender-mcp install`, %s", e.AddOn, Protocol, next)
}

func newConn(nc net.Conn, anyProtocol bool) (*Conn, error) {
	r := bufio.NewReaderSize(nc, 64*1024)
	// A listener that is not the add-on (or an add-on wedged before its
	// first line) must not hang the MCP call that triggered the dial.
	_ = nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := r.ReadBytes('\n')
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("reading hello: %w", err)
	}
	_ = nc.SetReadDeadline(time.Time{})
	var h struct {
		Type string `json:"type"`
		Hello
	}
	if err := json.Unmarshal(line, &h); err != nil || h.Type != "hello" {
		nc.Close()
		return nil, fmt.Errorf("not a blender-mcp add-on (first line %q)", truncate(line, 80))
	}
	if h.Protocol != Protocol && !anyProtocol {
		nc.Close()
		return nil, &ProtocolError{AddOn: h.Protocol}
	}
	c := &Conn{nc: nc, Hello: h.Hello, pending: map[int64]*call{}, done: make(chan struct{})}
	go c.readLoop(r)
	return c, nil
}

func (c *Conn) readLoop(r *bufio.Reader) {
	var err error
	for {
		var line []byte
		line, err = r.ReadBytes('\n')
		if err != nil {
			break
		}
		var m message
		if err := json.Unmarshal(line, &m); err != nil {
			// A reply that is not JSON still names its call: fail that call
			// rather than skip the line and leave it waiting forever, as a
			// bare NaN from the add-on once did.
			id := replyID.FindSubmatch(line)
			if id == nil {
				continue
			}
			n, convErr := strconv.ParseInt(string(id[1]), 10, 64)
			if convErr != nil {
				continue
			}
			m = message{ID: &n, Type: "result", Error: fmt.Sprintf("the add-on sent a reply that is not valid JSON (%v); this is a blender-mcp bug", err)}
		}
		if m.ID == nil {
			continue
		}
		c.mu.Lock()
		cl := c.pending[*m.ID]
		if m.Type == "result" {
			delete(c.pending, *m.ID)
		}
		c.mu.Unlock()
		if cl == nil {
			continue // the caller gave up (context cancelled)
		}
		switch m.Type {
		case "progress":
			select {
			case cl.progress <- m.Progress:
			default: // a slow consumer loses progress lines, never the result
			}
		case "result":
			cl.result <- m
		}
	}
	c.mu.Lock()
	c.err = fmt.Errorf("%w: %v", ErrClosed, err)
	c.pending = nil
	c.mu.Unlock()
	close(c.done)
}

// Done is closed when the connection has gone away.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Addr is the add-on's address.
func (c *Conn) Addr() string { return c.nc.RemoteAddr().String() }

// Close closes the connection; pending calls fail with ErrClosed.
func (c *Conn) Close() error { return c.nc.Close() }

// Call runs one command. There is deliberately no timeout of its own: a
// render can take minutes, and the old bridge's fixed 30s wait failed every
// one of them. The caller's context bounds it, and onProgress (may be nil)
// sees the add-on's progress lines while it runs.
func (c *Conn) Call(ctx context.Context, command string, params any, onProgress func(Progress)) (json.RawMessage, error) {
	if params == nil {
		params = struct{}{}
	}
	id := c.nextID.Add(1)
	payload, err := json.Marshal(struct {
		ID      int64  `json:"id"`
		Command string `json:"command"`
		Params  any    `json:"params"`
	}{id, command, params})
	if err != nil {
		return nil, err
	}
	cl := &call{result: make(chan message, 1), progress: make(chan Progress, 16)}
	c.mu.Lock()
	if c.pending == nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.pending[id] = cl
	c.mu.Unlock()

	c.wmu.Lock()
	_, err = c.nc.Write(append(payload, '\n'))
	c.wmu.Unlock()
	if err != nil {
		c.forget(id)
		return nil, fmt.Errorf("%w: %v", ErrClosed, err)
	}

	for {
		select {
		case p := <-cl.progress:
			if onProgress != nil {
				onProgress(p)
			}
		case m := <-cl.result:
			// The add-on sends progress before the result, but select
			// picks among ready cases at random: hand over what is
			// buffered first, or the last progress lines are lost.
			for drained := false; !drained; {
				select {
				case p := <-cl.progress:
					if onProgress != nil {
						onProgress(p)
					}
				default:
					drained = true
				}
			}
			if !m.OK {
				return nil, &RemoteError{Message: m.Error, Traceback: m.Traceback}
			}
			return m.Result, nil
		case <-c.done:
			// The result may have landed just before the close.
			select {
			case m := <-cl.result:
				if !m.OK {
					return nil, &RemoteError{Message: m.Error, Traceback: m.Traceback}
				}
				return m.Result, nil
			default:
			}
			c.mu.Lock()
			err := c.err
			c.mu.Unlock()
			return nil, err
		case <-ctx.Done():
			c.forget(id)
			return nil, ctx.Err()
		}
	}
}

func (c *Conn) forget(id int64) {
	c.mu.Lock()
	if c.pending != nil {
		delete(c.pending, id)
	}
	c.mu.Unlock()
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}
