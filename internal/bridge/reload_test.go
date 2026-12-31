package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// reloadingAddon is a fake GUI add-on that, on "reload", replies, drops its
// clients and listener as the real Server.stop does, and comes back on the
// same port speaking after. stops=false is an add-on that accepts the reload
// and then never goes away.
func reloadingAddon(t *testing.T, before int, background bool, after int, stops bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	var mu sync.Mutex
	var conns []net.Conn
	var serve func(ln net.Listener, protocol int)
	serve = func(ln net.Listener, protocol int) {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, nc)
			mu.Unlock()
			go func() {
				defer nc.Close()
				fmt.Fprintln(nc, hello(protocol, background))
				sc := bufio.NewScanner(nc)
				for sc.Scan() {
					var req struct {
						ID      int64  `json:"id"`
						Command string `json:"command"`
					}
					if json.Unmarshal(sc.Bytes(), &req) != nil {
						continue
					}
					fmt.Fprintf(nc, `{"id":%d,"type":"result","ok":true,"result":{}}`+"\n", req.ID)
					if req.Command != "reload" || !stops {
						continue
					}
					ln.Close()
					mu.Lock()
					for _, c := range conns {
						c.Close()
					}
					conns = nil
					mu.Unlock()
					// The new add-on listens a moment later, as the real
					// one does from a timer after it is re-enabled.
					time.Sleep(150 * time.Millisecond)
					nl, err := net.Listen("tcp", addr)
					if err != nil {
						t.Errorf("relisten: %v", err)
						return
					}
					t.Cleanup(func() { nl.Close() })
					go serve(nl, after)
					return
				}
			}()
		}
	}
	t.Cleanup(func() { ln.Close() })
	go serve(ln, before)
	return addr
}

// TestAutoModeKeepsStaleGUI: with a stale GUI add-on, auto mode used to
// start a headless Blender instead, so the agent's edits went to an
// invisible scene while the user watched a GUI that never changed.
func TestAutoModeKeepsStaleGUI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	if err := os.MkdirAll(filepath.Dir(TokenPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(TokenPath(), []byte(testToken), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := reloadingAddon(t, Protocol+1, false, Protocol, true)
	_, p, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(p)
	// A Blender that cannot start: falling back would fail differently.
	m := NewManager(Config{Mode: ModeAuto, Port: port, Blender: filepath.Join(home, "no-blender")})
	defer m.Close()
	_, err := m.Conn(context.Background())
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want a ProtocolError from the GUI add-on, not a headless fallback", err)
	}
	if !strings.Contains(err.Error(), "blender-mcp reload") {
		t.Errorf("err = %v, want it to say how to reload", err)
	}
}

func TestReload(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after int
		background    bool
		stops         bool
		wantTo        int
		wantErr       string
	}{
		{"stale add-on picks up the install", Protocol + 1, Protocol, false, true, Protocol, ""},
		{"same protocol, new code", Protocol, Protocol, false, true, Protocol, ""},
		{"install not run yet", Protocol + 1, Protocol + 1, false, true, Protocol + 1, "run `blender-mcp install` first"},
		{"add-on predates reload", ReloadProtocol - 1, 0, false, true, 0, "restart Blender once"},
		{"headless Blender", Protocol, 0, true, true, 0, "headless"},
		{"add-on never stops", Protocol, 0, false, false, 0, "did not stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := reloadingAddon(t, tc.before, tc.background, tc.after, tc.stops)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			from, to, err := Reload(ctx, addr, testToken, time.Second)
			if from != tc.before {
				t.Errorf("from = %d, want %d", from, tc.before)
			}
			if to != tc.wantTo {
				t.Errorf("to = %d, want %d", to, tc.wantTo)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}
