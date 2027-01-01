package server

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/hair"
)

type hairRigIn struct {
	Mesh          any      `json:"mesh" jsonschema:"the hair mesh (made by blender_hair_strands), or a list of them (e.g. [\"Hair Base\", \"Hair Top\"]) to share one set of chains"`
	Armature      string   `json:"armature"`
	ParentBone    string   `json:"parent_bone,omitempty" jsonschema:"bone the chains hang from and the roots stay on (default head)"`
	Chains        int      `json:"chains,omitempty" jsonschema:"bone chains, one per cluster of strands (default 12)"`
	BonesPerChain int      `json:"bones_per_chain,omitempty" jsonschema:"segments per chain (default 4)"`
	Prefix        string   `json:"prefix,omitempty" jsonschema:"bone name prefix: bones are <prefix>_<chain>_<segment> (default hair)"`
	RootWeight    *float64 `json:"root_weight,omitempty" jsonschema:"hair_root_tip up to which the hair stays fully on parent_bone, 0..1 (default 0.15)"`
}

// hairRigWeightBatch caps the vertex indices sent in one batch of
// vertex_group.add calls.
const hairRigWeightBatch = 200000

// meshNames reads mesh: one name or a list.
func meshNames(v any) ([]string, error) {
	switch m := v.(type) {
	case string:
		if m != "" {
			return []string{m}, nil
		}
	case []any:
		var out []string
		for _, x := range m {
			s, ok := x.(string)
			if !ok || s == "" {
				return nil, fmt.Errorf("mesh: want object names, got %v", x)
			}
			out = append(out, s)
		}
		if len(out) > 0 {
			return dedupe(out), nil
		}
	}
	return nil, fmt.Errorf("mesh is required: a hair object's name or a list of them")
}

func rowsToMat4(rows [][]float64) [4][4]float64 {
	var m [4][4]float64
	for i := 0; i < 4 && i < len(rows); i++ {
		copy(m[i][:], rows[i])
	}
	return m
}

func matMul(a, b [4][4]float64) [4][4]float64 {
	var out [4][4]float64
	for i := range 4 {
		for j := range 4 {
			for k := range 4 {
				out[i][j] += a[i][k] * b[k][j]
			}
		}
	}
	return out
}

