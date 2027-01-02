package server

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// blender_fit_colliders: ellipsoid colliders for blender_spring_bake and
// blender_hair_strands fitted to the body they stand for. Blender only
// reports the rest-pose vertices, vertex-group weights, bone rests and
// parenting; grouping and fitting are here, in Go.

type fitCollidersIn struct {
	Mesh          any      `json:"mesh" jsonschema:"the body mesh, or a list of them (e.g. [\"Body\", \"Shirt\", \"Trousers\"]): each bone's ellipsoid covers its vertices from all of them"`
	Armature      string   `json:"armature" jsonschema:"the armature the meshes are skinned (vertex groups named after bones) or bone-parented to"`
	Bones         []string `json:"bones,omitempty" jsonschema:"bones to fit (default: every bone with vertices)"`
	Margin        *float64 `json:"margin,omitempty" jsonschema:"metres added to every radius (default 0.005)"`
	PerBone       int      `json:"per_bone,omitempty" jsonschema:"ellipsoids per bone, 1-3 (default 1): 2 or 3 split a long bone into equal lengths along it"`
	MaxWeightOnly bool     `json:"max_weight_only,omitempty" jsonschema:"give each vertex only to its strongest bone (instead of to every bone it has at least min_weight of)"`
	MinWeight     *float64 `json:"min_weight,omitempty" jsonschema:"a vertex belongs to a bone's group when its weight is at least this (default 0.5; ignored with max_weight_only)"`
	Coverage      *float64 `json:"coverage,omitempty" jsonschema:"fraction of each group's vertices the ellipsoid must hold before margin, 0.5-1 (default 0.95; 1 holds every vertex)"`
}

type fitColliderOut struct {
	Bone   string     `json:"bone"`
	Center [3]float64 `json:"center"`
	Radii  [3]float64 `json:"radii"`
}

type hairColliderOut struct {
	Center [3]float64 `json:"center"`
	Radii  [3]float64 `json:"radii"`
}

type fitReport struct {
	Bone     string  `json:"bone"`
	Segment  int     `json:"segment"`
	Vertices int     `json:"vertices"`
	Inside   float64 `json:"inside"`
}

// fitEllipsoid fits an axis-aligned ellipsoid to pts that holds at least
// the coverage fraction of them, of least volume among those centred on
// the points' bounding-box centre: the axis ratios are searched (on a log
// grid, then refined) and, for each, the size is the coverage quantile of
// the points' normalised radii. It returns the centre, the radii before
// margin and the fraction of pts inside.
func fitEllipsoid(pts [][3]float64, coverage float64) (c, r [3]float64, inside float64) {
	if len(pts) == 0 {
		return
	}
	lo, hi := pts[0], pts[0]
	for _, p := range pts {
		for a := range 3 {
			lo[a], hi[a] = math.Min(lo[a], p[a]), math.Max(hi[a], p[a])
		}
	}
	var h [3]float64
	for a := range 3 {
		c[a] = (lo[a] + hi[a]) / 2
		h[a] = math.Max((hi[a]-lo[a])/2, 1e-3)
	}
	// search on at most ~4000 points; the final size uses them all
	sample := pts
	if len(pts) > 4000 {
		stride := (len(pts) + 3999) / 4000
		sample = nil
		for i := 0; i < len(pts); i += stride {
			sample = append(sample, pts[i])
		}
	}
	q := make([]float64, len(pts))
	// scaleFor: the size s so that the coverage fraction of ps has
	// sum(((p-c)/(h*e))^2) <= s^2; radii are then h*e*s.
	scaleFor := func(ps [][3]float64, e [3]float64) float64 {
		qs := q[:len(ps)]
		for i, p := range ps {
			v := 0.0
			for a := range 3 {
				d := (p[a] - c[a]) / (h[a] * e[a])
				v += d * d
			}
			qs[i] = v
		}
		k := int(math.Ceil(coverage*float64(len(ps)))) - 1
		k = min(max(k, 0), len(ps)-1)
		return math.Sqrt(quickSelect(qs, k))
	}
	best, bestE := math.Inf(1), [3]float64{1, 1, 1}
	try := func(u1, u2 float64) {
		e := [3]float64{1, math.Exp(u1), math.Exp(u2)}
		s := scaleFor(sample, e)
		if v := e[1] * e[2] * s * s * s; v < best {
			best, bestE = v, e
		}
	}
	for i := -15; i <= 15; i++ {
		for j := -15; j <= 15; j++ {
			try(0.1*float64(i), 0.1*float64(j))
		}
	}
	u1, u2 := math.Log(bestE[1]), math.Log(bestE[2])
	for i := -5; i <= 5; i++ {
		for j := -5; j <= 5; j++ {
			try(u1+0.02*float64(i), u2+0.02*float64(j))
		}
	}
	s := scaleFor(pts, bestE)
	n := 0
	for a := range 3 {
		r[a] = h[a] * bestE[a] * s
	}
	for _, p := range pts {
		v := 0.0
		for a := range 3 {
			d := (p[a] - c[a]) / r[a]
			v += d * d
		}
		if v <= 1+1e-9 {
			n++
		}
	}
	return c, r, float64(n) / float64(len(pts))
}

