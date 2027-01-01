package server

import (
	"context"
	"fmt"
	"slices"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/meshcheck"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type intersectIn struct {
	Objects    []string `json:"objects" jsonschema:"the moving meshes to test, e.g. the hair"`
	Against    []string `json:"against" jsonschema:"the closed meshes they must stay outside, e.g. the shirt and the body"`
	FrameStart *int     `json:"frame_start,omitempty" jsonschema:"first frame (default: the current frame)"`
	FrameEnd   *int     `json:"frame_end,omitempty" jsonschema:"last frame (default: frame_start)"`
	Step       int      `json:"step,omitempty" jsonschema:"frame step (default 1)"`
	Tolerance  *float64 `json:"tolerance,omitempty" jsonschema:"metres: penetration up to this deep is ignored (default 0.001)"`
	Sample     int      `json:"sample,omitempty" jsonschema:"test every Nth vertex of objects (default 1: all); 10 makes a 300k-vertex groom cheap"`
}

const maxIntersectFrames = 5000

type penetration struct {
	Object  string     `json:"object"`
	Vertex  int        `json:"vertex"`
	Against string     `json:"against"`
	At      [3]float64 `json:"location"`
	Depth   float64    `json:"depth"`
}

type intersectFrame struct {
	Frame       int          `json:"frame"`
	Penetrating int          `json:"penetrating"`
	MaxDepth    float64      `json:"max_depth"`
	Deepest     *penetration `json:"deepest,omitempty"`
}

type intersectAgainst struct {
	Name        string  `json:"name"`
	Triangles   int     `json:"triangles"`
	Closed      bool    `json:"closed"`
	Penetrating int     `json:"penetrating"`
	Frames      int     `json:"frames_hit"`
	MaxDepth    float64 `json:"max_depth"`
	MaxFrame    *int    `json:"max_depth_frame,omitempty"`
}

func (s *Server) registerIntersections() {
	add(s, &mcp.Tool{
		Name: "blender_check_intersections",
		Description: "Read-only: report where moving meshes go inside others over an animation (hair through the shoulders, " +
			"a sleeve through the torso) instead of eyeballing frames. Each frame uses the evaluated meshes (armature, " +
			"shape keys, modifiers) in world space: every `sample`-th vertex of `objects` is tested against each of " +
			"`against`, and counts when it is more than `tolerance` inside. Returns per frame the penetrating vertex " +
			"count and max depth, the worst frames with their deepest vertex, and per `against` mesh how much it was " +
			"penetrated, most first. A closed `against` mesh is exact. An open or non-manifold one (eye sockets, a neck " +
			"opening, a shirt) gets a warning and is tested by ray parity: a vertex counts only when at least 4 of 5 rays " +
			"from it cross the surface an odd number of times, so a vertex in a hole, in an eye socket or outside the " +
			"mesh's box is not inside, whichever way the faces point. The frame is put back.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in intersectIn) (any, error) {
		return s.checkIntersections(ctx, req, in)
	})
}

