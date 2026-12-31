package server

import (
	"context"
	"fmt"
	"image"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// The T-pose build spent over 20 add_node and link_nodes calls per
// material projecting its turnaround sheet (build.py `material`). This is
// that graph, planned in Go and sent as one batch.

type projView struct {
	View   string    `json:"view" jsonschema:"FRONT (camera at -Y), BACK (+Y), LEFT (-X) or RIGHT (+X)"`
	Image  string    `json:"image,omitempty" jsonschema:"image for this view (default: the shared image)"`
	Origin []float64 `json:"origin" jsonschema:"[px, py]: pixel (y down) of the world origin in this view, e.g. between the feet; blender_reference_image returns it"`
}

type projectIn struct {
	Material       string     `json:"material" jsonschema:"an existing material; only nodes this tool made before are replaced"`
	Image          string     `json:"image,omitempty" jsonschema:"image shared by the views, e.g. a turnaround sheet"`
	Scale          float64    `json:"scale" jsonschema:"metres per pixel (real height / height in pixels)"`
	Views          []projView `json:"views"`
	FrontBackBlend float64    `json:"front_back_blend,omitempty" jsonschema:"normal Y range over which front blends into back (default 0.15)"`
	SideBlend      []float64  `json:"side_blend,omitempty" jsonschema:"[from, to] |normal X| range over which the front or back fades into the side view (default [0.6, 0.9])"`
}

type projNode struct {
	Name, Type string
	Values     map[string]any
}

type projLink struct{ From, Out, To, In string }

// Mix (RGBA) repeats its socket names across data types, and by name
// Blender returns the first, disabled float socket; indices are stable.
const (
	mixFac    = "0"
	mixA      = "6"
	mixB      = "7"
	mixResult = "2"
)

const projPrefix = "Proj "

// viewAxes: which world axis runs across the image, and which way.
var viewAxes = map[string]struct {
	axis string
	sign float64
}{
	"FRONT": {"X", 1}, "BACK": {"X", -1}, "LEFT": {"Y", -1}, "RIGHT": {"Y", 1},
}

// projectGraph plans the nodes and links, ending in the node whose output
// mixResult is the projected colour. sizes maps image path to its pixel size.
func projectGraph(in projectIn, sizes map[string]image.Point) (nodes []projNode, links []projLink, out string, err error) {
	if in.Scale <= 0 {
		return nil, nil, "", fmt.Errorf("scale is metres per pixel and must be positive, got %g", in.Scale)
	}
	if len(in.Views) == 0 {
		return nil, nil, "", fmt.Errorf("give at least one view")
	}
	fb := in.FrontBackBlend
	if fb == 0 {
		fb = 0.15
	}
	side := in.SideBlend
	if side == nil {
		side = []float64{0.6, 0.9}
	}
	if fb < 0 || len(side) != 2 || side[0] >= side[1] {
		return nil, nil, "", fmt.Errorf("front_back_blend must be positive and side_blend [from, to] with from < to")
	}
	tex := map[string]string{}
	node := func(name, typ string, inputs, props map[string]any) {
		nodes = append(nodes, projNode{projPrefix + name, typ, nodeValues(inputs, props)})
	}
	link := func(from, o, to, i string) {
		links = append(links, projLink{projPrefix + from, o, projPrefix + to, i})
	}
	node("Geometry", "ShaderNodeNewGeometry", nil, nil)
	node("Position", "ShaderNodeSeparateXYZ", nil, nil)
	node("Normal", "ShaderNodeSeparateXYZ", nil, nil)
	link("Geometry", "Position", "Position", "Vector")
	link("Geometry", "Normal", "Normal", "Vector")
	for i, v := range in.Views {
		name := strings.ToUpper(v.View)
		ax, ok := viewAxes[name]
		if !ok {
			return nil, nil, "", fmt.Errorf("view %d: %q is not FRONT, BACK, LEFT or RIGHT", i, v.View)
		}
		if _, dup := tex[name]; dup {
			return nil, nil, "", fmt.Errorf("view %s given twice", name)
		}
		img := v.Image
		if img == "" {
			img = in.Image
		}
		if img == "" {
			return nil, nil, "", fmt.Errorf("view %s: no image (set image, or the view's own)", name)
		}
		size, ok := sizes[img]
		if !ok || size.X == 0 || size.Y == 0 {
			return nil, nil, "", fmt.Errorf("view %s: unknown size for %s", name, img)
		}
		if len(v.Origin) != 2 {
			return nil, nil, "", fmt.Errorf("view %s: origin must be [px, py]", name)
		}
		w, h := float64(size.X), float64(size.Y)
		// u = ox/W + sign*h/(scale*W); v counts up from the bottom in
		// Blender, so v = 1 - oy/H + z/(scale*H).
		title := strings.ToUpper(name[:1]) + strings.ToLower(name[1:])
		node(title+" UV", "ShaderNodeCombineXYZ", nil, nil)
		node(title+" Map", "ShaderNodeMapping", map[string]any{
			"Scale":    []float64{ax.sign / (in.Scale * w), 1 / (in.Scale * h), 1},
			"Location": []float64{v.Origin[0] / w, 1 - v.Origin[1]/h, 0},
		}, nil)
		node(title, "ShaderNodeTexImage", nil, map[string]any{
			"image":         bridge.Ref("bpy.data.images.load(" + bridge.Py(absPath(img)) + ", check_existing=True)"),
			"extension":     "EXTEND",
			"interpolation": "Cubic",
		})
		link("Position", ax.axis, title+" UV", "X")
		link("Position", "Z", title+" UV", "Y")
		link(title+" UV", "Vector", title+" Map", "Vector")
		link(title+" Map", "Vector", title, "Vector")
		tex[name] = title
	}

	// mix blends a into b by a normal component through a smoothstep.
	mix := func(name, a, aOut, b, bOut, weight string) {
		node(name, "ShaderNodeMix", nil, map[string]any{"data_type": "RGBA"})
		link(weight, "Result", name, mixFac)
		link(a, aOut, name, mixA)
		link(b, bOut, name, mixB)
	}
	weight := func(name, from, comp string, lo, hi float64) {
		node(name, "ShaderNodeMapRange", map[string]any{"From Min": lo, "From Max": hi}, map[string]any{"interpolation_type": "SMOOTHSTEP"})
		link(from, comp, name, "Value")
	}
	pair := func(a, b, comp, name string) (node, socket string) {
		switch {
		case tex[a] != "" && tex[b] != "":
			weight(name+" Weight", "Normal", comp, -fb, fb)
			mix(name, tex[a], "Color", tex[b], "Color", name+" Weight")
			return projPrefix + name, mixResult
		case tex[a] != "":
			return projPrefix + tex[a], "Color"
		case tex[b] != "":
			return projPrefix + tex[b], "Color"
		}
		return "", ""
	}
	// Surfaces facing -Y take the front view, +Y the back; -X the left
	// (camera at -X), +X the right. A missing view borrows its partner.
	fbNode, fbOut := pair("FRONT", "BACK", "Y", "Front Back")
	sdNode, sdOut := pair("LEFT", "RIGHT", "X", "Sides")
	strip := func(n string) string { return strings.TrimPrefix(n, projPrefix) }
	switch {
	case fbNode != "" && sdNode != "":
		node("Abs X", "ShaderNodeMath", nil, map[string]any{"operation": "ABSOLUTE"})
		link("Normal", "X", "Abs X", "Value")
		weight("Side Weight", "Abs X", "Value", side[0], side[1])
		mix("Result", strip(fbNode), fbOut, strip(sdNode), sdOut, "Side Weight")
	case fbNode != "":
		node("Result", "ShaderNodeMix", nil, map[string]any{"data_type": "RGBA", "inputs[0].default_value": 0.0})
		link(strip(fbNode), fbOut, "Result", mixA)
	default:
		node("Result", "ShaderNodeMix", nil, map[string]any{"data_type": "RGBA", "inputs[0].default_value": 0.0})
		link(strip(sdNode), sdOut, "Result", mixA)
	}
	return nodes, links, projPrefix + "Result", nil
}

func (s *Server) registerProject() {
	add(s, &mcp.Tool{
		Name: "blender_project_texture",
		Description: "Paint a material from front/side/back reference views, projected in world space and blended by which way each surface faces; no UVs needed. " +
			"Drives the Principled Base Color; rerunning replaces only this tool's nodes. Output node \"Proj Result\", socket 2.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in projectIn) (any, error) {
		if in.Material == "" {
			return nil, fmt.Errorf("material is required: create it with blender_create_material")
		}
		sizes := map[string]image.Point{}
		for _, img := range append([]string{in.Image}, viewImages(in.Views)...) {
			if img == "" || sizes[img] != (image.Point{}) {
				continue
			}
			p, err := imageSize(img)
			if err != nil {
				return nil, err
			}
			sizes[img] = p
		}
		nodes, links, out, err := projectGraph(in, sizes)
		if err != nil {
			return nil, err
		}
		bsdf, err := s.principled(ctx, req, in.Material)
		if err != nil {
			return nil, err
		}
		tree := matPath(in.Material) + ".node_tree"
		res, err := s.batch(ctx, req, "", bridge.List(tree+".nodes", "name"))
		if err != nil {
			return nil, err
		}
		existing, err := names(res[0])
		if err != nil {
			return nil, err
		}
		var steps []bridge.Step
		for _, n := range existing {
			if strings.HasPrefix(n, projPrefix) {
				steps = append(steps, bridge.Call(tree+".nodes.remove", bridge.Ref(bridge.Item(tree+".nodes", n))))
			}
		}
		for i, n := range nodes {
			idx := len(steps)
			vals := map[string]any{"name": n.Name, "label": strings.TrimPrefix(n.Name, projPrefix),
				"location": bridge.Ref(fmt.Sprintf("(%s.location.x - %d, %s.location.y - %d)", bsdf, 1600-220*(i/4), bsdf, 250*(i%4)))}
			for k, v := range n.Values {
				vals[k] = v
			}
			// data_type first: it decides which sockets the inputs set.
			if dt, ok := vals["data_type"]; ok {
				steps = append(steps, bridge.Call(tree+".nodes.new", n.Type), bridge.Set(fmt.Sprintf("$%d", idx), map[string]any{"data_type": dt}))
				delete(vals, "data_type")
				steps = append(steps, bridge.Set(fmt.Sprintf("$%d", idx), vals))
				continue
			}
			steps = append(steps, bridge.Call(tree+".nodes.new", n.Type), bridge.Set(fmt.Sprintf("$%d", idx), vals))
		}
		for _, l := range links {
			steps = append(steps, bridge.Call(tree+".links.new",
				bridge.Ref(socket(bridge.Item(tree+".nodes", l.From), "outputs", l.Out)),
				bridge.Ref(socket(bridge.Item(tree+".nodes", l.To), "inputs", l.In))))
		}
		steps = append(steps, bridge.Call(tree+".links.new",
			bridge.Ref(socket(bridge.Item(tree+".nodes", out), "outputs", mixResult)),
			bridge.Ref(bsdf+`.inputs["Base Color"]`)))
		if _, err := s.batch(ctx, req, "project texture", steps...); err != nil {
			return nil, err
		}
		views := make([]string, len(in.Views))
		for i, v := range in.Views {
			views[i] = strings.ToUpper(v.View)
		}
		return map[string]any{"material": in.Material, "views": views, "nodes": len(nodes), "output_node": out, "output_socket": mixResult}, nil
	})
}

func viewImages(vs []projView) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Image)
	}
	return out
}

func imageSize(path string) (image.Point, error) {
	f, err := os.Open(path)
	if err != nil {
		return image.Point{}, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return image.Point{}, fmt.Errorf("%s: %w", path, err)
	}
	return image.Pt(cfg.Width, cfg.Height), nil
}