// quickSelect returns the k-th smallest of xs (reordering it).
func quickSelect(xs []float64, k int) float64 {
	lo, hi := 0, len(xs)-1
	for lo < hi {
		p := xs[(lo+hi)/2]
		i, j := lo, hi
		for i <= j {
			for xs[i] < p {
				i++
			}
			for xs[j] > p {
				j--
			}
			if i <= j {
				xs[i], xs[j] = xs[j], xs[i]
				i++
				j--
			}
		}
		if k <= j {
			hi = j
		} else if k >= i {
			lo = i
		} else {
			return xs[k]
		}
	}
	return xs[k]
}

// fitBodyVertex is one rest-pose world vertex and the bones it belongs to.
type fitBodyVertex struct {
	p     [3]float64
	bones []int
}

// fitSegment is which of n equal lengths along head->tail p projects onto.
func fitSegment(p, head, tail [3]float64, n int) int {
	var d, ax [3]float64
	l2 := 0.0
	for a := range 3 {
		ax[a], d[a] = tail[a]-head[a], p[a]-head[a]
		l2 += ax[a] * ax[a]
	}
	if n <= 1 || l2 == 0 {
		return 0
	}
	t := (d[0]*ax[0] + d[1]*ax[1] + d[2]*ax[2]) / l2
	return min(max(int(math.Floor(t*float64(n))), 0), n-1)
}

func transformPoint(m [4][4]float64, p [3]float64) [3]float64 {
	var out [3]float64
	for i := range 3 {
		out[i] = m[i][0]*p[0] + m[i][1]*p[1] + m[i][2]*p[2] + m[i][3]
	}
	return out
}