func (s *Server) checkIntersections(ctx context.Context, req *mcp.CallToolRequest, in intersectIn) (any, error) {
	if len(in.Objects) == 0 || len(in.Against) == 0 {
		return nil, fmt.Errorf("objects and against are both required")
	}
	if in.Step < 0 || in.Sample < 0 {
		return nil, fmt.Errorf("step and sample must be positive")
	}
	step, sample, tol := max(in.Step, 1), max(in.Sample, 1), 0.001
	if in.Tolerance != nil {
		if *in.Tolerance < 0 {
			return nil, fmt.Errorf("tolerance must not be negative")
		}
		tol = *in.Tolerance
	}
	var names []string
	for _, n := range append(slices.Clone(in.Objects), in.Against...) {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	steps := []bridge.Step{bridge.Get(scenePath, "frame_current")}
	for _, n := range names {
		steps = append(steps, bridge.Get(bridge.Obj(n), "type"))
	}
	res, err := s.batch(ctx, req, "", steps...)
	if err != nil {
		return nil, err
	}
	cur, err := decode[struct {
		Frame int `json:"frame_current"`
	}](res[0])
	if err != nil {
		return nil, err
	}
	for i, n := range names {
		o, err := decode[struct {
			Type string `json:"type"`
		}](res[1+i])
		if err != nil {
			return nil, err
		}
		if o.Type != "MESH" {
			return nil, fmt.Errorf("%q is a %s, not a mesh", n, o.Type)
		}
	}
	start := cur.Frame
	if in.FrameStart != nil {
		start = *in.FrameStart
	}
	end := start
	if in.FrameEnd != nil {
		end = *in.FrameEnd
	}
	if end < start {
		return nil, fmt.Errorf("frame_end %d is before frame_start %d", end, start)
	}
	if n := (end-start)/step + 1; n > maxIntersectFrames {
		return nil, fmt.Errorf("%d frames is more than %d: raise step", n, maxIntersectFrames)
	}

	defer func() {
		_, _ = s.batch(context.WithoutCancel(ctx), req, "", bridge.Call(scenePath+".frame_set", cur.Frame))
	}()

	topo := make(map[string]*meshcheck.Topology, len(in.Against))
	stats := make([]intersectAgainst, len(in.Against))
	for i, n := range in.Against {
		stats[i].Name = n
	}
	var frames []intersectFrame
	var warnings []string
	tested := 0
	total := float64((end-start)/step + 1)
	for f := start; f <= end; f += step {
		s.progress(ctx, req, float64(len(frames)), total, fmt.Sprintf("frame %d", f))
		steps := []bridge.Step{bridge.Call(scenePath+".frame_set", f)}
		for _, n := range names {
			me := bridge.Obj(n) + ".evaluated_get(bpy.context.evaluated_depsgraph_get()).data"
			steps = append(steps, bridge.Get(bridge.Obj(n), "matrix_world").Depth(3), bridge.Array(me+".vertices", "co", 3, "float"))
		}
		res, err := s.batch(ctx, req, "", steps...)
		if err != nil {
			return nil, err
		}
		mws := make(map[string][4][4]float64, len(names))
		cos := make(map[string][]float32, len(names))
		for i, n := range names {
			mw, err := decode[struct {
				MW [][]float64 `json:"matrix_world"`
			}](res[1+2*i])
			if err != nil {
				return nil, err
			}
			var m [4][4]float64
			for r := 0; r < 4 && r < len(mw.MW); r++ {
				copy(m[r][:], mw.MW[r])
			}
			mws[n] = m
			if cos[n], err = decodeFloats(res[2+2*i]); err != nil {
				return nil, err
			}
		}
		solids := make([]*meshcheck.Solid, len(in.Against))
		for i, n := range in.Against {
			nv := len(cos[n]) / 3
			if t := topo[n]; t == nil || t.NVerts != nv {
				// First frame, or a modifier changed the vertex count.
				res, err := s.batch(ctx, req, "", bridge.Array(bridge.Obj(n)+".evaluated_get(bpy.context.evaluated_depsgraph_get()).data.loop_triangles", "vertices", 3, "int"))
				if err != nil {
					return nil, err
				}
				tris, err := decodeInts(res[0])
				if err != nil {
					return nil, err
				}
				t, err := meshcheck.NewTopology(tris, nv)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", n, err)
				}
				if topo[n] == nil {
					warnings = append(warnings, topologyWarnings(n, t)...)
				}
				topo[n] = t
				stats[i].Triangles, stats[i].Closed = t.Triangles(), t.Closed()
			}
			if solids[i], err = topo[n].Solid(cos[n], mws[n]); err != nil {
				return nil, fmt.Errorf("%s: %w", n, err)
			}
		}

		fr := intersectFrame{Frame: f}
		hit := make([]bool, len(in.Against))
		tested = 0
		for _, o := range in.Objects {
			pts := meshcheck.World(cos[o], mws[o], sample)
			tested += len(pts)
			worst := make([]float64, len(pts))
			worstAt := make([]int, len(pts))
			depth := make([]float64, len(pts))
			for ai, a := range in.Against {
				if a == o {
					continue
				}
				solids[ai].Depths(pts, depth)
				for vi, d := range depth {
					if d <= tol {
						continue
					}
					stats[ai].Penetrating++
					hit[ai] = true
					if d > stats[ai].MaxDepth {
						stats[ai].MaxDepth, stats[ai].MaxFrame = round6(d), &fr.Frame
					}
					if d > worst[vi] {
						worst[vi], worstAt[vi] = d, ai
					}
				}
			}
			for vi, d := range worst {
				if d == 0 {
					continue
				}
				fr.Penetrating++
				if d > fr.MaxDepth {
					p := pts[vi]
					fr.MaxDepth = d
					fr.Deepest = &penetration{Object: o, Vertex: vi * sample, Against: in.Against[worstAt[vi]],
						At: [3]float64{round6(p[0]), round6(p[1]), round6(p[2])}, Depth: round6(d)}
				}
			}
		}
		fr.MaxDepth = round6(fr.MaxDepth)
		for ai := range hit {
			if hit[ai] {
				stats[ai].Frames++
			}
		}
		frames = append(frames, fr)
	}

	worst := slices.Clone(frames)
	worst = slices.DeleteFunc(worst, func(f intersectFrame) bool { return f.Penetrating == 0 })
	slices.SortStableFunc(worst, func(a, b intersectFrame) int {
		if a.MaxDepth != b.MaxDepth {
			if a.MaxDepth > b.MaxDepth {
				return -1
			}
			return 1
		}
		return b.Penetrating - a.Penetrating
	})
	worst = worst[:min(len(worst), 5)]
	list := make([]intersectFrame, len(frames))
	for i, f := range frames {
		list[i] = intersectFrame{Frame: f.Frame, Penetrating: f.Penetrating, MaxDepth: f.MaxDepth}
	}
	slices.SortStableFunc(stats, func(a, b intersectAgainst) int { return b.Penetrating - a.Penetrating })
	out := map[string]any{
		"frame_range":     [3]int{start, end, step},
		"tolerance":       tol,
		"sample":          sample,
		"vertices_tested": tested,
		"clean":           len(worst) == 0,
		"frames":          list,
		"worst_frames":    worst,
		"against":         stats,
	}
	if len(stats) > 0 && stats[0].Penetrating > 0 {
		out["most_penetrated"] = stats[0].Name
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	return out, nil
}

func topologyWarnings(name string, t *meshcheck.Topology) []string {
	var w []string
	if t.Triangles() == 0 {
		w = append(w, fmt.Sprintf("%s has no faces: nothing can be inside it", name))
	} else if t.Open > 0 {
		w = append(w, fmt.Sprintf("%s is not closed (%d open edges): it has no true inside, so a vertex counts only when "+
			"at least 4 of 5 rays from it cross the surface an odd number of times; a vertex in or just under a hole may be "+
			"missed: fill or merge the holes for an exact test", name, t.Open))
	}
	if t.NonManif > 0 {
		w = append(w, fmt.Sprintf("%s has %d edges shared by three or more faces: it is tested by ray parity, not by its face normals, and "+
			"results right at those edges may be wrong", name, t.NonManif))
	}
	return w
}
