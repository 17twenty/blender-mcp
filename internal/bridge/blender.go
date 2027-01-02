package bridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/17twenty/blender-mcp/internal/addon"
)

// DefaultPort is where the GUI add-on listens. Not 9877: that is the add-on
// this replaces, and both may be installed while someone migrates.
const DefaultPort = 9878

// Mode picks what Manager connects to.
type Mode string

const (
	// ModeAuto uses a running GUI Blender if there is one, else starts a
	// headless one.
	ModeAuto Mode = "auto"
	// ModeLive only ever uses a running GUI Blender.
	ModeLive Mode = "live"
	// ModeHeadless always starts its own background Blender.
	ModeHeadless Mode = "headless"
)

// ParseMode reads BLENDER_MCP_MODE; empty is ModeAuto.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(strings.ToLower(strings.TrimSpace(s))); m {
	case "":
		return ModeAuto, nil
	case ModeAuto, ModeLive, ModeHeadless:
		return m, nil
	default:
		return "", fmt.Errorf("BLENDER_MCP_MODE=%q: want auto, live or headless", s)
	}
}

// Config is what Manager needs to find or start a Blender.
type Config struct {
	Mode    Mode
	Port    int    // GUI add-on port
	Blender string // executable for headless; "" finds one
	File    string // .blend a headless Blender opens; "" for the startup file
	Log     io.Writer
}

// Manager owns the current connection and replaces it when it dies: a user
// who quits Blender and reopens it should not have to restart the agent.
type Manager struct {
	cfg Config

	mu       sync.Mutex
	conn     *Conn
	headless *exec.Cmd
	script   string // the add-on copy headless runs; removed with it
}

// NewManager returns a Manager; nothing connects until the first Conn call.
func NewManager(cfg Config) *Manager {
	if cfg.Port == 0 {
		cfg.Port = DefaultPort
	}
	if cfg.Mode == "" {
		cfg.Mode = ModeAuto
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	return &Manager{cfg: cfg}
}

// Conn returns a live connection, dialling or launching as the mode allows.
func (m *Manager) Conn(ctx context.Context) (*Conn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn != nil {
		select {
		case <-m.conn.Done():
			m.conn = nil
		default:
			return m.conn, nil
		}
	}
	if m.cfg.Mode != ModeHeadless {
		c, err := m.dialLive(ctx)
		if err == nil {
			m.conn = c
			return c, nil
		}
		// A Blender is there but refused us: starting a headless one instead
		// would leave the user watching a GUI that never changes.
		if errors.Is(err, ErrUnauthorised) {
			return nil, fmt.Errorf("the Blender on 127.0.0.1:%d refused this server's token (%s): %w", m.cfg.Port, TokenPath(), err)
		}
		// Likewise a stale add-on after an upgrade: it is the user's Blender,
		// just not reinstalled yet.
		var pe *ProtocolError
		if errors.As(err, &pe) {
			return nil, fmt.Errorf("the Blender on 127.0.0.1:%d: %w", m.cfg.Port, err)
		}
		if m.cfg.Mode == ModeLive {
			return nil, fmt.Errorf("no Blender add-on on 127.0.0.1:%d (%v): open Blender with the Blender MCP add-on enabled (`blender-mcp install`)", m.cfg.Port, err)
		}
	}
	c, err := m.startHeadless(ctx)
	if err != nil {
		return nil, err
	}
	m.conn = c
	return c, nil
}

func (m *Manager) dialLive(ctx context.Context) (*Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	token, err := GUIToken()
	if err != nil {
		return nil, err
	}
	return Dial(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(m.cfg.Port)), token)
}

// TokenPath is the GUI add-on's token file. The add-on creates it the first
// time it starts (readable by this user only); the add-on computes the same
// directory as os.UserConfigDir.
func TokenPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "blender-mcp", "token")
}

