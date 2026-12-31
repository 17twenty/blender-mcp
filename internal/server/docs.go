package server

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// blender_api_docs answers "what is this called and what does it take"
// from the running Blender's own RNA, so it matches the installed version
// exactly and needs no network. Agents guess bpy names from training data
// written for older releases (BLENDER_EEVEE_NEXT, export_colors) and only
// find out when a call fails.

type docsIn struct {
	Query string `json:"query" jsonschema:"a type (Object, bpy.types.Mesh), a member (Object.location, Object.ray_cast), an operator (mesh.extrude_region, bpy.ops.uv.smart_project), an operator module (mesh), or a word to search for (extrude)"`
}

// docsName is the only shape a query may take: it is spliced into paths.
var docsName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

const docsMaxMatches = 40

func (s *Server) registerDocs() {
	add(s, &mcp.Tool{
		Name: "blender_api_docs",
		Description: "Look up Blender's Python API in the running Blender (exact for its version, offline): a type's properties and functions, " +
			"one property's type, range or enum values, a function's or operator's parameters, an operator module's operators, or search by word. " +
			"Use it before guessing a bpy name, operator argument or enum value.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in docsIn) (any, error) {
		q := strings.TrimSpace(in.Query)
		for _, p := range []string{"bpy.types.", "bpy.ops.", "bpy."} {
			q = strings.TrimPrefix(q, p)
		}
		if !docsName.MatchString(q) {
			return nil, fmt.Errorf("query %q: give a name like Object, Object.location, mesh.extrude_region or a single word to search for", in.Query)
		}
		version, err := s.docsVersion(ctx, req)
		if err != nil {
			return nil, err
		}
		parts := strings.Split(q, ".")
		var out map[string]any
		if unicode.IsUpper(rune(q[0])) {
			out, err = s.docsType(ctx, req, parts, version)
		} else {
			out, err = s.docsOperator(ctx, req, parts, version)
		}
		if err != nil {
			return nil, err
		}
		if out != nil {
			return out, nil
		}
		// Not an exact name: search, and say so.
		word := parts[len(parts)-1]
		found, serr := s.docsSearch(ctx, req, word)
		if serr != nil {
			return nil, serr
		}
		if len(found["types"].([]string))+len(found["operators"].([]string)) == 0 {
			return nil, fmt.Errorf("nothing in Blender %s's API is called or contains %q", version, word)
		}
		found["query"], found["note"] = in.Query, fmt.Sprintf("no exact match for %q; these contain %q", q, word)
		return found, nil
	})
}

func (s *Server) docsVersion(ctx context.Context, req *mcp.CallToolRequest) (string, error) {
	res, err := s.batch(ctx, req, "", bridge.Get("bpy.app.version"))
	if err != nil {
		return "", err
	}
	v, err := decode[[]int](res[0])
	if err != nil || len(v) < 2 {
		return "", fmt.Errorf("reading Blender's version: %v", err)
	}
	return fmt.Sprintf("%d.%d", v[0], v[1]), nil
}

type rnaProp struct {
	Identifier  string `json:"identifier"`
	Type        string `json:"type"`
	Subtype     string `json:"subtype,omitempty"`
	Unit        string `json:"unit,omitempty"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"is_readonly,omitempty"`
	Output      bool   `json:"is_output,omitempty"`
	Required    bool   `json:"is_required,omitempty"`
}

var rnaPropFields = map[string]string{
	"identifier": "identifier", "type": "type", "subtype": "subtype", "unit": "unit",
	"description": "description", "is_readonly": "is_readonly", "is_output": "is_output", "is_required": "is_required",
}

// tidy drops NONE subtypes and units, which say nothing.
func tidy(ps []rnaProp) []rnaProp {
	out := ps[:0]
	for _, p := range ps {
		if p.Identifier == "rna_type" {
			continue
		}
		if p.Subtype == "NONE" {
			p.Subtype = ""
		}
		if p.Unit == "NONE" {
			p.Unit = ""
		}
		out = append(out, p)
	}
	return out
}

