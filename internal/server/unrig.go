package server

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type unrigIn struct {
	Armature string `json:"armature" jsonschema:"the armature object to remove"`
}

// registerUnrig adds blender_unrig: take an armature out of a scene
// without the meshes it deforms snapping back to rest or its children
// jumping.
func (s *Server) registerUnrig() {
	add(s, &mcp.Tool{
		Name: "blender_unrig",
		Description: "Remove an armature cleanly: apply (not delete) every Armature modifier that uses it, so its meshes keep the current pose; " +
			"unparent its children, bone-parented ones too, keeping where they are in the world; report anything else that still refers to it " +
			"(constraints, drivers, other modifiers); then delete it.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in unrigIn) (any, error) {
		arm := bridge.Obj(in.Armature)
		res, err := s.batch(ctx, req, "",
			bridge.Get(arm, "type", "data.name", "data.users"),
			bridge.List("bpy.data.objects").Props(map[string]string{"name": "name", "parent": "parent.name"}),
			// Every datablock using the rig (modifiers, constraints,
			// drivers, parenting).
			bridge.Get(fmt.Sprintf("sorted(bpy.data.user_map(subset=[%s])[%s], key=repr)", arm, arm)))
		if err != nil {
			return nil, err
		}
		info, err := decode[struct {
			Type  string `json:"type"`
			Data  string `json:"data.name"`
			Users int    `json:"data.users"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		if info.Type != "ARMATURE" {
			return nil, fmt.Errorf("%s is a %s, not an armature", in.Armature, info.Type)
		}
		objects, err := decode[[]struct {
			Name   string  `json:"name"`
			Parent *string `json:"parent"`
		}](res[1])
		if err != nil {
			return nil, err
		}
		users, err := decode[[]struct {
			Ref string `json:"$ref"`
		}](res[2])
		if err != nil {
			return nil, err
		}
		isChild := map[string]bool{}
		for _, o := range objects {
			isChild[o.Name] = o.Parent != nil && *o.Parent == in.Armature
		}
		var steps []bridge.Step
		applied := []string{}
		children := []string{}
		leftover := map[string][]string{}
		for _, u := range users {
			r := u.Ref
			name, isObj := objectRepr(r)
			if name == in.Armature && isObj || strings.HasPrefix(r, "bpy.data.collections[") || strings.HasPrefix(r, "bpy.data.scenes[") {
				continue
			}
			if !isObj {
				leftover[r] = []string{"a driver or other reference"}
				continue
			}
			found, err := s.rigUses(ctx, req, name, in.Armature)
			if err != nil {
				return nil, err
			}
			for _, u := range found {
				if u.kind == "modifier" && u.typ == "ARMATURE" && u.objType == "MESH" {
					steps = append(steps, bridge.Op("object.modifier_apply", map[string]any{"modifier": u.name}).Ctx(selection(name, nil)))
					applied = append(applied, name+": "+u.name)
					continue
				}
				leftover[name] = append(leftover[name], fmt.Sprintf("%s %s (%s)", u.kind, u.name, u.typ))
			}
			if len(found) == 0 && !isChild[name] {
				leftover[name] = []string{"a driver, bone constraint or other reference (not an object modifier or constraint)"}
			}
		}
		// Unparent after applying: the modifiers evaluate with the rig
		// still in place. matrix_world is read first and put back after,
		// so bone- and object-parented children stay put.
		for _, o := range objects {
			if o.Parent == nil || *o.Parent != in.Armature {
				continue
			}
			c := bridge.Obj(o.Name)
			n := len(steps)
			steps = append(steps,
				bridge.Call(c+".matrix_world.copy"),
				bridge.Set(c, map[string]any{"parent": nil}),
				bridge.Set(c, map[string]any{"parent_type": "OBJECT", "parent_bone": ""}),
				bridge.Set(c, map[string]any{"matrix_world": bridge.Ref(fmt.Sprintf("$%d", n))}))
			children = append(children, o.Name)
		}
		steps = append(steps, bridge.Call("bpy.data.objects.remove", bridge.Ref(arm)).KW(map[string]any{"do_unlink": true}))
		if info.Users == 1 {
			// Only this object used the armature data; do not leave it
			// behind as an orphan.
			steps = append(steps, bridge.Call("bpy.data.armatures.remove", bridge.Ref(bridge.Item("bpy.data.armatures", info.Data))))
		}
		if _, err := s.batch(ctx, req, "unrig "+in.Armature, steps...); err != nil {
			return nil, err
		}
		out := map[string]any{"removed": in.Armature, "applied_modifiers": applied, "unparented": children}
		if info.Users == 1 {
			out["removed_armature_data"] = info.Data
		}
		if len(leftover) > 0 {
			names := make([]string, 0, len(leftover))
			for n := range leftover {
				names = append(names, n)
			}
			sort.Strings(names)
			list := make([]map[string]any, len(names))
			for i, n := range names {
				list[i] = map[string]any{"datablock": n, "refers_by": leftover[n]}
			}
			out["still_referring"] = list
			out["note"] = "these referred to the armature and now point at nothing; fix or remove them"
		}
		return out, nil
	})
}

// objectRepr reads an object's name out of its bpy repr.
func objectRepr(r string) (string, bool) {
	if !strings.HasPrefix(r, "bpy.data.objects[") || !strings.HasSuffix(r, "]") {
		return "", false
	}
	n, err := strconv.Unquote(strings.TrimSuffix(strings.TrimPrefix(r, "bpy.data.objects["), "]"))
	if err != nil {
		// Python quotes with ' where Go wants "; names with quotes in
		// them are rare enough to fall back to trimming.
		n = strings.Trim(strings.TrimSuffix(strings.TrimPrefix(r, "bpy.data.objects["), "]"), "'")
	}
	return n, true
}

type rigUse struct{ kind, name, typ, objType string }

// rigUses lists the modifiers and constraints of object that target rig.
// Their target lives in differently named fields, or none, so each is
// asked for object.name or target.name and one without the field skipped.
func (s *Server) rigUses(ctx context.Context, req *mcp.CallToolRequest, object, rig string) ([]rigUse, error) {
	o := bridge.Obj(object)
	res, err := s.batch(ctx, req, "", bridge.Get(o, "type"),
		bridge.List(o+".modifiers").Props(map[string]string{"name": "name", "type": "type"}),
		bridge.List(o+".constraints").Props(map[string]string{"name": "name", "type": "type"}))
	if err != nil {
		return nil, err
	}
	ot, err := decode[struct {
		Type string `json:"type"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	type item struct{ Name, Type string }
	var out []rigUse
	for i, kind := range []string{"modifier", "constraint"} {
		items, err := decode[[]item](res[i+1])
		if err != nil {
			return nil, err
		}
		coll, field := ".modifiers", "object.name"
		if kind == "constraint" {
			coll, field = ".constraints", "target.name"
		}
		for _, it := range items {
			r, err := s.batch(ctx, req, "", bridge.Get(bridge.Item(o+coll, it.Name), field))
			if err != nil {
				if strings.Contains(err.Error(), "AttributeError") {
					continue
				}
				return nil, err
			}
			t, err := decode[map[string]*string](r[0])
			if err != nil {
				return nil, err
			}
			if v := t[field]; v != nil && *v == rig {
				out = append(out, rigUse{kind, it.Name, it.Type, ot.Type})
			}
		}
	}
	return out, nil
}
