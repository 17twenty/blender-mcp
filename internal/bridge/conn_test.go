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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/17twenty/blender-mcp/internal/addon"
)

// fakeAddon is a scripted add-on: it sends hello, then hands every request
// to handle, which writes whatever lines it likes.
func fakeAddon(t *testing.T, hello string, handle func(w func(string), id int64, command string)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer nc.Close()
				w := func(s string) { fmt.Fprintln(nc, s) }
				w(hello)
				sc := bufio.NewScanner(nc)
				authed := false
				for sc.Scan() {
					var req struct {
						ID      int64  `json:"id"`
						Command string `json:"command"`
						Params  struct {
							Token string `json:"token"`
						} `json:"params"`
					}
					if json.Unmarshal(sc.Bytes(), &req) != nil {
						continue
					}
					// As the real add-on: the first request must be auth
					// with the right token, or the connection ends.
					if !authed {
						if req.Command != "auth" || req.Params.Token != testToken {
							w(fmt.Sprintf(`{"id":%d,"type":"result","ok":false,"error":"unauthorised: wrong or missing token"}`, req.ID))
							return
						}
						authed = true
						w(fmt.Sprintf(`{"id":%d,"type":"result","ok":true,"result":{"file":"/tmp/x.blend"}}`, req.ID))
						continue
					}
					if req.Command == "hangup" {
						return
					}
					go handle(w, req.ID, req.Command)
				}
			}()
		}
	}()
	return ln.Addr().String()
}

const testToken = "0123456789abcdef0123456789abcdef"

// TestProtocolMatchesShim: the Go constant and the embedded add-on's are
// bumped by hand in two languages; a mismatch makes every headless launch
// fail its own hello.
func TestProtocolMatchesShim(t *testing.T) {
	m := regexp.MustCompile(`(?m)^PROTOCOL = (\d+)$`).FindSubmatch(addon.Source)
	if m == nil {
		t.Fatal("no PROTOCOL = N line in the add-on")
	}
	if got, _ := strconv.Atoi(string(m[1])); got != Protocol {
		t.Fatalf("add-on PROTOCOL = %d, bridge.Protocol = %d", got, Protocol)
	}
}

var goodHello = hello(Protocol, true)

func hello(protocol int, background bool) string {
	return fmt.Sprintf(`{"type":"hello","protocol":%d,"blender":"5.2.2","background":%t,"auth":"token"}`, protocol, background)
}

func TestDialHello(t *testing.T) {
	for _, tc := range []struct {
		name, hello, token, wantErr string
	}{
		{"add-on", goodHello, testToken, ""},
		{"not the add-on", `SSH-2.0-OpenSSH`, testToken, "not a blender-mcp add-on"},
		{"add-on without reload", `{"type":"hello","protocol":5}`, testToken, "rerun `blender-mcp install`, then restart Blender"},
		{"add-on with reload", hello(Protocol+1, false), testToken, "rerun `blender-mcp install`, then run `blender-mcp reload`"},
		{"wrong token", goodHello, "nope", "unauthorised"},
		{"no token", goodHello, "", "unauthorised"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := fakeAddon(t, tc.hello, func(func(string), int64, string) {})
			c, err := Dial(context.Background(), addr, tc.token)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if c.Hello.Blender != "5.2.2" || !c.Hello.Background || c.Hello.File != "/tmp/x.blend" {
					t.Errorf("hello = %+v", c.Hello)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.wantErr)
			}
			if tc.wantErr == "unauthorised" && !errors.Is(err, ErrUnauthorised) {
				t.Errorf("err = %v, want ErrUnauthorised so auto mode does not fall back to headless", err)
			}
		})
	}
}