// docsType documents a struct, or one of its members. A nil result with no
// error means no such type or member.
func (s *Server) docsType(ctx context.Context, req *mcp.CallToolRequest, parts []string, version string) (map[string]any, error) {
	rna := "bpy.types." + parts[0] + ".bl_rna"
	head, err := s.batch(ctx, req, "", bridge.Get(rna).Props(map[string]string{"identifier": "identifier", "description": "description", "base": "base.identifier"}))
	if err != nil {
		return nil, nil // no such type
	}
	url := fmt.Sprintf("https://docs.blender.org/api/%s/bpy.types.%s.html", version, parts[0])
	if len(parts) == 1 {
		res, err := s.batch(ctx, req, "",
			bridge.List(rna+".properties").Props(rnaPropFields),
			bridge.List(rna+".functions").Props(map[string]string{"identifier": "identifier", "description": "description"}))
		if err != nil {
			return nil, err
		}
		props, err := decode[[]rnaProp](res[0])
		if err != nil {
			return nil, err
		}
		fns, err := decode[[]map[string]string](res[1])
		if err != nil {
			return nil, err
		}
		out := map[string]any{"type": json.RawMessage(head[0]), "properties": tidy(props), "functions": fns, "docs": url}
		return out, nil
	}
	member := parts[1]
	prop := bridge.Item(rna+".properties", member)
	if res, err := s.batch(ctx, req, "", bridge.Get(prop).Props(rnaPropFields)); err == nil {
		p, err := decode[rnaProp](res[0])
		if err != nil {
			return nil, err
		}
		out := map[string]any{"owner": parts[0], "property": tidy([]rnaProp{p})[0], "docs": url + "#bpy.types." + parts[0] + "." + member}
		if err := s.docsPropDetail(ctx, req, prop, p.Type, out); err != nil {
			return nil, err
		}
		return out, nil
	}
	fn := bridge.Item(rna+".functions", member)
	res, err := s.batch(ctx, req, "",
		bridge.Get(fn).Props(map[string]string{"identifier": "identifier", "description": "description"}),
		bridge.List(fn+".parameters").Props(rnaPropFields))
	if err != nil {
		return nil, s.docsNoMember(ctx, req, rna, parts[0], member)
	}
	params, err := decode[[]rnaProp](res[1])
	if err != nil {
		return nil, err
	}
	var in, outs []rnaProp
	for _, p := range tidy(params) {
		if p.Output {
			outs = append(outs, p)
		} else {
			in = append(in, p)
		}
	}
	return map[string]any{"owner": parts[0], "function": json.RawMessage(res[0]), "parameters": in, "returns": outs, "docs": url + "#bpy.types." + parts[0] + "." + member}, nil
}

