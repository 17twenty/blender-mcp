package server

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/17twenty/blender-mcp/internal/polyhaven"
)

// Options are the server's safety settings.
type Options struct {
	// PolyHaven replaces the live Poly Haven client, for tests.
	PolyHaven *polyhaven.Client
	// Python false (BLENDER_MCP_PYTHON=off) removes blender_execute_python
	// and holds every caller-supplied path, property and operator to a
	// grammar with no calls or expressions in it. Hiding the one tool is
	// not enough on its own: blender_get and friends hand their paths to
	// the shim's eval, and a Python sandbox does not hold.
	Python bool
	// ReadOnly (BLENDER_MCP_READ_ONLY=1) registers only the tools that do
	// not change the scene or the disk, plus the captures.
	ReadOnly bool
	// Groups (BLENDER_MCP_TOOLS) are the tool groups to register; nil is
	// all of them.
	Groups map[string]bool
}

// ParseGroups reads BLENDER_MCP_TOOLS: "" or "all", "core", or a comma
// list of group names (which may include "core").
func ParseGroups(s string) (map[string]bool, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "all" {
		return nil, nil
	}
	known := map[string]bool{}
	for _, g := range Groups {
		known[g.Name] = true
	}
	out := map[string]bool{}
	for _, name := range strings.Split(s, ",") {
		name = strings.TrimSpace(name)
		switch {
		case name == "all":
			for _, g := range Groups {
				if !g.OptIn {
					out[g.Name] = true
				}
			}
		case name == "core":
			for _, g := range CoreGroups {
				out[g] = true
			}
		case known[name]:
			out[name] = true
		case name != "":
			names := make([]string, 0, len(Groups))
			for _, g := range Groups {
				names = append(names, g.Name)
			}
			return nil, fmt.Errorf("BLENDER_MCP_TOOLS: unknown group %q; want all, core, or a comma list of %s", name, strings.Join(names, ", "))
		}
	}
	return out, nil
}

var (
	ident     = `[A-Za-z_][A-Za-z0-9_]*`
	subscript = `\[(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|-?[0-9]+)\]`
	// bpy.data.objects["Cube"].modifiers[0].width: attributes and literal
	// subscripts, nothing else.
	safePath = regexp.MustCompile(`^bpy(?:\.` + ident + `|` + subscript + `)+$`)
	safeProp = regexp.MustCompile(`^(?:` + ident + `|` + subscript + `)(?:\.` + ident + `|` + subscript + `)*$`)
	safeOp   = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)
	dunder   = regexp.MustCompile(`(?:^|\.)__`)
)

// Operator modules a caller may not reach even with Python on: they run
// scripts, install code or rewrite Blender's own configuration.
var blockedOps = map[string]bool{"script": true, "preferences": true, "extensions": true}

var blockedWM = map[string]bool{
	"wm.addon_install": true, "wm.addon_enable": true, "wm.app_template_install": true,
	"wm.save_userpref": true, "wm.read_userpref": true, "wm.read_factory_userpref": true,
	"wm.url_open": true, "wm.path_open": true, "wm.console_toggle": true,
}

func (o Options) checkOperator(name string) error {
	if !safeOp.MatchString(name) {
		return fmt.Errorf("operator %q: want module.name, e.g. object.shade_smooth", name)
	}
	module, _, _ := strings.Cut(name, ".")
	if blockedOps[module] || blockedWM[name] {
		// The dedicated tools never run scripts or rewrite preferences.
		// Raw Python is the user's deliberate opt-in to full power, so say
		// so when it is on, rather than leave the agent stuck.
		if o.Python {
			return fmt.Errorf("operator %q is not available through blender_call_operator (it runs scripts or changes Blender's configuration); if the task really needs it, blender_execute_python can run it", name)
		}
		return fmt.Errorf("operator %q is not available through this server (it runs scripts or changes Blender's configuration, and raw Python is off: BLENDER_MCP_PYTHON=off)", name)
	}
	return nil
}

func (o Options) checkPath(path string) error {
	if o.Python {
		return nil
	}
	if !safePath.MatchString(path) || dunder.MatchString(path) {
		return fmt.Errorf("path %q is not a plain data path: with BLENDER_MCP_PYTHON=off, paths take attributes and literal subscripts only, e.g. bpy.data.objects[\"Cube\"].location; read a computed value through the dedicated tools (get_object_info, list_objects) instead", path)
	}
	return nil
}

func (o Options) checkProp(prop string) error {
	if o.Python {
		return nil
	}
	if !safeProp.MatchString(prop) || dunder.MatchString(prop) {
		return fmt.Errorf("property %q is not a plain property path: with BLENDER_MCP_PYTHON=off, use names and literal subscripts only, e.g. location or modifiers[0].width", prop)
	}
	return nil
}

// settingsFields are the input fields whose keys become property paths in
// the shim (set via _set_prop, which evaluates them). "inputs" is not here:
// its keys are socket names, always quoted.
var settingsFields = map[string]bool{"settings": true, "options": true, "kwargs": true, "values": true, "properties": true}

// checkInput walks a tool's decoded input. It runs in the one wrapper every
// tool goes through, so a tool added later is covered without remembering
// to call it.
func (o Options) checkInput(v any) error {
	if o.Python {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return o.checkValues(v)
	}
	if _, ok := m["$ref"]; ok {
		return o.checkValues(m)
	}
	for k, x := range m {
		if settingsFields[k] {
			if sm, ok := x.(map[string]any); ok {
				for key, val := range sm {
					if err := o.checkProp(key); err != nil {
						return fmt.Errorf("%s: %w", k, err)
					}
					if err := o.checkValues(val); err != nil {
						return err
					}
				}
				continue
			}
		}
		if err := o.checkInput(x); err != nil {
			return err
		}
	}
	return nil
}

// checkValues rejects caller-written {"$ref": path} values, whose path the
// shim evaluates, unless the path is plain data. The {"$object": name}
// forms are always fine: names are quoted, never evaluated.
func (o Options) checkValues(v any) error {
	if o.Python {
		return nil
	}
	switch t := v.(type) {
	case map[string]any:
		if p, ok := t["$ref"]; ok {
			s, _ := p.(string)
			return o.checkPath(s)
		}
		for _, x := range t {
			if err := o.checkValues(x); err != nil {
				return err
			}
		}
	case []any:
		for _, x := range t {
			if err := o.checkValues(x); err != nil {
				return err
			}
		}
	}
	return nil
}