// GUIToken reads the GUI add-on's token.
func GUIToken() (string, error) {
	b, err := os.ReadFile(TokenPath())
	if err != nil {
		return "", fmt.Errorf("no add-on token yet (%w): has Blender been started with the add-on enabled?", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// Close drops the connection and stops a headless Blender this Manager
// started. A GUI Blender is the user's and is left alone.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn != nil {
		m.conn.Close()
		m.conn = nil
	}
	m.stopHeadless()
}

func (m *Manager) stopHeadless() {
	if m.headless == nil {
		return
	}
	if p := m.headless.Process; p != nil {
		_ = p.Kill()
	}
	_ = m.headless.Wait()
	m.headless = nil
	if m.script != "" {
		os.Remove(m.script)
		m.script = ""
	}
}

// FindBlender returns the Blender executable: $BLENDER_PATH, then the
// platform's usual install location, then `blender` on $PATH.
func FindBlender() (string, error) {
	if p := os.Getenv("BLENDER_PATH"); p != "" {
		return p, nil
	}
	for _, p := range defaultBlenderPaths {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	if p, err := exec.LookPath("blender"); err == nil {
		return p, nil
	}
	return "", errors.New("Blender not found: set BLENDER_PATH")
}

var defaultBlenderPaths = []string{
	"/Applications/Blender.app/Contents/MacOS/Blender",
	`C:\Program Files\Blender Foundation\Blender\blender.exe`,
	"/usr/bin/blender",
	"/snap/bin/blender",
}

// startHeadless runs `Blender --background [file] --python <add-on>` and
// connects to the port it announces on stdout. The add-on picks an
// ephemeral port, so a headless Blender never collides with a GUI one or
// with another agent session's headless Blender.
func (m *Manager) startHeadless(ctx context.Context) (*Conn, error) {
	m.stopHeadless()
	exe := m.cfg.Blender
	if exe == "" {
		var err error
		if exe, err = FindBlender(); err != nil {
			return nil, err
		}
	}
	script, err := writeScript()
	if err != nil {
		return nil, err
	}
	m.script = script
	args := []string{"--background"}
	if m.cfg.File != "" {
		args = append(args, m.cfg.File)
	}
	args = append(args, "--python", script)
	cmd := exec.Command(exe, args...)
	// A fresh token per launch, passed in the environment: it never touches
	// disk, and only this process and Blender know it.
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tok)
	cmd.Env = append(os.Environ(), "BLENDER_MCP_PORT=0", "BLENDER_MCP_TOKEN="+token)
	// Blender exits when this pipe closes (the add-on watches stdin), so it
	// does not outlive a blender-mcp that was killed without cleaning up.
	// cmd keeps the write end (and closes it after Wait).
	if _, err := cmd.StdinPipe(); err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = m.cfg.Log
	if err := cmd.Start(); err != nil {
		os.Remove(script)
		m.script = ""
		return nil, fmt.Errorf("starting %s: %w", exe, err)
	}
	m.headless = cmd

	port, err := awaitReady(ctx, stdout, m.cfg.Log, 90*time.Second)
	if err != nil {
		m.stopHeadless()
		return nil, fmt.Errorf("headless Blender: %w", err)
	}
	c, err := Dial(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), token)
	if err != nil {
		m.stopHeadless()
		return nil, fmt.Errorf("headless Blender on port %d: %w", port, err)
	}
	return c, nil
}

// readyLine is what the add-on prints once it is listening.
const readyLine = "BLENDER_MCP_READY port="

// awaitReady reads Blender's stdout until the ready line, copying everything
// else to log, and keeps copying afterwards so Blender never blocks on a
// full pipe.
func awaitReady(ctx context.Context, stdout io.Reader, log io.Writer, timeout time.Duration) (int, error) {
	type ready struct {
		port int
		err  error
	}
	ch := make(chan ready, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		sent := false
		for sc.Scan() {
			line := sc.Text()
			if !sent {
				if rest, ok := strings.CutPrefix(line, readyLine); ok {
					port, err := strconv.Atoi(strings.TrimSpace(rest))
					ch <- ready{port, err}
					sent = true
					continue
				}
			}
			fmt.Fprintln(log, line)
		}
		if !sent {
			ch <- ready{0, errors.New("exited before it was ready (its output is in the server log)")}
		}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.port, r.err
	case <-t.C:
		return 0, fmt.Errorf("not ready after %s", timeout)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// writeScript puts the embedded add-on where Blender can run it: a fresh
// temp file per launch, so two sessions starting Blender at once never
// rewrite a script the other is loading.
func writeScript() (string, error) {
	f, err := os.CreateTemp("", "blender-mcp-*-"+addon.FileName)
	if err != nil {
		return "", err
	}
	_, werr := f.Write(addon.Source)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
