package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

type createLightProbeIn struct {
	Name      string    `json:"name,omitempty"`
	Type      string    `json:"type,omitempty" jsonschema:"SPHERE (default: reflections and EEVEE refraction through glass), PLANE (planar reflections: mirrors, water) or VOLUME (irradiance grid: baked indirect light)"`
	Location  []float64 `json:"location,omitempty" jsonschema:"[x, y, z]; not with inside"`
	Rotation  []float64 `json:"rotation,omitempty" jsonschema:"[x, y, z] in degrees (a PLANE probe reflects along its local +Z)"`
	Radius    float64   `json:"radius,omitempty" jsonschema:"SPHERE: influence radius in metres (Blender default 2.5)"`
	Size      []float64 `json:"size,omitempty" jsonschema:"PLANE/VOLUME: object scale, i.e. half-extents in metres; one value or [x, y, z]"`
	ClipStart float64   `json:"clip_start,omitempty" jsonschema:"SPHERE/VOLUME capture near clip in metres (Blender default 0.8: anything nearer the probe is not captured)"`
	ClipEnd   float64   `json:"clip_end,omitempty" jsonschema:"capture far clip in metres"`
	Inside    string    `json:"inside,omitempty" jsonschema:"SPHERE only: a glass object (a cornea, a bottle) to place the probe inside, so EEVEE refraction shows what is behind the glass without scene ray tracing. The probe goes between the object's front surface and the first other surface behind it, seen from camera (default: from -Y), with clip_start and radius fitted to the object"`
	Camera    string    `json:"camera,omitempty" jsonschema:"with inside: the camera object whose view the placement is for; default: looking along +Y (from -Y)"`
}

// Blender's defaults for a new light probe (bpy.data.lightprobes.new, 5.3).
const probeDefaultClipStart = 0.8

// probeFit is where a probe inside a glass object goes, from two points on
// the view ray through the object's centre: front (where the ray enters
// the glass) and behind (the first other surface after it, or the glass's
// far side when nothing is inside). Measured in EEVEE 5.3: the probe must
// sit in front of what is behind the glass with clip_start less than its
// distance to it, or the capture clips that surface and the refraction
// shows the world. A probe at the centre of a glass sphere over a red ball
// behind it showed the world (the ball was nearer than the 0.8 m default
// clip_start); half-way from the front surface to the ball, with
// clip_start a tenth of that gap, showed the ball, at 1 m and at cornea
// scale (12 mm glass, iris 3 mm behind the front).
type probeFit struct {
	Location  vec3
	ClipStart float64
	Influence float64
	Gap       float64
}

func fitProbe(front, behind, centre vec3, halfExtent float64) probeFit {
	gap := behind.sub(front).len()
	loc := front.add(behind).scale(0.5)
	return probeFit{
		Location:  loc,
		ClipStart: gap / 10,
		// Reaches every point of the glass, no further than needed:
		// a larger radius lends this capture (the inside of the glass)
		// to nearby surfaces too.
		Influence: loc.sub(centre).len() + halfExtent,
		Gap:       gap,
	}
}

type probeHit struct {
	Loc    vec3
	Object string
}

// rayCast is scene.ray_cast from origin along dir for at most dist, on the
// evaluated scene; nil when nothing is hit.
func (s *Server) rayCast(ctx context.Context, req *mcp.CallToolRequest, origin, dir vec3, dist float64) (*probeHit, error) {
	step := bridge.Call(scenePath+".ray_cast", bridge.Ref("bpy.context.evaluated_depsgraph_get()"), origin[:], dir[:])
	step["kwargs"] = map[string]any{"distance": dist} // keyword-only in 5.x
	res, err := s.batch(ctx, req, "", step)
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	if err := json.Unmarshal(res[0], &out); err != nil || len(out) < 5 {
		return nil, fmt.Errorf("ray_cast returned %s", res[0])
	}
	var hit bool
	if err := json.Unmarshal(out[0], &hit); err != nil || !hit {
		return nil, err
	}
	var loc []float64
	if err := json.Unmarshal(out[1], &loc); err != nil {
		return nil, err
	}
	var obj struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(out[4], &obj)
	v, err := toVec3(loc, "ray_cast location")
	if err != nil {
		return nil, err
	}
	return &probeHit{Loc: v, Object: obj.Name}, nil
}

