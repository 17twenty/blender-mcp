package server

import (
	"context"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
	"github.com/17twenty/blender-mcp/internal/meshcheck"
)

type measureIn struct {
	Objects   []string  `json:"objects,omitempty" jsonschema:"mesh objects to measure together; default every mesh that renders"`
	Heights   []float64 `json:"heights,omitempty" jsonschema:"world Z levels to cut: each returns the X (from/to, as blender_reference_image's edges) and Y extent of the cut"`
	PerObject bool      `json:"per_object,omitempty" jsonschema:"also return each object's bounds and cuts"`
	Base      bool      `json:"base,omitempty" jsonschema:"measure the base mesh, ignoring modifiers (default: as rendered, after modifiers)"`
}

type measureCut struct {
	Z     float64 `json:"z"`
	From  float64 `json:"from"`
	To    float64 `json:"to"`
	Width float64 `json:"width"`
	YFrom float64 `json:"y_from"`
	YTo   float64 `json:"y_to"`
	Depth float64 `json:"depth"`
	Hits  int     `json:"hits"`
}

type measureBounds struct {
	Min    [3]float64   `json:"min"`
	Max    [3]float64   `json:"max"`
	Size   [3]float64   `json:"size"`
	Height float64      `json:"height"`
	Cuts   []measureCut `json:"cuts,omitempty"`
}

type measureObject struct {
	Name     string `json:"name"`
	Vertices int    `json:"vertices"`
	measureBounds
}

type measureOut struct {
	measureBounds
	Objects []measureObject `json:"objects,omitempty"`
	Missed  []float64       `json:"missed_heights,omitempty"`
}

func toBounds(b meshcheck.Box, secs []meshcheck.Section) measureBounds {
	var out measureBounds
	for i := range 3 {
		out.Min[i], out.Max[i] = round4(b.Min[i]), round4(b.Max[i])
		out.Size[i] = round4(b.Max[i] - b.Min[i])
	}
	out.Height = out.Size[2]
	for _, s := range secs {
		if s.Hits == 0 {
			continue
		}
		out.Cuts = append(out.Cuts, measureCut{
			Z: s.Z, From: round4(s.Box.Min[0]), To: round4(s.Box.Max[0]), Width: round4(s.Box.Max[0] - s.Box.Min[0]),
			YFrom: round4(s.Box.Min[1]), YTo: round4(s.Box.Max[1]), Depth: round4(s.Box.Max[1] - s.Box.Min[1]), Hits: s.Hits,
		})
	}
	return out
}

func (s *Server) registerMeasure() {
	add(s, &mcp.Tool{
		Name: "blender_measure",
		Description: "Measure meshes in world space as they render (after modifiers): combined bounds and height, " +
			"and the width/depth where horizontal planes cut them. Use it to check a model's height and proportions, " +
			"or to compare against blender_reference_image's edges at the same heights.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in measureIn) (any, error) {
		names := in.Objects
		if len(names) == 0 {
			res, err := s.batch(ctx, req, "", bridge.List(scenePath+".objects", "name", "type", "hide_render"))
			if err != nil {
				return nil, err
			}
			all, err := decode[[]struct {
				Name       string `json:"name"`
				Type       string `json:"type"`
				HideRender bool   `json:"hide_render"`
			}](res[0])
			if err != nil {
				return nil, err
			}
			for _, o := range all {
				if o.Type == "MESH" && !o.HideRender {
					names = append(names, o.Name)
				}
			}
			if len(names) == 0 {
				return nil, fmt.Errorf("no rendered mesh objects in the scene")
			}
		}
		total := meshcheck.EmptyBox()
		cuts := make([]meshcheck.Section, len(in.Heights))
		for k, z := range in.Heights {
			cuts[k] = meshcheck.Section{Z: z, Box: meshcheck.EmptyBox()}
		}
		var out measureOut
		for _, name := range names {
			obj := bridge.Obj(name)
			res, err := s.batch(ctx, req, "", bridge.Get(obj, "type", "matrix_world").Depth(3))
			if err != nil {
				return nil, err
			}
			info, err := decode[struct {
				Type string      `json:"type"`
				MW   [][]float64 `json:"matrix_world"`
			}](res[0])
			if err != nil {
				return nil, err
			}
			if info.Type != "MESH" {
				return nil, fmt.Errorf("%q is a %s, not a mesh", name, info.Type)
			}
			var mw [4][4]float64
			for i := 0; i < 4 && i < len(info.MW); i++ {
				copy(mw[i][:], info.MW[i])
			}
			me := obj + ".evaluated_get(bpy.context.evaluated_depsgraph_get()).data"
			if in.Base {
				me = obj + ".data"
			}
			res, err = s.batch(ctx, req, "",
				bridge.Array(me+".vertices", "co", 3, "float"),
				bridge.Array(me+".edges", "vertices", 2, "int"))
			if err != nil {
				return nil, err
			}
			co, err := decodeFloats(res[0])
			if err != nil {
				return nil, err
			}
			edges, err := decodeInts(res[1])
			if err != nil {
				return nil, err
			}
			box, secs := meshcheck.Measure(co, edges, mw, in.Heights)
			if box.Empty() {
				continue
			}
			total.Union(box)
			for k := range secs {
				cuts[k].Hits += secs[k].Hits
				cuts[k].Box.Union(secs[k].Box)
			}
			if in.PerObject {
				out.Objects = append(out.Objects, measureObject{Name: name, Vertices: len(co) / 3, measureBounds: toBounds(box, secs)})
			}
		}
		if total.Empty() {
			return nil, fmt.Errorf("the objects have no vertices")
		}
		out.measureBounds = toBounds(total, cuts)
		for _, c := range cuts {
			if c.Hits == 0 {
				out.Missed = append(out.Missed, c.Z)
			}
		}
		slices.Sort(out.Missed)
		return out, nil
	})
}

func decodeFloats(raw []byte) ([]float32, error) {
	p, err := decode[bridge.PackedArray](raw)
	if err != nil {
		return nil, err
	}
	return p.Floats()
}

func decodeInts(raw []byte) ([]int32, error) {
	p, err := decode[bridge.PackedArray](raw)
	if err != nil {
		return nil, err
	}
	return p.Ints()
}