func (s *Server) registerHairRig() {
	add(s, &mcp.Tool{
		Name: "blender_hair_rig",
		Description: "Rig a blender_hair_strands groom so it can swing: clusters the strands (by root and tip) into chains of bones " +
			"laid along each cluster's mean strand, named <prefix>_<chain>_<segment> (segment 0 at the root, parented to parent_bone; " +
			"each next segment parented and connected to the one before), and skins the hair to them. " +
			"Each vertex stays fully on parent_bone up to root_weight along the strand (hair_root_tip), then eases onto the chain, " +
			"blending along it between segments; across chains a strand blends between its nearest two by distance at rest, " +
			"so neighbouring strands do not split apart. Weights are normalised, at most 4 per vertex. " +
			"The hair loses any bone parent and becomes a child of the armature object with an Armature modifier " +
			"(as blender_auto_skin leaves a mesh), keeping its rest-pose place: at rest the deformed hair is exactly the original. " +
			"Give several meshes (e.g. a base and a top layer) to share one set of chains. Drive the chains by posing or baking them " +
			"(blender_pose_bone, blender_animate). Defaults: parent_bone head, chains 12, bones_per_chain 4, prefix hair, root_weight 0.15.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in hairRigIn) (any, error) {
		meshes, err := meshNames(in.Mesh)
		if err != nil {
			return nil, err
		}
		if in.Armature == "" {
			return nil, fmt.Errorf("armature is required")
		}
		p := hair.RigParams{Chains: in.Chains, BonesPerChain: in.BonesPerChain, RootWeight: 0.15}
		if p.Chains == 0 {
			p.Chains = 12
		}
		if p.BonesPerChain == 0 {
			p.BonesPerChain = 4
		}
		if in.RootWeight != nil {
			p.RootWeight = *in.RootWeight
		}
		if p.Chains < 1 || p.Chains > 256 {
			return nil, fmt.Errorf("chains must be 1..256, got %d", p.Chains)
		}
		if p.BonesPerChain < 1 || p.BonesPerChain > 32 {
			return nil, fmt.Errorf("bones_per_chain must be 1..32, got %d", p.BonesPerChain)
		}
		if p.RootWeight < 0 || p.RootWeight >= 1 {
			return nil, fmt.Errorf("root_weight must be in [0, 1), got %g", p.RootWeight)
		}
		parent := or(in.ParentBone, "head")
		prefix := or(in.Prefix, "hair")
		arm := bridge.Obj(in.Armature)

		// what the objects are
		steps := []bridge.Step{bridge.Get(arm, "type")}
		for _, m := range meshes {
			steps = append(steps, bridge.Get(bridge.Obj(m), "type"))
		}
		res, err := s.batch(ctx, req, "hair rig", steps...)
		if err != nil {
			return nil, err
		}
		if t, _ := decode[struct{ Type string }](res[0]); t.Type != "ARMATURE" {
			return nil, fmt.Errorf("%q is a %s, not an armature", in.Armature, t.Type)
		}
		for i, m := range meshes {
			if t, _ := decode[struct{ Type string }](res[1+i]); t.Type != "MESH" {
				return nil, fmt.Errorf("%q is a %s, not a hair mesh", m, t.Type)
			}
		}
		steps = []bridge.Step{bridge.List(arm+".data.bones", "name"), bridge.Get(arm+".data", "pose_position")}
		for _, m := range meshes {
			o := bridge.Obj(m)
			steps = append(steps, bridge.List(o+".data.attributes", "name", "domain", "data_type"),
				bridge.List(o+".modifiers", "type"), bridge.List(o+".vertex_groups", "name"))
		}
		if res, err = s.batch(ctx, req, "hair rig", steps...); err != nil {
			return nil, err
		}
		bones, err := decode[[]struct{ Name string }](res[0])
		if err != nil {
			return nil, err
		}
		have := map[string]bool{}
		for _, b := range bones {
			have[b.Name] = true
		}
		if !have[parent] {
			return nil, fmt.Errorf("armature %q has no bone %q for parent_bone", in.Armature, parent)
		}
		pose, err := decode[struct {
			PosePosition string `json:"pose_position"`
		}](res[1])
		if err != nil {
			return nil, err
		}
		groups := make([][]string, len(meshes))
		for i, m := range meshes {
			attrs, err := decode[[]struct{ Name, Domain, DataType string }](res[2+3*i])
			if err != nil {
				return nil, err
			}
			ok := false
			for _, a := range attrs {
				ok = ok || a.Name == "hair_root_tip"
			}
			if !ok {
				return nil, fmt.Errorf("%q has no hair_root_tip attribute: rig a groom made by blender_hair_strands", m)
			}
			mods, err := decode[[]struct{ Type string }](res[3+3*i])
			if err != nil {
				return nil, err
			}
			for _, md := range mods {
				if md.Type == "ARMATURE" {
					return nil, fmt.Errorf("%q already has an Armature modifier; remove it (blender_remove_modifier) before rigging it again", m)
				}
			}
			vgs, err := decode[[]struct{ Name string }](res[4+3*i])
			if err != nil {
				return nil, err
			}
			for _, g := range vgs {
				groups[i] = append(groups[i], g.Name)
			}
		}

		// Rest-pose placement: the hair is bone-parented to the head, so
		// its world transform follows the head's pose. Read it with the
		// armature at rest, which is where the weights bind it.
		steps = []bridge.Step{bridge.Set(arm+".data", map[string]any{"pose_position": "REST"}),
			bridge.Call("bpy.context.view_layer.update"),
			bridge.Get(arm, "matrix_world").Depth(3)}
		for _, m := range meshes {
			o := bridge.Obj(m)
			steps = append(steps, bridge.Get(o, "matrix_world").Depth(3),
				bridge.Array(o+".data.vertices", "co", 3, "float"),
				bridge.Array(bridge.Item(o+".data.attributes", "hair_root_tip")+".data", "value", 1, "float"))
		}
		steps = append(steps, bridge.Set(arm+".data", map[string]any{"pose_position": or(pose.PosePosition, "POSE")}),
			bridge.Call("bpy.context.view_layer.update"))
		if res, err = s.batch(ctx, req, "hair rig", steps...); err != nil {
			return nil, err
		}
		type mw struct {
			MW [][]float64 `json:"matrix_world"`
		}
		am, err := decode[mw](res[2])
		if err != nil {
			return nil, err
		}
		armInv, err := affineInverse(rowsToMat4(am.MW))
		if err != nil {
			return nil, fmt.Errorf("armature: %w", err)
		}
		var co []hair.Vec
		var rootTip []float32
		rest := make([][4][4]float64, len(meshes))
		offset := make([]int, len(meshes)+1)
		var strands []hair.Strand
		for i, m := range meshes {
			w, err := decode[mw](res[3+3*i])
			if err != nil {
				return nil, err
			}
			rest[i] = rowsToMat4(w.MW)
			toArm := matMul(armInv, rest[i])
			c32, err := decodeFloats(res[4+3*i])
			if err != nil {
				return nil, err
			}
			rt, err := decodeFloats(res[5+3*i])
			if err != nil {
				return nil, err
			}
			if len(rt)*3 != len(c32) {
				return nil, fmt.Errorf("%q: %d vertices but %d hair_root_tip values (not a point attribute?)", m, len(c32)/3, len(rt))
			}
			local := make([]hair.Vec, len(rt))
			for v := range local {
				q := []float64{float64(c32[3*v]), float64(c32[3*v+1]), float64(c32[3*v+2])}
				xform(toArm, q)
				local[v] = hair.Vec{q[0], q[1], q[2]}
			}
			ss, err := hair.SplitStrands(local, rt)
			if err != nil {
				return nil, fmt.Errorf("%q: %w", m, err)
			}
			base := len(co)
			for _, st := range ss {
				for k := range st.Verts {
					st.Verts[k] += base
				}
				strands = append(strands, st)
			}
			co = append(co, local...)
			rootTip = append(rootTip, rt...)
			offset[i+1] = len(co)
		}
		rig, err := hair.RigGroom(strands, rootTip, p)
		if err != nil {
			return nil, err
		}

		// bones
		b := p.BonesPerChain
		names := []string{parent}
		chains := make([][]string, len(rig.Chains))
		var newBones []bone
		for c, joints := range rig.Chains {
			for j := range b {
				n := fmt.Sprintf("%s_%d_%d", prefix, c, j)
				if have[n] {
					return nil, fmt.Errorf("armature %q already has a bone %q; give another prefix", in.Armature, n)
				}
				bn := bone{Name: n, Head: vec6(joints[j]), Tail: vec6(joints[j+1]), Parent: parent}
				if j > 0 {
					bn.Parent, bn.Connected = chains[c][j-1], true
				}
				chains[c] = append(chains[c], n)
				names = append(names, n)
				newBones = append(newBones, bn)
			}
		}
		if _, err := s.batch(ctx, req, "hair rig bones", boneSteps(in.Armature, newBones, false)...); err != nil {
			return nil, err
		}

		// parent, groups, modifier
		calls := hair.WeightCalls(rig.Weights, len(names))
		for i, m := range meshes {
			o := bridge.Obj(m)
			steps := []bridge.Step{
				bridge.Set(o, map[string]any{"parent": bridge.Ref(arm), "parent_type": "OBJECT"}),
				bridge.Call(o + ".matrix_parent_inverse.identity"),
				bridge.Set(o, map[string]any{"matrix_world": rest[i]}),
			}
			mine := map[string]bool{}
			for _, n := range names {
				mine[n] = true
			}
			for _, g := range groups[i] {
				if mine[g] {
					steps = append(steps, bridge.Call(o+".vertex_groups.remove", bridge.Ref(bridge.Item(o+".vertex_groups", g))))
				}
			}
			for _, n := range names {
				steps = append(steps, bridge.Call(o+".vertex_groups.new").KW(map[string]any{"name": n}))
			}
			mod := len(steps)
			steps = append(steps, bridge.Call(o+".modifiers.new", "Armature", "ARMATURE"),
				bridge.Set(fmt.Sprintf("$%d", mod), map[string]any{"object": bridge.Ref(arm), "use_vertex_groups": true, "use_bone_envelopes": false}))
			if _, err := s.batch(ctx, req, "hair rig skin", steps...); err != nil {
				return nil, err
			}
			// weights, a batch at a time
			steps, sent := nil, 0
			for _, wc := range calls {
				var vs []int
				for _, v := range wc.Verts {
					if v >= offset[i] && v < offset[i+1] {
						vs = append(vs, v-offset[i])
					}
				}
				if len(vs) == 0 {
					continue
				}
				steps = append(steps, bridge.Call(bridge.Item(o+".vertex_groups", names[wc.Group])+".add", vs, wc.Weight, "ADD"))
				if sent += len(vs); sent >= hairRigWeightBatch {
					if _, err := s.batch(ctx, req, "hair rig weights", steps...); err != nil {
						return nil, err
					}
					steps, sent = nil, 0
				}
			}
			if len(steps) > 0 {
				if _, err := s.batch(ctx, req, "hair rig weights", steps...); err != nil {
					return nil, err
				}
			}
		}
		return map[string]any{
			"armature": in.Armature, "meshes": meshes, "parent_bone": parent, "chains": chains,
			"chain_count": len(chains), "bones_per_chain": b, "bones": len(chains) * b,
			"strands": rig.Strands, "vertices": len(co), "max_influences": hair.MaxInfluences,
			"parented":    "child of " + in.Armature + " (parent type OBJECT) with an Armature modifier",
			"root_weight": p.RootWeight,
		}, nil
	})
}

func vec6(v hair.Vec) []float64 { return []float64{round6(v[0]), round6(v[1]), round6(v[2])} }