// probeInside works out fitProbe's inputs by casting the view ray through
// the centre of object's bounding box: through any surfaces in front of it
// (eyelids), into the glass, and on to the next surface of another object.
func (s *Server) probeInside(ctx context.Context, req *mcp.CallToolRequest, object, camera string) (probeFit, map[string]any, error) {
	lo, hi, err := s.worldBounds(ctx, req, []string{object})
	if err != nil {
		return probeFit{}, nil, err
	}
	centre := lo.add(hi).scale(0.5)
	half := hi.sub(lo).scale(0.5)
	halfExtent := math.Max(half[0], math.Max(half[1], half[2]))
	reach := hi.sub(lo).len() / 2
	if reach == 0 {
		return probeFit{}, nil, fmt.Errorf("%s has no extent", object)
	}
	toCam := vec3{0, -1, 0}
	if camera != "" {
		res, err := s.batch(ctx, req, "", bridge.Get(bridge.Obj(camera)).Props(map[string]string{"at": "matrix_world.translation"}))
		if err != nil {
			return probeFit{}, nil, err
		}
		got, err := decode[struct {
			At []float64 `json:"at"`
		}](res[0])
		if err != nil {
			return probeFit{}, nil, err
		}
		at, err := toVec3(got.At, camera)
		if err != nil {
			return probeFit{}, nil, err
		}
		if at.sub(centre).len() == 0 {
			return probeFit{}, nil, fmt.Errorf("camera %s is at the centre of %s", camera, object)
		}
		toCam = at.sub(centre).unit()
	}
	dir := toCam.scale(-1)
	origin := centre.add(toCam.scale(2 * reach))
	end := centre.add(dir.scale(reach))
	eps := math.Max(reach*1e-4, 1e-7)
	var front, back *vec3
	var behind *probeHit
	for i := 0; i < 32; i++ {
		left := end.sub(origin).len()
		if left <= eps || end.sub(origin).scale(1/left).sub(dir).len() > 1e-3 {
			break
		}
		h, err := s.rayCast(ctx, req, origin, dir, left)
		if err != nil {
			return probeFit{}, nil, err
		}
		if h == nil {
			break
		}
		if h.Object == object {
			p := h.Loc
			if front == nil {
				front = &p
			} else {
				back = &p
			}
		} else if front != nil {
			behind = h
			break
		}
		origin = h.Loc.add(dir.scale(eps))
	}
	if front == nil {
		return probeFit{}, nil, fmt.Errorf("the view ray through the centre of %s misses it; place the probe with location instead", object)
	}
	info := map[string]any{"front": front[:], "view_direction": dir[:]}
	var to vec3
	switch {
	case behind != nil:
		to = behind.Loc
		info["behind_object"] = behind.Object
	case back != nil:
		to = *back
		info["behind_object"] = nil
		info["note"] = "nothing inside " + object + " on the view ray; the probe is between its front and back surfaces"
	default:
		to = front.add(dir.scale(halfExtent))
		info["behind_object"] = nil
	}
	info["behind"] = to[:]
	fit := fitProbe(*front, to, centre, halfExtent)
	info["gap"] = fit.Gap
	return fit, info, nil
}

func (s *Server) registerLightProbe() {
	add(s, &mcp.Tool{
		Name: "blender_create_light_probe",
		Description: "Add a light probe: SPHERE (reflection cubemap), PLANE (planar reflection) or VOLUME (irradiance grid). " +
			"In EEVEE, glass (transmission) shows only the world behind it unless scene ray tracing is on or a SPHERE probe is inside the glass: " +
			"pass inside=<glass object> to place and size one there (an eye's cornea over its iris, a bottle), which avoids scene ray tracing's noise on hair and cloth.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in createLightProbeIn) (any, error) {
		typ := strings.ToUpper(or(in.Type, "SPHERE"))
		switch typ {
		case "CUBEMAP":
			typ = "SPHERE"
		case "PLANAR":
			typ = "PLANE"
		case "GRID":
			typ = "VOLUME"
		}
		if typ != "SPHERE" && typ != "PLANE" && typ != "VOLUME" {
			return nil, fmt.Errorf("type %q: use SPHERE, PLANE or VOLUME", in.Type)
		}
		data := map[string]any{}
		if in.ClipStart > 0 {
			data["clip_start"] = in.ClipStart
		}
		if in.ClipEnd > 0 {
			data["clip_end"] = in.ClipEnd
		}
		if in.Radius > 0 {
			if typ != "SPHERE" {
				return nil, fmt.Errorf("radius is the SPHERE influence radius; size a %s probe with size", typ)
			}
			data["influence_distance"] = in.Radius
		}
		loc := in.Location
		var placement map[string]any
		if in.Inside != "" {
			if typ != "SPHERE" {
				return nil, fmt.Errorf("inside places a SPHERE probe, not %s", typ)
			}
			if loc != nil {
				return nil, fmt.Errorf("give location or inside, not both")
			}
			fit, info, err := s.probeInside(ctx, req, in.Inside, in.Camera)
			if err != nil {
				return nil, err
			}
			loc = fit.Location[:]
			if in.ClipStart <= 0 {
				data["clip_start"] = math.Min(fit.ClipStart, probeDefaultClipStart)
			}
			if in.Radius <= 0 {
				data["influence_distance"] = fit.Influence
			}
			info["clip_start"] = data["clip_start"]
			info["influence_distance"] = data["influence_distance"]
			placement = info
		} else if in.Camera != "" {
			return nil, fmt.Errorf("camera only applies with inside")
		}
		if loc == nil {
			loc = []float64{0, 0, 0}
		}
		name := or(in.Name, map[string]string{"SPHERE": "SphereProbe", "PLANE": "PlaneProbe", "VOLUME": "VolumeProbe"}[typ])
		var rot []float64
		if in.Rotation != nil {
			rot = deg(in.Rotation)
		}
		steps := placeNew(name, []bridge.Step{bridge.Call("bpy.data.lightprobes.new", name, typ), bridge.Set("$0", data)}, loc, rot)
		nameAt := len(steps) - 1
		if in.Size != nil {
			if typ == "SPHERE" {
				return nil, fmt.Errorf("size scales a PLANE or VOLUME probe; give a SPHERE probe radius")
			}
			sc := in.Size
			if len(sc) == 1 {
				sc = []float64{sc[0], sc[0], sc[0]}
			}
			if len(sc) != 3 {
				return nil, fmt.Errorf("size: one value or [x, y, z]")
			}
			steps = append(steps, bridge.Set("$2", map[string]any{"scale": sc}))
		}
		res, err := s.batch(ctx, req, "create light probe", steps...)
		if err != nil {
			return nil, err
		}
		got, err := nameOf(res[nameAt])
		if err != nil {
			return nil, err
		}
		info, err := s.objectInfo(ctx, req, got)
		if err != nil {
			return nil, err
		}
		if placement != nil {
			info["placement"] = placement
		}
		return info, nil
	})
}
