package server

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type aim struct {
	LookAt       []float64 `json:"look_at,omitempty" jsonschema:"point it at [x, y, z]"`
	LookAtObject string    `json:"look_at_object,omitempty" jsonschema:"point it at this object's origin"`
}

type createCameraIn struct {
	Name      string    `json:"name,omitempty"`
	Location  []float64 `json:"location,omitempty"`
	Rotation  []float64 `json:"rotation,omitempty" jsonschema:"[x, y, z] in degrees, if not aiming with look_at"`
	Lens      float64   `json:"lens,omitempty" jsonschema:"focal length in mm (default 50; 24-35 wide, 85+ portrait)"`
	Ortho     float64   `json:"ortho_scale,omitempty" jsonschema:"make it orthographic with this view width"`
	SetActive *bool     `json:"set_active,omitempty" jsonschema:"make it the scene camera (default true)"`
	aim
}

type createLightIn struct {
	Name     string    `json:"name,omitempty"`
	Type     string    `json:"type,omitempty" jsonschema:"POINT (default), SUN, SPOT or AREA"`
	Location []float64 `json:"location,omitempty"`
	Rotation []float64 `json:"rotation,omitempty" jsonschema:"[x, y, z] in degrees, if not aiming with look_at"`
	Energy   float64   `json:"energy,omitempty" jsonschema:"watts for point/spot/area (try 500-1000 at a few metres), irradiance for SUN (try 3-5)"`
	Color    []float64 `json:"color,omitempty" jsonschema:"[r, g, b] 0-1"`
	Size     float64   `json:"size,omitempty" jsonschema:"area light size or point/spot radius: bigger is softer"`
	SpotSize float64   `json:"spot_size,omitempty" jsonschema:"spot cone angle in degrees"`
	aim
}

type lookAtIn struct {
	Object string `json:"object"`
	aim
}

type worldIn struct {
	Color    []float64 `json:"color,omitempty" jsonschema:"background colour [r, g, b] 0-1"`
	Strength *float64  `json:"strength,omitempty" jsonschema:"how much light the background gives"`
	HDRI     string    `json:"hdri,omitempty" jsonschema:"path to an .hdr/.exr environment map, for realistic lighting and reflections"`
}