// TestCall covers what a caller sees for each way a request can end.
func TestCall(t *testing.T) {
	addr := fakeAddon(t, goodHello, func(w func(string), id int64, command string) {
		switch command {
		case "ok":
			w(fmt.Sprintf(`{"id":%d,"type":"result","ok":true,"result":{"n":1}}`, id))
		case "raises":
			w(fmt.Sprintf(`{"id":%d,"type":"result","ok":false,"error":"ValueError: nope","traceback":"Traceback..."}`, id))
		case "progress":
			for i := 1; i <= 3; i++ {
				w(fmt.Sprintf(`{"id":%d,"type":"progress","progress":%d,"total":3,"message":"step"}`, id, i))
			}
			w(fmt.Sprintf(`{"id":%d,"type":"result","ok":true,"result":"done"}`, id))
		case "nan":
			// What Python's json.dumps writes for float("nan"): not JSON.
			w(fmt.Sprintf(`{"id": %d, "type": "result", "ok": true, "result": NaN}`, id))
		case "never":
		}
	})
	c, err := Dial(context.Background(), addr, testToken)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	for _, tc := range []struct {
		command      string
		timeout      time.Duration
		want         string
		wantErr      string
		wantProgress int
	}{
		{command: "ok", want: `{"n":1}`},
		{command: "raises", wantErr: "ValueError: nope"},
		{command: "progress", want: `"done"`, wantProgress: 3},
		// Skipped as unreadable before, so the call waited out its deadline.
		{command: "nan", timeout: 2 * time.Second, wantErr: "not valid JSON"},
		{command: "never", timeout: 50 * time.Millisecond, wantErr: context.DeadlineExceeded.Error()},
	} {
		t.Run(tc.command, func(t *testing.T) {
			ctx := context.Background()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			var got []Progress
			raw, err := c.Call(ctx, tc.command, nil, func(p Progress) { got = append(got, p) })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil || string(raw) != tc.want {
				t.Fatalf("Call = %s, %v; want %s", raw, err, tc.want)
			}
			if len(got) != tc.wantProgress {
				t.Errorf("progress lines = %d, want %d", len(got), tc.wantProgress)
			}
		})
	}

	t.Run("remote error carries the traceback", func(t *testing.T) {
		_, err := c.Call(context.Background(), "raises", nil, nil)
		var re *RemoteError
		if !errors.As(err, &re) || re.Traceback != "Traceback..." {
			t.Fatalf("err = %#v", err)
		}
	})
}

// TestCallsAreMultiplexed: results arriving out of order reach the right
// callers. The old bridge opened a connection per call, so this never came
// up; on one shared connection a mix-up would hand one tool another's result.
func TestCallsAreMultiplexed(t *testing.T) {
	release := make(chan struct{})
	addr := fakeAddon(t, goodHello, func(w func(string), id int64, command string) {
		if command == "slow" {
			<-release
		}
		w(fmt.Sprintf(`{"id":%d,"type":"result","ok":true,"result":%q}`, id, command))
	})
	c, err := Dial(context.Background(), addr, testToken)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	slow := make(chan string, 1)
	go func() {
		raw, _ := c.Call(context.Background(), "slow", nil, nil)
		slow <- string(raw)
	}()
	time.Sleep(20 * time.Millisecond) // let "slow" go out first
	// Bounded: a misrouted result leaves a caller waiting forever.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := c.Call(ctx, "fast", nil, nil)
	if err != nil || string(raw) != `"fast"` {
		t.Fatalf("fast = %s, %v", raw, err)
	}
	close(release)
	select {
	case got := <-slow:
		if got != `"slow"` {
			t.Fatalf("slow = %s", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("slow call never got its result")
	}
}

// TestPendingCallFailsWhenBlenderGoes: a call in flight when Blender quits
// returns ErrClosed promptly instead of waiting forever, and so does the
// next one, so the Manager knows to reconnect.
func TestPendingCallFailsWhenBlenderGoes(t *testing.T) {
	addr := fakeAddon(t, goodHello, func(func(string), int64, string) {})
	c, err := Dial(context.Background(), addr, testToken)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	errc := make(chan error, 1)
	go func() {
		_, err := c.Call(context.Background(), "never", nil, nil)
		errc <- err
	}()
	time.Sleep(20 * time.Millisecond)
	go c.Call(context.Background(), "hangup", nil, nil)
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("err = %v, want ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending call still waiting after the connection closed")
	}
	if _, err := c.Call(context.Background(), "ok", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("call after close: err = %v, want ErrClosed", err)
	}
}

func TestAwaitReady(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		wantPort  int
		wantErr   string
		wantLog   string
	}{
		{"ready after noise", "Blender 5.2.2\nReloading rigs...\nBLENDER_MCP_READY port=51234\n", 51234, "", "Reloading rigs..."},
		{"exits first", "Error: Python script failed\n", 0, "exited before it was ready", "script failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log syncBuf
			port, err := awaitReady(context.Background(), strings.NewReader(tc.out), &log, time.Second)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil || port != tc.wantPort {
				t.Fatalf("port = %d, %v; want %d", port, err, tc.wantPort)
			}
			// The scanner goroutine may still be copying; give it a moment.
			deadline := time.Now().Add(time.Second)
			for !strings.Contains(log.String(), tc.wantLog) && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if !strings.Contains(log.String(), tc.wantLog) {
				t.Errorf("log = %q, want it to contain %q", log.String(), tc.wantLog)
			}
		})
	}
}

// syncBuf is a strings.Builder the scanner goroutine and the test can share.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
