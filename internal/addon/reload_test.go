package addon_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/17twenty/blender-mcp/internal/addon"
	"github.com/17twenty/blender-mcp/internal/bridge"
)

// reloadCheck runs inside Blender. It enables the stale add-on, serves a
// client from it, installs the new file and calls reload_addon() directly
// (background Blender runs no timers, so the reload command's timer is
// replaced by the call it schedules). It fails unless the new code is
// loaded and the old server dropped its client: a client left connected
// to the old server would hang on work nobody pumps.
const reloadCheck = `
import addon_utils, os, shutil, socket, sys
name = "blender_mcp"
mod = addon_utils.enable(name, default_set=False, handle_error=None)
assert mod is not None, "the stale add-on did not enable"
old = sys.modules[name]
print("BMCP_BEFORE=%d" % old.PROTOCOL)
old._server = old.Server(0, "t" * 64)
cl = socket.create_connection(("127.0.0.1", old._server.port), timeout=5)
assert cl.recv(4096).startswith(b'{"type": "hello"'), "no hello from the old server"
shutil.copy(os.environ["BMCP_NEW"], os.environ["BMCP_INSTALLED"])
old.reload_addon()
new = sys.modules.get(name)
assert new is not None and new is not old, "the module was not reloaded"
print("BMCP_AFTER=%d" % new.PROTOCOL)
enabled = name in {m.__name__ for m in addon_utils.modules() if addon_utils.check(m.__name__)[1]}
print("BMCP_ENABLED=%s" % enabled)
cl.settimeout(5)
print("BMCP_DROPPED=%s" % (cl.recv(4096) == b""))
`

func TestReloadAddonInBlender(t *testing.T) {
	if os.Getenv("BLENDER_MCP_INTEGRATION") == "" {
		t.Skip("set BLENDER_MCP_INTEGRATION=1 to run against a real Blender")
	}
	exe, err := bridge.FindBlender()
	if err != nil {
		t.Fatal(err)
	}
	scripts := t.TempDir()
	addons := filepath.Join(scripts, "addons")
	if err := os.MkdirAll(addons, 0o755); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(addons, addon.FileName)
	stale := regexp.MustCompile(`(?m)^PROTOCOL = \d+$`).ReplaceAll(addon.Source, []byte("PROTOCOL = 1"))
	if bytes.Equal(stale, addon.Source) {
		t.Fatal("no PROTOCOL line to make a stale copy from")
	}
	if err := os.WriteFile(installed, stale, 0o644); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), addon.FileName)
	if err := os.WriteFile(fresh, addon.Source, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--background", "--factory-startup", "--python-exit-code", "1", "--python-expr", reloadCheck)
	cmd.Env = append(os.Environ(), "BLENDER_USER_SCRIPTS="+scripts, "BMCP_NEW="+fresh, "BMCP_INSTALLED="+installed)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"BMCP_BEFORE=1",
		"BMCP_AFTER=" + strconv.Itoa(bridge.Protocol),
		"BMCP_ENABLED=True",
		"BMCP_DROPPED=True",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %s in Blender's output:\n%s", want, out)
		}
	}
}
