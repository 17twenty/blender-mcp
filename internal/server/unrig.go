package server

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type unrigIn struct {
	Armature      string `json:"armature" jsonschema:"the armature object to remove"`
	RemoveDrivers bool   `json:"remove_drivers,omitempty" jsonschema:"also delete the drivers (F-curve drivers) with a variable targeting the armature or its data, which would otherwise point at nothing; reported under removed_drivers. Default false: they are only reported"`
}

// registerUnrig adds blender_unrig: take an armature out of a scene
// without the meshes it deforms snapping back to rest or its children
// jumping.
func (s *Server) registerUnrig() {
	add(s, &mcp.Tool{
		Name: "blender_unrig",
		Description: "Remove an armature cleanly: apply (not delete) every Armature modifier that uses it, and bake the deform of meshes parented to it " +
			"with parent type Armature (listed under applied_parent_deform), so its meshes keep the current pose; " +
			"unparent its children, bone-parented ones too, keeping where they are in the world; report anything else that still refers to it " +
			"(constraints, other modifiers, driver variables targeting it or its armature data); then delete it. " +
			"remove_drivers: true also deletes those drivers (only those with a variable targeting the rig or its data) and lists them under removed_drivers.",
		Annotations: destructive,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in unrigIn) (any, error) {
		arm := bridge.Obj(in.Armature)
		res, err := s.batch(ctx, req, "",
			bridge.Get(arm, "type", "data.name", "data.users"),
			bridge.List("bpy.data.objects").Props(map[string]string{"name": "name", "parent": "parent.name", "parent_type": "parent_type", "type": "type"}),
			// Every datablock using the rig (modifiers, constraints,
			// drivers, parenting).
			bridge.Get(fmt.Sprintf("sorted(bpy.data.user_map(subset=[%s])[%s], key=repr)", arm, arm)),
			// Drivers can target the armature data instead of the object.
			bridge.Get(fmt.Sprintf("sorted(bpy.data.user_map(subset=[%s.data])[%s.data], key=repr)", arm, arm)))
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
			Name       string  `json:"name"`
			Parent     *string `json:"parent"`
			ParentType string  `json:"parent_type"`
			Type       string  `json:"type"`
		}](res[1])
		if err != nil {
			return nil, err
		}
		type ref struct {
			Ref string `json:"$ref"`
		}
		users, err := decode[[]ref](res[2])
		if err != nil {
			return nil, err
		}
		dataUsers, err := decode[[]ref](res[3])
		if err != nil {
			return nil, err
		}
		isChild := map[string]bool{}
		for _, o := range objects {
			isChild[o.Name] = o.Parent != nil && *o.Parent == in.Armature
		}
		var steps []bridge.Step
		applied := []string{}
		parentDeform := []string{}
		children := []string{}
		leftover := map[string][]string{}
		removedDrivers := map[string][]string{}
		// dead holds, per datablock path, the indices of its drivers to
		// delete; dedupes a datablock using both the rig and its data.
		dead := map[string]map[int]bool{}
		driverHits := func(r, key string, descs []string, idx []int) {
			into := leftover
			if in.RemoveDrivers {
				into = removedDrivers
				if dead[r] == nil {
					dead[r] = map[int]bool{}
				}
				for _, i := range idx {
					dead[r][i] = true
				}
			}
			for _, d := range descs {
				if !slices.Contains(into[key], d) {
					into[key] = append(into[key], d)
				}
			}
		}
		// A mesh parented with parent_type ARMATURE deforms through a
		// virtual Armature modifier at the top of its stack. Make it a real
		// one there and apply it, before any real modifier is applied.
		for _, o := range objects {
			if !isChild[o.Name] || o.ParentType != "ARMATURE" || o.Type != "MESH" {
				continue
			}
			c := bridge.Obj(o.Name)
			mods, err := s.batch(ctx, req, "", bridge.List(c+".modifiers").Props(map[string]string{"name": "name"}))
			if err != nil {
				return nil, err
			}
			have, err := decode[[]struct {
				Name string `json:"name"`
			}](mods[0])
			if err != nil {
				return nil, err
			}
			taken := map[string]bool{}
			for _, m := range have {
				taken[m.Name] = true
			}
			mod := "Armature (parent deform)"
			for i := 2; taken[mod]; i++ {
				mod = fmt.Sprintf("Armature (parent deform) %d", i)
			}
			n := len(steps)
			steps = append(steps,
				bridge.Call(c+".matrix_world.copy"),
				bridge.Set(c, map[string]any{"parent_type": "OBJECT"}),
				bridge.Set(c, map[string]any{"matrix_world": bridge.Ref(fmt.Sprintf("$%d", n))}),
				bridge.Call(c+".modifiers.new", mod, "ARMATURE"),
				// The parent deform uses vertex groups, not envelopes: the
				// modifier's defaults.
				bridge.Set(fmt.Sprintf("$%d", n+3), map[string]any{"object": bridge.Ref(arm)}),
				bridge.Op("object.modifier_move_to_index", map[string]any{"modifier": mod, "index": 0}).Ctx(selection(o.Name, nil)),
				bridge.Op("object.modifier_apply", map[string]any{"modifier": mod}).Ctx(selection(o.Name, nil)))
			parentDeform = append(parentDeform, o.Name)
		}
		for _, u := range users {
			r := u.Ref
			name, isObj := objectRepr(r)
			if name == in.Armature && isObj || strings.HasPrefix(r, "bpy.data.collections[") || strings.HasPrefix(r, "bpy.data.scenes[") {
				continue
			}
			drivers, idx, err := s.rigDrivers(ctx, req, r, in.Armature, info.Data)
			if err != nil {
				return nil, err
			}
			if !isObj {
				if len(drivers) == 0 {
					leftover[r] = []string{"a driver or other reference"}
				}
				driverHits(r, r, drivers, idx)
				continue
			}
			driverHits(r, name, drivers, idx)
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
			if len(found) == 0 && len(drivers) == 0 && !isChild[name] {
				leftover[name] = []string{"a driver, bone constraint or other reference (not an object modifier or constraint)"}
			}
		}
		// Users of the armature data: only drivers matter here (the rig
		// itself, and any other armature sharing the data, use it as .data).
		for _, u := range dataUsers {
			r := u.Ref
			name, isObj := objectRepr(r)
			if name == in.Armature && isObj {
				continue
			}
			drivers, idx, err := s.rigDrivers(ctx, req, r, in.Armature, info.Data)
			if err != nil {
				return nil, err
			}
			key := r
			if isObj {
				key = name
			}
			driverHits(r, key, drivers, idx)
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
		// Delete dead drivers highest index first, so the indices read
		// above still name the same F-curves.
		deadOn := make([]string, 0, len(dead))
		for r := range dead {
			deadOn = append(deadOn, r)
		}
		sort.Strings(deadOn)
		for _, r := range deadOn {
			idx := make([]int, 0, len(dead[r]))
			for i := range dead[r] {
				idx = append(idx, i)
			}
			sort.Sort(sort.Reverse(sort.IntSlice(idx)))
			for _, i := range idx {
				steps = append(steps, bridge.Call(r+".animation_data.drivers.remove", bridge.Ref(fmt.Sprintf("%s.animation_data.drivers[%d]", r, i))))
			}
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
		if len(parentDeform) > 0 {
			out["applied_parent_deform"] = parentDeform
		}
		if info.Users == 1 {
			out["removed_armature_data"] = info.Data
		}
		if len(removedDrivers) > 0 {
			out["removed_drivers"] = removedDrivers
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

// rigDrivers describes the drivers on the datablock at path r with a
// variable targeting the rig object or its armature data, one line per such
// variable, and gives the indices of those drivers in animation_data.drivers.
func (s *Server) rigDrivers(ctx context.Context, req *mcp.CallToolRequest, r, rig, data string) ([]string, []int, error) {
	res, err := s.batch(ctx, req, "", bridge.Get(r, "animation_data"))
	if err != nil {
		if strings.Contains(err.Error(), "AttributeError") {
			return nil, nil, nil // a datablock that cannot be animated
		}
		return nil, nil, err
	}
	ad, err := decode[map[string]any](res[0])
	if err != nil {
		return nil, nil, err
	}
	if ad["animation_data"] == nil {
		return nil, nil, nil
	}
	res, err = s.batch(ctx, req, "", bridge.List(r+".animation_data.drivers").Props(map[string]string{"path": "data_path", "index": "array_index"}))
	if err != nil {
		return nil, nil, err
	}
	drivers, err := decode[[]struct {
		Path  string `json:"path"`
		Index int    `json:"index"`
	}](res[0])
	if err != nil || len(drivers) == 0 {
		return nil, nil, err
	}
	props := map[string]string{"name": "name", "type": "type"}
	for _, t := range []string{"0", "1"} {
		props["id"+t] = "targets[" + t + "].id.name"
		props["idtype"+t] = "targets[" + t + "].id_type"
		props["bone"+t] = "targets[" + t + "].bone_target"
		props["path"+t] = "targets[" + t + "].data_path"
	}
	steps := make([]bridge.Step, len(drivers))
	for i := range drivers {
		steps[i] = bridge.List(fmt.Sprintf("%s.animation_data.drivers[%d].driver.variables", r, i)).Props(props)
	}
	res, err = s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, nil, err
	}
	var out []string
	var idx []int
	for i, d := range drivers {
		vars, err := decode[[]map[string]*string](res[i])
		if err != nil {
			return nil, nil, err
		}
		for _, v := range vars {
			str := func(k string) string {
				if v[k] == nil {
					return ""
				}
				return *v[k]
			}
			for _, t := range []string{"0", "1"} {
				var what string
				switch {
				case str("idtype"+t) == "OBJECT" && str("id"+t) == rig:
					what = "rig"
					if b := str("bone" + t); b != "" && str("type") != "SINGLE_PROP" {
						what = "bone " + b
					}
				case str("idtype"+t) == "ARMATURE" && str("id"+t) == data:
					what = "armature data"
				default:
					continue
				}
				if p := str("path" + t); p != "" && str("type") == "SINGLE_PROP" {
					what += " " + p
				}
				out = append(out, fmt.Sprintf("driver %s[%d] variable %s (%s, %s)", d.Path, d.Index, str("name"), str("type"), what))
				if !slices.Contains(idx, i) {
					idx = append(idx, i)
				}
				break
			}
		}
	}
	return out, idx, nil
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
