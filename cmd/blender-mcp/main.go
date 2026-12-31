// Command blender-mcp is an MCP server for Blender.
//
//	blender-mcp            serve MCP over stdio (what an MCP client runs)
//	blender-mcp install    install and enable the add-on in Blender
//	blender-mcp reload     load a newly installed add-on without restarting Blender
//	blender-mcp version
//
// Environment: BLENDER_MCP_MODE (auto|live|headless), BLENDER_MCP_PORT (the
// GUI add-on's port, default 9878), BLENDER_PATH (the Blender executable),
// BLENDER_MCP_FILE (a .blend a headless Blender opens).
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/install"
	"github.com/17twenty/blender-mcp/internal/server"
)

// version is set by -ldflags at release; otherwise the module version or
// VCS revision the binary was built from.
var version = ""

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "blender-mcp:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return serve()
	case "install":
		return install.Run(context.Background(), os.Getenv("BLENDER_PATH"), os.Stdout)
	case "reload":
		return reload()
	case "version", "--version", "-v":
		fmt.Println("blender-mcp", buildVersion())
		return nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	default:
		return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
}

const usage = `usage:
  blender-mcp            serve MCP over stdio
  blender-mcp install    install and enable the add-on in Blender
  blender-mcp reload     load a newly installed add-on into the running Blender
  blender-mcp version
`

// reload makes a running GUI Blender pick up `blender-mcp install` without
// a restart.
func reload() error {
	port := bridge.DefaultPort
	if p := os.Getenv("BLENDER_MCP_PORT"); p != "" {
		var err error
		if port, err = strconv.Atoi(p); err != nil {
			return fmt.Errorf("BLENDER_MCP_PORT=%q: %w", p, err)
		}
	}
	token, err := bridge.GUIToken()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	from, to, err := bridge.Reload(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), token, 15*time.Second)
	if err != nil {
		return err
	}
	fmt.Printf("reloaded: add-on protocol %d -> %d\n", from, to)
	return nil
}

func serve() error {
	mode, err := bridge.ParseMode(os.Getenv("BLENDER_MCP_MODE"))
	if err != nil {
		return err
	}
	cfg := bridge.Config{
		Mode:    mode,
		Blender: os.Getenv("BLENDER_PATH"),
		File:    os.Getenv("BLENDER_MCP_FILE"),
		Log:     os.Stderr,
	}
	if p := os.Getenv("BLENDER_MCP_PORT"); p != "" {
		if cfg.Port, err = strconv.Atoi(p); err != nil {
			return fmt.Errorf("BLENDER_MCP_PORT=%q: %w", p, err)
		}
	}
	m := bridge.NewManager(cfg)
	defer m.Close()

	opts := server.Options{Python: true}
	switch strings.ToLower(os.Getenv("BLENDER_MCP_PYTHON")) {
	case "", "on", "1", "true":
	case "off", "0", "false":
		opts.Python = false
	default:
		return fmt.Errorf("BLENDER_MCP_PYTHON=%q: want on or off", os.Getenv("BLENDER_MCP_PYTHON"))
	}
	switch strings.ToLower(os.Getenv("BLENDER_MCP_READ_ONLY")) {
	case "", "0", "false", "off":
	case "1", "true", "on":
		opts.ReadOnly = true
	default:
		return fmt.Errorf("BLENDER_MCP_READ_ONLY=%q: want 1 or 0", os.Getenv("BLENDER_MCP_READ_ONLY"))
	}
	if opts.Groups, err = server.ParseGroups(os.Getenv("BLENDER_MCP_TOOLS")); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return server.New(m, buildVersion(), opts).Run(ctx, &mcp.StdioTransport{})
}

func buildVersion() string {
	if version != "" {
		return version
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	rev, dirty := "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if rev == "" {
		return "dev"
	}
	if dirty {
		rev += "-dirty"
	}
	return "dev-" + rev
}