// docsNoMember is the error for a type that exists without that member,
// naming its closest members: a word search for a typo found nothing.
func (s *Server) docsNoMember(ctx context.Context, req *mcp.CallToolRequest, rna, owner, member string) error {
	res, err := s.batch(ctx, req, "", bridge.List(rna+".properties", "identifier"), bridge.List(rna+".functions", "identifier"))
	if err != nil {
		return err
	}
	var names []string
	for _, raw := range res {
		items, err := decode[[]struct {
			Identifier string `json:"identifier"`
		}](raw)
		if err != nil {
			return err
		}
		for _, it := range items {
			names = append(names, it.Identifier)
		}
	}
	m := strings.ToLower(member)
	var close []string
	for _, n := range names {
		l := strings.ToLower(n)
		if editDistance(l, m) <= 2 || (len(m) >= 3 && strings.Contains(l, m)) {
			close = append(close, owner+"."+n)
		}
	}
	if len(close) == 0 {
		return fmt.Errorf("%s has no property or function %q; ask for %s to list them all", owner, member, owner)
	}
	return fmt.Errorf("%s has no property or function %q; did you mean %s?", owner, member, strings.Join(close[:min(len(close), 8)], ", "))
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// docsPropDetail adds what only some property types have: enum values,
// numeric range and length, or the type a pointer or collection holds.
func (s *Server) docsPropDetail(ctx context.Context, req *mcp.CallToolRequest, prop, kind string, out map[string]any) error {
	var step bridge.Step
	switch kind {
	case "ENUM":
		step = bridge.List(prop + ".enum_items").Props(map[string]string{"identifier": "identifier", "name": "name", "description": "description"})
	case "FLOAT", "INT":
		step = bridge.Get(prop).Props(map[string]string{"min": "hard_min", "max": "hard_max", "soft_min": "soft_min", "soft_max": "soft_max", "length": "array_length"})
	case "BOOLEAN":
		step = bridge.Get(prop).Props(map[string]string{"length": "array_length"})
	case "POINTER", "COLLECTION":
		step = bridge.Get(prop).Props(map[string]string{"holds": "fixed_type.identifier"})
	case "STRING":
		step = bridge.Get(prop).Props(map[string]string{"max_length": "length_max"})
	default:
		return nil
	}
	res, err := s.batch(ctx, req, "", step)
	if err != nil {
		return err
	}
	if kind == "ENUM" {
		out["values"] = json.RawMessage(res[0])
		// RNA lists only the built-in items: engines from add-ons (CYCLES)
		// and similar run-time lists are missing from it.
		out["values_note"] = "the built-in values; an enum filled at run time (render engines, add-on lists) can hold more: read a live value with blender_get"
	} else {
		out["detail"] = json.RawMessage(res[0])
	}
	return nil
}

// docsOperator documents mod.op, or lists mod's operators.
func (s *Server) docsOperator(ctx context.Context, req *mcp.CallToolRequest, parts []string, version string) (map[string]any, error) {
	url := fmt.Sprintf("https://docs.blender.org/api/%s/bpy.ops.%s.html", version, parts[0])
	if len(parts) == 1 {
		res, err := s.batch(ctx, req, "", bridge.Dir("bpy.ops."+parts[0]))
		if err != nil {
			return nil, nil
		}
		names, err := decode[[]string](res[0])
		if err != nil {
			return nil, err
		}
		names = slices.DeleteFunc(names, func(n string) bool { return strings.HasPrefix(n, "_") })
		if len(names) == 0 {
			return nil, nil
		}
		return map[string]any{"module": parts[0], "operators": names, "docs": url}, nil
	}
	res, err := s.batch(ctx, req, "",
		bridge.Call("bpy.ops."+parts[0]+"."+parts[1]+".get_rna_type"),
		bridge.Get("$0").Props(map[string]string{"identifier": "identifier", "name": "name", "description": "description"}),
		bridge.List("$0.properties").Props(rnaPropFields))
	if err != nil {
		return nil, nil // no such operator
	}
	params, err := decode[[]rnaProp](res[2])
	if err != nil {
		return nil, err
	}
	params = tidy(params)
	out := map[string]any{"operator": parts[0] + "." + parts[1], "about": json.RawMessage(res[1]), "parameters": params,
		"docs": url + "#bpy.ops." + parts[0] + "." + parts[1]}
	// Enum arguments are where guesses go wrong: list their values.
	values := map[string]json.RawMessage{}
	for _, p := range params {
		if p.Type != "ENUM" {
			continue
		}
		r, err := s.batch(ctx, req, "", bridge.Call("bpy.ops."+parts[0]+"."+parts[1]+".get_rna_type"),
			bridge.List(bridge.Item("$0.properties", p.Identifier)+".enum_items").Props(map[string]string{"identifier": "identifier", "description": "description"}))
		if err == nil {
			values[p.Identifier] = r[1]
		}
	}
	if len(values) > 0 {
		out["enum_values"] = values
	}
	return out, nil
}

// docsSearch finds types and operators whose names contain word.
func (s *Server) docsSearch(ctx context.Context, req *mcp.CallToolRequest, word string) (map[string]any, error) {
	res, err := s.batch(ctx, req, "", bridge.Dir("bpy.types"), bridge.Dir("bpy.ops"))
	if err != nil {
		return nil, err
	}
	types, err := decode[[]string](res[0])
	if err != nil {
		return nil, err
	}
	mods, err := decode[[]string](res[1])
	if err != nil {
		return nil, err
	}
	w := strings.ToLower(word)
	var typeHits, opHits []string
	for _, t := range types {
		if !strings.HasPrefix(t, "_") && strings.Contains(strings.ToLower(t), w) {
			typeHits = append(typeHits, t)
		}
	}
	mods = slices.DeleteFunc(mods, func(m string) bool { return strings.HasPrefix(m, "_") })
	steps := make([]bridge.Step, len(mods))
	for i, m := range mods {
		steps[i] = bridge.Dir("bpy.ops." + m)
	}
	lists, err := s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, err
	}
	for i, raw := range lists {
		ops, err := decode[[]string](raw)
		if err != nil {
			continue
		}
		for _, o := range ops {
			full := mods[i] + "." + o
			if !strings.HasPrefix(o, "_") && strings.Contains(strings.ToLower(full), w) {
				opHits = append(opHits, full)
			}
		}
	}
	more := len(typeHits)+len(opHits) > 2*docsMaxMatches
	typeHits, opHits = typeHits[:min(len(typeHits), docsMaxMatches)], opHits[:min(len(opHits), docsMaxMatches)]
	out := map[string]any{"types": typeHits, "operators": opHits}
	if more {
		out["more"] = "over 40 of each: search for a longer word"
	}
	return out, nil
}
