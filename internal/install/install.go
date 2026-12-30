// Package install puts the add-on into a Blender and enables it.
package install

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/17twenty/blender-mcp/internal/addon"
	"github.com/17twenty/blender-mcp/internal/bridge"
)

// Run installs into the Blender at exe ("" finds one) and reports to w.
func Run(ctx context.Context, exe string, w io.Writer) error {
	if exe == "" {
		var err error
		if exe, err = bridge.FindBlender(); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "Blender: %s\n", exe)

	// Ask Blender where its user add-ons live rather than guessing per
	// platform and version; it also tells us the version it is.
	out, err := blender(ctx, exe, true, `import bpy
print("BMCP_DIR=" + bpy.utils.user_resource("SCRIPTS", path="addons", create=True))
print("BMCP_VERSION=" + bpy.app.version_string)`)
	if err != nil {
		return err
	}
	dir, version := field(out, "BMCP_DIR="), field(out, "BMCP_VERSION=")
	if dir == "" {
		return fmt.Errorf("Blender did not report its add-ons directory:\n%s", out)
	}
	fmt.Fprintf(w, "version: %s\n", version)

	path := filepath.Join(dir, addon.FileName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, addon.Source, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "wrote:   %s\n", path)

	// Not --factory-startup here: enabling must load and then save the
	// user's own preferences, or every other add-on they enabled is lost.
	out, err = blender(ctx, exe, false, fmt.Sprintf(`import addon_utils, bpy
mod = addon_utils.enable(%q, default_set=True, persistent=True, handle_error=None)
if mod is None:
    raise SystemExit("BMCP_FAIL enable returned None")
bpy.ops.wm.save_userpref()
print("BMCP_ENABLED=" + ",".join(a.module for a in bpy.context.preferences.addons))`, addon.ModuleName))
	if err != nil {
		return err
	}
	enabled := strings.Split(field(out, "BMCP_ENABLED="), ",")
	if !contains(enabled, addon.ModuleName) {
		return fmt.Errorf("the add-on did not stay enabled:\n%s", out)
	}
	fmt.Fprintf(w, "enabled: %s (saved in your preferences)\n", addon.ModuleName)
	if contains(enabled, "addon") {
		// The Python server this replaces installed itself as "addon".
		fmt.Fprintln(w, "note:    an add-on called \"addon\" is also enabled; if it is the old Blender → Godot MCP bridge, it is no longer needed (Edit → Preferences → Add-ons).")
	}
	fmt.Fprintf(w, "\nNext: start Blender normally. The bridge listens on 127.0.0.1:%d (sidebar → MCP tab shows it).\n", bridge.DefaultPort)
	return nil
}

func blender(ctx context.Context, exe string, factory bool, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := []string{"--background"}
	if factory {
		args = append(args, "--factory-startup")
	}
	args = append(args, "--python-exit-code", "1", "--python-expr", script)
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		return buf.String(), fmt.Errorf("%s: %w\n%s", exe, err, tail(buf.String(), 2000))
	}
	return buf.String(), nil
}

func field(out, prefix string) string {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			return v
		}
	}
	return ""
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}