// aimRotation resolves an aim to an XYZ Euler, or nil if there is none.
func (s *Server) aimRotation(ctx context.Context, req *mcp.CallToolRequest, from []float64, a aim) ([]float64, error) {
	var target vec3
	switch {
	case a.LookAtObject != "":
		res, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(a.LookAtObject)).Props(map[string]string{"at": "matrix_world.translation"}))
		if err != nil {
			return nil, err
		}
		got, err := decode[struct {
			At []float64 `json:"at"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		if target, err = toVec3(got.At, a.LookAtObject); err != nil {
			return nil, err
		}
	case a.LookAt != nil:
		var err error
		if target, err = toVec3(a.LookAt, "look_at"); err != nil {
			return nil, err
		}
	default:
		return nil, nil
	}
	f, err := toVec3(from, "location")
	if err != nil {
		return nil, err
	}
	r, err := lookAtEuler(f, target)
	if err != nil {
		return nil, err
	}
	return r[:], nil
}

// placeNew creates an object for data (a camera or light datablock built by
// steps[0]), links it into the active collection and sets its transform.
func placeNew(name string, dataSteps []bridge.Step, location, rotation []float64) []bridge.Step {
	n := len(dataSteps)
	obj := fmt.Sprintf("$%d", n)
	steps := append(dataSteps,
		bridge.Call("bpy.data.objects.new", name, bridge.Ref("$0")),
		bridge.Call("bpy.context.collection.objects.link", bridge.Ref(obj)),
	)
	vals := map[string]any{}
	if location != nil {
		vals["location"] = location
	}
	steps = append(steps, bridge.Set(obj, vals))
	if rotation != nil {
		steps = append(steps, setRotation(obj, rotation)...)
	}
	return append(steps, bridge.Get(obj, "name"))
}

func (s *Server) registerCameraLight() {
	add(s, &mcp.Tool{
		Name:        "blender_create_camera",
		Description: "Add a camera, optionally aimed at a point or object, and make it the scene camera.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in createCameraIn) (any, error) {
		name := or(in.Name, "Camera")
		loc := in.Location
		if loc == nil {
			loc = []float64{0, -10, 2}
		}
		rot, err := s.aimRotation(ctx, req, loc, in.aim)
		if err != nil {
			return nil, err
		}
		if rot == nil && in.Rotation != nil {
			rot = deg(in.Rotation)
		}
		data := map[string]any{}
		if in.Lens > 0 {
			data["lens"] = in.Lens
		}
		if in.Ortho > 0 {
			data["type"] = "ORTHO"
			data["ortho_scale"] = in.Ortho
		}
		steps := placeNew(name, []bridge.Step{bridge.Call("bpy.data.cameras.new", name), bridge.Set("$0", data)}, loc, rot)
		nameAt := len(steps) - 1
		if in.SetActive == nil || *in.SetActive {
			steps = append(steps, bridge.Set(scenePath, map[string]any{"camera": bridge.Ref("$2")}))
		}
		res, err := s.batch(ctx, req, "create camera", steps...)
		if err != nil {
			return nil, err
		}
		got, err := nameOf(res[nameAt])
		if err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, got)
	})

	add(s, &mcp.Tool{
		Name:        "blender_create_light",
		Description: "Add a point, sun, spot or area light, optionally aimed at a point or object.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in createLightIn) (any, error) {
		typ := strings.ToUpper(or(in.Type, "POINT"))
		name := or(in.Name, titleCase(typ))
		loc := in.Location
		if loc == nil {
			loc = []float64{4, -4, 6}
		}
		rot, err := s.aimRotation(ctx, req, loc, in.aim)
		if err != nil {
			return nil, err
		}
		if rot == nil && in.Rotation != nil {
			rot = deg(in.Rotation)
		}
		data := map[string]any{}
		if in.Energy > 0 {
			data["energy"] = in.Energy
		}
		if in.Color != nil {
			data["color"] = in.Color
		}
		if in.Size > 0 {
			if typ == "AREA" {
				data["size"] = in.Size
			} else {
				data["shadow_soft_size"] = in.Size
			}
		}
		if in.SpotSize > 0 {
			data["spot_size"] = in.SpotSize * math.Pi / 180
		}
		steps := placeNew(name, []bridge.Step{bridge.Call("bpy.data.lights.new", name, typ), bridge.Set("$0", data)}, loc, rot)
		res, err := s.batch(ctx, req, "create light", steps...)
		if err != nil {
			return nil, err
		}
		got, err := nameOf(res[len(res)-1])
		if err != nil {
			return nil, err
		}
		return s.objectInfo(ctx, req, got)
	})

	add(s, &mcp.Tool{
		Name:        "blender_look_at",
		Description: "Rotate an object (usually a camera or light) to point at a location or another object.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in lookAtIn) (any, error) {
		res, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(in.Object)).Props(map[string]string{"at": "matrix_world.translation"}))
		if err != nil {
			return nil, err
		}
		got, err := decode[struct {
			At []float64 `json:"at"`
		}](res[0])
		if err != nil {
			return nil, err
		}
		rot, err := s.aimRotation(ctx, req, got.At, in.aim)
		if err != nil {
			return nil, err
		}
		if rot == nil {
			return nil, fmt.Errorf("give look_at or look_at_object")
		}
		res, err = s.batch(ctx, req, "look at",
			append(setRotation(bridge.Obj(in.Object), rot),
				bridge.Get(bridge.Obj(in.Object)).Props(transformProps))...)
		if err != nil {
			return nil, err
		}
		return decode[map[string]any](res[len(res)-1])
	})

	add(s, &mcp.Tool{
		Name:        "blender_set_world",
		Description: "Set the background: a flat colour and strength, or an HDRI environment map that lights the scene.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in worldIn) (any, error) {
		check := bridge.Get(scenePath).Props(map[string]string{
			"has_world":      "=_o.world is not None",
			"has_background": "=_o.world is not None and _o.world.node_tree is not None and 'Background' in _o.world.node_tree.nodes",
		})
		type state struct {
			HasWorld      bool `json:"has_world"`
			HasBackground bool `json:"has_background"`
		}
		res, err := s.batch(ctx, req, "", check)
		if err != nil {
			return nil, err
		}
		got, err := decode[state](res[0])
		if err != nil {
			return nil, err
		}
		if !got.HasWorld {
			// The empty startup file has no world at all.
			if res, err = s.batch(ctx, req, "create world",
				bridge.Call("bpy.data.worlds.new", "World"),
				bridge.Set(scenePath, map[string]any{"world": bridge.Ref("$0")}),
				check); err != nil {
				return nil, err
			}
			if got, err = decode[state](res[2]); err != nil {
				return nil, err
			}
		}
		if !got.HasBackground {
			return nil, fmt.Errorf("the world has no Background node; edit it with blender_add_node (world: true)")
		}
		var steps []bridge.Step
		tree := "bpy.context.scene.world.node_tree"
		bg := tree + `.nodes["Background"]`
		vals := map[string]any{}
		if in.Color != nil {
			c, err := rgba(in.Color)
			if err != nil {
				return nil, err
			}
			vals[`inputs["Color"].default_value`] = c
		}
		if in.Strength != nil {
			vals[`inputs["Strength"].default_value`] = *in.Strength
		}
		steps = append(steps, bridge.Set(bg, vals))
		if in.HDRI != "" {
			n := len(steps)
			steps = append(steps,
				bridge.Call(tree+".nodes.new", "ShaderNodeTexEnvironment"),
				bridge.Set(fmt.Sprintf("$%d", n), map[string]any{
					"image":    bridge.Ref("bpy.data.images.load(" + bridge.Py(absPath(in.HDRI)) + ", check_existing=True)"),
					"location": []float64{-300, 300},
				}),
				bridge.Call(tree+".links.new", bridge.Ref(fmt.Sprintf(`$%d.outputs["Color"]`, n)), bridge.Ref(bg+`.inputs["Color"]`)),
			)
		}
		_, err = s.batch(ctx, req, "set world", steps...)
		return map[string]any{"color": in.Color, "strength": in.Strength, "hdri": in.HDRI}, err
	})
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