func (s *Server) registerFitColliders() {
	add(s, &mcp.Tool{
		Name: "blender_fit_colliders",
		Description: "Fit ellipsoid colliders to a skinned or bone-parented body (one or more meshes, e.g. body, shirt and trousers), " +
			"one or more per bone, in rest-pose world space, for blender_spring_bake's and blender_hair_strands' colliders. " +
			"A vertex belongs to a bone when its vertex-group weight for it is at least min_weight (default 0.5), or, with max_weight_only, " +
			"when that bone is its strongest; every vertex of a mesh bone-parented to the armature belongs to its parent_bone. " +
			"per_bone 2-3 splits a bone's vertices into equal lengths along it. Each group gets the least-volume world-axis-aligned ellipsoid " +
			"centred on its bounding box that holds coverage (default 0.95) of its vertices, then margin (default 0.005 m) is added to every radius. " +
			"Ellipsoids are never rotated: the consumers take only world-axis radii, so a diagonal bone (a T-pose arm is fine, an A-pose one is not) gets a rounder, larger one. " +
			"Returns colliders [{bone, center, radii}] to pass verbatim to blender_spring_bake, hair_colliders (the same without bone) for blender_hair_strands, " +
			"and fits with each group's vertex count and the fraction inside after margin. The pose is left as it was.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in fitCollidersIn) (any, error) {
		meshes, err := meshNames(in.Mesh)
		if err != nil {
			return nil, fmt.Errorf("mesh is required: a body mesh's name or a list of them")
		}
		if in.Armature == "" {
			return nil, fmt.Errorf("armature is required")
		}
		margin, minW, coverage := 0.005, 0.5, 0.95
		if in.Margin != nil {
			margin = *in.Margin
		}
		if in.MinWeight != nil {
			minW = *in.MinWeight
		}
		if in.Coverage != nil {
			coverage = *in.Coverage
		}
		perBone := in.PerBone
		if perBone == 0 {
			perBone = 1
		}
		switch {
		case margin < 0 || margin > 1:
			return nil, fmt.Errorf("margin must be 0..1 m, got %g", margin)
		case minW <= 0 || minW > 1:
			return nil, fmt.Errorf("min_weight must be in (0, 1], got %g", minW)
		case coverage < 0.5 || coverage > 1:
			return nil, fmt.Errorf("coverage must be 0.5..1, got %g", coverage)
		case perBone < 1 || perBone > 3:
			return nil, fmt.Errorf("per_bone must be 1..3, got %d", perBone)
		}
		arm := bridge.Obj(in.Armature)

		steps := []bridge.Step{bridge.Get(arm, "type")}
		for _, m := range meshes {
			steps = append(steps, bridge.Get(bridge.Obj(m), "type"))
		}
		res, err := s.batch(ctx, req, "", steps...)
		if err != nil {
			return nil, err
		}
		if t, _ := decode[struct{ Type string }](res[0]); t.Type != "ARMATURE" {
			return nil, fmt.Errorf("%q is a %s, not an armature", in.Armature, t.Type)
		}
		for i, m := range meshes {
			if t, _ := decode[struct{ Type string }](res[1+i]); t.Type != "MESH" {
				return nil, fmt.Errorf("%q is a %s, not a mesh", m, t.Type)
			}
		}

		// Bones, parenting, groups and weights, then the rest-pose
		// vertices: the armature is put at rest for the read and back.
		steps = []bridge.Step{bridge.List(arm+".data.bones", "name"), bridge.Get(arm+".data", "pose_position")}
		for _, m := range meshes {
			o := bridge.Obj(m)
			steps = append(steps, bridge.Get(o, "parent", "parent_type", "parent_bone"),
				bridge.List(o+".vertex_groups", "name", "index"),
				bridge.Nested(o+".data.vertices", "groups", []string{"group", "weight"}, "group"))
		}
		if res, err = s.batch(ctx, req, "", steps...); err != nil {
			return nil, err
		}
		boneList, err := decode[[]struct{ Name string }](res[0])
		if err != nil {
			return nil, err
		}
		boneIdx := map[string]int{}
		for i, b := range boneList {
			boneIdx[b.Name] = i
		}
		pose, err := decode[struct {
			PosePosition string `json:"pose_position"`
		}](res[1])
		if err != nil {
			return nil, err
		}
		want := make([]bool, len(boneList))
		for _, b := range dedupe(in.Bones) {
			i, ok := boneIdx[b]
			if !ok {
				return nil, fmt.Errorf("armature %q has no bone %q", in.Armature, b)
			}
			want[i] = true
		}
		type meshInfo struct {
			rigidBone int // bone index for a bone-parented mesh, else -1
			groupBone map[int]int
			nested    bridge.NestedResult
		}
		infos := make([]meshInfo, len(meshes))
		for i, m := range meshes {
			par, err := decode[struct {
				Parent     *struct{ Name string } `json:"parent"`
				ParentType string                 `json:"parent_type"`
				ParentBone string                 `json:"parent_bone"`
			}](res[2+3*i])
			if err != nil {
				return nil, err
			}
			info := meshInfo{rigidBone: -1, groupBone: map[int]int{}}
			if par.ParentType == "BONE" && par.Parent != nil && par.Parent.Name == in.Armature {
				bi, ok := boneIdx[par.ParentBone]
				if !ok {
					return nil, fmt.Errorf("%q is parented to bone %q, which %q does not have", m, par.ParentBone, in.Armature)
				}
				info.rigidBone = bi
			} else {
				vgs, err := decode[[]struct {
					Name  string
					Index int
				}](res[3+3*i])
				if err != nil {
					return nil, err
				}
				for _, g := range vgs {
					if bi, ok := boneIdx[g.Name]; ok {
						info.groupBone[g.Index] = bi
					}
				}
				if len(info.groupBone) == 0 {
					return nil, fmt.Errorf("%q has no vertex group named after a bone of %q and is not bone-parented to it: skin it first (blender_auto_skin)", m, in.Armature)
				}
				if info.nested, err = bridge.DecodeNested(res[4+3*i]); err != nil {
					return nil, err
				}
			}
			infos[i] = info
		}

		dg := "bpy.context.evaluated_depsgraph_get()"
		steps = []bridge.Step{bridge.Set(arm+".data", map[string]any{"pose_position": "REST"}),
			bridge.Call("bpy.context.view_layer.update"),
			bridge.Get(arm, "matrix_world").Depth(3),
			bridge.Array(arm+".data.bones", "head_local", 3, "float"),
			bridge.Array(arm+".data.bones", "tail_local", 3, "float")}
		for _, m := range meshes {
			o := bridge.Obj(m)
			steps = append(steps, bridge.Get(o, "matrix_world").Depth(3),
				bridge.Array(o+".data.vertices", "co", 3, "float"),
				bridge.Array(o+".evaluated_get("+dg+").data.vertices", "co", 3, "float"))
		}
		steps = append(steps, bridge.Set(arm+".data", map[string]any{"pose_position": or(pose.PosePosition, "POSE")}),
			bridge.Call("bpy.context.view_layer.update"))
		if res, err = s.batch(ctx, req, "", steps...); err != nil {
			return nil, err
		}
		type mw struct {
			MW [][]float64 `json:"matrix_world"`
		}
		am, err := decode[mw](res[2])
		if err != nil {
			return nil, err
		}
		armMW := rowsToMat4(am.MW)
		heads, err := decodeFloats(res[3])
		if err != nil {
			return nil, err
		}
		tails, err := decodeFloats(res[4])
		if err != nil {
			return nil, err
		}
		head := make([][3]float64, len(boneList))
		tail := make([][3]float64, len(boneList))
		for b := range boneList {
			if 3*b+2 < len(heads) && 3*b+2 < len(tails) {
				head[b] = transformPoint(armMW, [3]float64{float64(heads[3*b]), float64(heads[3*b+1]), float64(heads[3*b+2])})
				tail[b] = transformPoint(armMW, [3]float64{float64(tails[3*b]), float64(tails[3*b+1]), float64(tails[3*b+2])})
			}
		}

		// groups[bone][segment] are the rest-pose world points.
		groups := make([][][][3]float64, len(boneList))
		for b := range groups {
			groups[b] = make([][][3]float64, perBone)
		}
		var warnings []string
		for i, m := range meshes {
			w, err := decode[mw](res[5+3*i])
			if err != nil {
				return nil, err
			}
			mat := rowsToMat4(w.MW)
			orig, err := decodeFloats(res[6+3*i])
			if err != nil {
				return nil, err
			}
			co, err := decodeFloats(res[7+3*i])
			if err != nil || len(co) != len(orig) {
				// modifiers changed the vertex count: the weights are
				// per original vertex, so fit the undeformed mesh.
				co = orig
				warnings = append(warnings, fmt.Sprintf("%q: its modifiers change the vertex count, so its undeformed mesh (without modifiers or shape keys) was fitted", m))
			}
			nv := len(co) / 3
			verts := make([]fitBodyVertex, nv)
			for v := range verts {
				verts[v].p = transformPoint(mat, [3]float64{float64(co[3*v]), float64(co[3*v+1]), float64(co[3*v+2])})
			}
			info := infos[i]
			if info.rigidBone >= 0 {
				for v := range verts {
					verts[v].bones = []int{info.rigidBone}
				}
			} else {
				nr := info.nested
				gs, ws := nr.Ints["group"], nr.Floats["weight"]
				best := make([]float64, nv)
				for e, p := range nr.Parent {
					if int(p) >= nv || e >= len(gs) || e >= len(ws) {
						continue
					}
					bi, ok := info.groupBone[int(gs[e])]
					wt := float64(ws[e])
					if !ok || wt <= 0 {
						continue
					}
					switch {
					case in.MaxWeightOnly && wt > best[p]:
						best[p], verts[p].bones = wt, []int{bi}
					case !in.MaxWeightOnly && wt >= minW-1e-6:
						verts[p].bones = append(verts[p].bones, bi)
					}
				}
			}
			for _, v := range verts {
				for _, b := range v.bones {
					if len(in.Bones) == 0 || want[b] {
						k := fitSegment(v.p, head[b], tail[b], perBone)
						groups[b][k] = append(groups[b][k], v.p)
					}
				}
			}
		}

		colliders := []fitColliderOut{}
		hairCol := []hairColliderOut{}
		fits := []fitReport{}
		for b, segs := range groups {
			total := 0
			for _, pts := range segs {
				total += len(pts)
			}
			if total == 0 {
				if want[b] {
					warnings = append(warnings, fmt.Sprintf("bone %q has no vertices at this weight threshold: no collider", boneList[b].Name))
				}
				continue
			}
			for k, pts := range segs {
				if len(pts) == 0 {
					continue
				}
				c, r, _ := fitEllipsoid(pts, coverage)
				for a := range 3 {
					c[a], r[a] = round6(c[a]), round6(r[a]+margin)
				}
				n := 0
				for _, p := range pts {
					v := 0.0
					for a := range 3 {
						d := (p[a] - c[a]) / r[a]
						v += d * d
					}
					if v <= 1 {
						n++
					}
				}
				colliders = append(colliders, fitColliderOut{Bone: boneList[b].Name, Center: c, Radii: r})
				hairCol = append(hairCol, hairColliderOut{Center: c, Radii: r})
				fits = append(fits, fitReport{Bone: boneList[b].Name, Segment: k, Vertices: len(pts),
					Inside: math.Round(1e4*float64(n)/float64(len(pts))) / 1e4})
			}
		}
		if len(colliders) == 0 {
			return nil, fmt.Errorf("no vertices of %v belong to the bones asked for: check the vertex groups and min_weight", meshes)
		}
		out := map[string]any{"colliders": colliders, "hair_colliders": hairCol, "fits": fits,
			"margin": margin, "coverage": coverage}
		if len(warnings) > 0 {
			out["warnings"] = slices.Compact(warnings)
		}
		return out, nil
	})
}
