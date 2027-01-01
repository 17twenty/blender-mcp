package server

import (
	"context"
	"fmt"
	"image"
	"os"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// The T-pose build spent over 20 add_node and link_nodes calls per
// material projecting its turnaround sheet (build.py `material`). This is
// that graph, planned in Go and sent as one batch.

type projView struct {
	View    string        `json:"view" jsonschema:"FRONT (camera at -Y), BACK (+Y), LEFT (-X) or RIGHT (+X)"`
	Image   string        `json:"image,omitempty" jsonschema:"image for this view (default: the shared image)"`
	Origin  []float64     `json:"origin" jsonschema:"[px, py]: pixel (y down) of the world origin in this view, e.g. between the feet; blender_reference_image returns it"`
	Scale   float64       `json:"scale,omitempty" jsonschema:"metres per pixel for this view's image (default: the shared scale), e.g. a face close-up mixed with a turnaround"`
	Region  []int         `json:"region,omitempty" jsonschema:"[x, y, w, h] pixels: only this part of the image belongs to the view (a turnaround's front figure); outside it the material's own colour shows"`
	Match   *[][]int      `json:"match,omitempty" jsonschema:"this view's own match colours, replacing the call's (give [] for none: a face close-up lit differently from the turnaround)"`
	Feather float64       `json:"feather,omitempty" jsonschema:"pixels over which the region's edges fade into the material's own colour, instead of a hard line (e.g. where a face close-up ends at the neck)"`
	Exclude []projExclude `json:"exclude,omitempty" jsonschema:"areas of this view's image (pixels, y down) it must not project, e.g. a photo's eye openings and lash lines that would paint rims on the model's lids"`
	// ExcludeFill: what shows inside an exclude area.
	ExcludeFill string `json:"exclude_fill,omitempty" jsonschema:"what shows in the exclude areas: surround (default) fills each from the photo just outside its edge, sampling the image at the point pushed out along the ray from the area's centre (the reference image is untouched); fallback shows the material's previous colour, as outside a region"`
}

// projExclude is one area a view leaves out: an ellipse or a rectangle.
type projExclude struct {
	Ellipse []float64 `json:"ellipse,omitempty" jsonschema:"[cx, cy, rx, ry] pixels: centre and semi-axes"`
	Rect    []float64 `json:"rect,omitempty" jsonschema:"[x, y, w, h] pixels"`
	Feather float64   `json:"feather,omitempty" jsonschema:"pixels outside the area's edge over which the view fades back in (measured along the shorter semi-axis)"`
}

type projectIn struct {
	Material       string     `json:"material" jsonschema:"an existing material; only nodes this tool made before are replaced"`
	Image          string     `json:"image,omitempty" jsonschema:"image shared by the views, e.g. a turnaround sheet"`
	Scale          float64    `json:"scale" jsonschema:"metres per pixel (real height / height in pixels)"`
	Views          []projView `json:"views"`
	FrontBackBlend float64    `json:"front_back_blend,omitempty" jsonschema:"normal Y range over which front blends into back (default 0.15)"`
	SideBlend      []float64  `json:"side_blend,omitempty" jsonschema:"[from, to] |normal X| range over which the front or back fades into the side view (default [0.6, 0.9])"`
	Background     []int      `json:"background,omitempty" jsonschema:"[r, g, b] 0-255: the photo's backdrop. Where a view samples it (the model is wider than the photo), the material's own colour shows instead"`
	Tolerance      float64    `json:"tolerance,omitempty" jsonschema:"how far (RGB distance, 0-441) a pixel must be from background to count as subject (default 30)"`
	Match          [][]int    `json:"match,omitempty" jsonschema:"[[r, g, b], ...] 0-255: only project photo pixels near one of these colours (the material's own, e.g. the shirt's charcoal), so a sleeve does not take skin or hair where the model and the photo differ"`
	MatchTolerance float64    `json:"match_tolerance,omitempty" jsonschema:"RGB distance (0-441) within which a pixel matches (default 60)"`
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
	if in.Scale < 0 {
		return nil, nil, "", fmt.Errorf("scale is metres per pixel and must be positive, got %g", in.Scale)
	}
	if len(in.Background) != 0 && len(in.Background) != 3 {
		return nil, nil, "", fmt.Errorf("background must be [r, g, b] 0-255, got %v", in.Background)
	}
	tol := in.Tolerance
	if tol == 0 {
		tol = 30
	}
	if tol < 0 || tol > 441 {
		return nil, nil, "", fmt.Errorf("tolerance is an RGB distance, 0-441, got %g", tol)
	}
	mtol := in.MatchTolerance
	if mtol == 0 {
		mtol = 60
	}
	if mtol < 0 || mtol > 441 {
		return nil, nil, "", fmt.Errorf("match_tolerance is an RGB distance, 0-441, got %g", mtol)
	}
	for _, c := range in.Match {
		if len(c) != 3 {
			return nil, nil, "", fmt.Errorf("match colours must be [r, g, b] 0-255, got %v", c)
		}
	}
	for _, v := range in.Views {
		if v.Match != nil {
			for _, c := range *v.Match {
				if len(c) != 3 {
					return nil, nil, "", fmt.Errorf("view %s: match colours must be [r, g, b] 0-255, got %v", v.View, c)
				}
			}
		}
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
	// Fallback carries the colour the material had before (the tool links
	// it in): every view shows it where it has no real subject to project.
	node("Fallback", "ShaderNodeMix", nil, map[string]any{"data_type": "RGBA", "inputs[0].default_value": 0.0})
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
		sc := v.Scale
		if sc == 0 {
			sc = in.Scale
		}
		if sc <= 0 {
			return nil, nil, "", fmt.Errorf("view %s: no scale (set scale, or the view's own, in metres per pixel)", name)
		}
		w, h := float64(size.X), float64(size.Y)
		// u = ox/W + sign*h/(scale*W); v counts up from the bottom in
		// Blender, so v = 1 - oy/H + z/(scale*H).
		title := strings.ToUpper(name[:1]) + strings.ToLower(name[1:])
		node(title+" UV", "ShaderNodeCombineXYZ", nil, nil)
		node(title+" Map", "ShaderNodeMapping", map[string]any{
			"Scale":    []float64{ax.sign / (sc * w), 1 / (sc * h), 1},
			"Location": []float64{v.Origin[0] / w, 1 - v.Origin[1]/h, 0},
		}, nil)
		texProps := map[string]any{
			"image": bridge.Ref("bpy.data.images.load(" + bridge.Py(absPath(img)) + ", check_existing=True)"),
			// CLIP, not EXTEND: past the image's edge Alpha is 0 and the
			// fallback shows. EXTEND smeared the last row of a face
			// close-up down the neck in long streaks.
			"extension":     "CLIP",
			"interpolation": "Cubic",
		}
		node(title, "ShaderNodeTexImage", nil, texProps)
		link("Position", ax.axis, title+" UV", "X")
		link("Position", "Z", title+" UV", "Y")
		link(title+" UV", "Vector", title+" Map", "Vector")
		link(title+" Map", "Vector", title, "Vector")
		multiply := func(n, a, aOut, b, bOut string) {
			node(n, "ShaderNodeMath", nil, map[string]any{"operation": "MULTIPLY"})
			link(a, aOut, n, "0")
			link(b, bOut, n, "1")
		}
		// the view's colour and alpha: the image, or with exclude areas
		// filled from their surround
		col, colOut, alpha, alphaOut := title, "Color", title, "Alpha"
		var keep, keepOut string // with fallback fill: 0 inside exclude areas
		if len(v.Exclude) > 0 {
			ex, err := excludeGraph(v, title, w, h, node, link)
			if err != nil {
				return nil, nil, "", fmt.Errorf("view %s: %w", name, err)
			}
			if ex.fill == "surround" {
				node(title+" Fill", "ShaderNodeTexImage", nil, texProps)
				link(ex.uv, "Vector", title+" Fill", "Vector")
				node(title+" Excluded", "ShaderNodeMix", nil, map[string]any{"data_type": "RGBA"})
				link(ex.mask, ex.maskOut, title+" Excluded", mixFac)
				link(title, "Color", title+" Excluded", mixA)
				link(title+" Fill", "Color", title+" Excluded", mixB)
				node(title+" Fill Alpha", "ShaderNodeMath", nil, map[string]any{"operation": "MINIMUM"})
				link(title, "Alpha", title+" Fill Alpha", "0")
				link(title+" Fill", "Alpha", title+" Fill Alpha", "1")
				col, colOut, alpha, alphaOut = title+" Excluded", mixResult, title+" Fill Alpha", "Value"
			} else {
				node(title+" Kept", "ShaderNodeMath", map[string]any{"0": 1.0}, map[string]any{"operation": "SUBTRACT"})
				link(ex.mask, ex.maskOut, title+" Kept", "1")
				keep, keepOut = title+" Kept", "Value"
			}
		}
		// coverage: 1 where this view has subject to project, 0 off the
		// image, outside its region, in a fallback exclude area, or on the
		// backdrop
		cov, covOut := alpha, alphaOut
		if keep != "" {
			multiply(title+" Cov Exclude", cov, covOut, keep, keepOut)
			cov, covOut = title+" Cov Exclude", "Value"
		}
		if len(v.Region) != 0 {
			if len(v.Region) != 4 || v.Region[2] <= 0 || v.Region[3] <= 0 {
				return nil, nil, "", fmt.Errorf("view %s: region must be [x, y, w, h] with a positive size, got %v", name, v.Region)
			}
			r := v.Region
			u0, u1 := float64(r[0])/w, float64(r[0]+r[2])/w
			v0, v1 := 1-float64(r[1]+r[3])/h, 1-float64(r[1])/h
			node(title+" UVs", "ShaderNodeSeparateXYZ", nil, nil)
			link(title+" Map", "Vector", title+" UVs", "Vector")
			if v.Feather < 0 {
				return nil, nil, "", fmt.Errorf("view %s: feather must be 0 or more pixels, got %g", name, v.Feather)
			}
			fu, fv := v.Feather/w, v.Feather/h
			prev, prevOut := cov, covOut
			for j, c := range []struct {
				axis, op string
				at, f    float64
			}{{"X", "GREATER_THAN", u0, fu}, {"X", "LESS_THAN", u1, fu}, {"Y", "GREATER_THAN", v0, fv}, {"Y", "LESS_THAN", v1, fv}} {
				n := fmt.Sprintf("%s In %d", title, j)
				out := "Value"
				if c.f > 0 {
					// a ramp across the feather, inside the region's edge
					lo, hi, toLo, toHi := c.at, c.at+c.f, 0.0, 1.0
					if c.op == "LESS_THAN" {
						lo, hi, toLo, toHi = c.at-c.f, c.at, 1.0, 0.0
					}
					node(n, "ShaderNodeMapRange", map[string]any{"From Min": lo, "From Max": hi, "To Min": toLo, "To Max": toHi}, nil)
					out = "Result"
				} else {
					node(n, "ShaderNodeMath", map[string]any{"1": c.at}, map[string]any{"operation": c.op})
				}
				link(title+" UVs", c.axis, n, "0")
				m := fmt.Sprintf("%s Cov %d", title, j)
				multiply(m, prev, prevOut, n, out)
				prev, prevOut = m, "Value"
			}
			cov, covOut = prev, prevOut
		}
		match := in.Match
		if v.Match != nil {
			match = *v.Match
		}
		if len(in.Background) == 3 || len(match) > 0 {
			// Compare in display (sRGB-like) values, as colours are picked.
			node(title+" Display", "ShaderNodeGamma", map[string]any{"Gamma": 1 / 2.2}, nil)
			link(col, colOut, title+" Display", "Color")
		}
		if len(match) > 0 {
			var hit, hitOut string
			for k, c := range match {
				col := []float64{float64(c[0]) / 255, float64(c[1]) / 255, float64(c[2]) / 255}
				d := fmt.Sprintf("%s Match Dist %d", title, k)
				node(d, "ShaderNodeVectorMath", map[string]any{"1": col}, map[string]any{"operation": "DISTANCE"})
				link(title+" Display", "Color", d, "0")
				near := fmt.Sprintf("%s Match %d", title, k)
				node(near, "ShaderNodeMapRange", map[string]any{"From Min": mtol / 255 * 0.5, "From Max": mtol / 255, "To Min": 1.0, "To Max": 0.0}, nil)
				link(d, "Value", near, "Value")
				if hit == "" {
					hit, hitOut = near, "Result"
					continue
				}
				m := fmt.Sprintf("%s Match Any %d", title, k)
				node(m, "ShaderNodeMath", nil, map[string]any{"operation": "MAXIMUM"})
				link(hit, hitOut, m, "0")
				link(near, "Result", m, "1")
				hit, hitOut = m, "Value"
			}
			multiply(title+" Cov Match", cov, covOut, hit, hitOut)
			cov, covOut = title+" Cov Match", "Value"
		}
		if len(in.Background) == 3 {
			bg := []float64{float64(in.Background[0]) / 255, float64(in.Background[1]) / 255, float64(in.Background[2]) / 255}
			node(title+" BG Dist", "ShaderNodeVectorMath", map[string]any{"1": bg}, map[string]any{"operation": "DISTANCE"})
			link(title+" Display", "Color", title+" BG Dist", "0")
			node(title+" Subject", "ShaderNodeMapRange", map[string]any{"From Min": tol / 255 * 0.5, "From Max": tol / 255}, nil)
			link(title+" BG Dist", "Value", title+" Subject", "Value")
			multiply(title+" Cov BG", cov, covOut, title+" Subject", "Result")
			cov, covOut = title+" Cov BG", "Value"
		}
		node(title+" Masked", "ShaderNodeMix", nil, map[string]any{"data_type": "RGBA"})
		link(cov, covOut, title+" Masked", mixFac)
		link("Fallback", mixResult, title+" Masked", mixA)
		link(col, colOut, title+" Masked", mixB)
		tex[name] = title + " Masked"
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
			mix(name, tex[a], mixResult, tex[b], mixResult, name+" Weight")
			return projPrefix + name, mixResult
		case tex[a] != "":
			return projPrefix + tex[a], mixResult
		case tex[b] != "":
			return projPrefix + tex[b], mixResult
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
			"Drives the Principled Base Color; where a view has nothing to project (off its image or region, or on the background colour), the material's previous colour shows. " +
			"Views can carry their own image and scale, e.g. a face close-up with a turnaround. " +
			"A view's exclude areas (ellipses or rects in its image pixels, e.g. a photo's eye openings) project nothing: by default they are filled from the photo just outside their edge, or with exclude_fill fallback the previous colour shows; the image file is not edited. Rerunning replaces only this tool's nodes. Output node \"Proj Result\", socket 2.",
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
		fallback, err := s.projectFallback(ctx, req, tree, bsdf)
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
		fb := bridge.Item(tree+".nodes", projPrefix+"Fallback")
		if fallback.node != "" {
			steps = append(steps, bridge.Call(tree+".links.new",
				bridge.Ref(bridge.Item(tree+".nodes", fallback.node)+".outputs["+strconv.Itoa(fallback.socket)+"]"),
				bridge.Ref(socket(fb, "inputs", mixA))))
		} else {
			steps = append(steps, bridge.Set(socket(fb, "inputs", mixA), map[string]any{"default_value": fallback.colour}))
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

type fallbackSource struct {
	node   string // drives the colour; empty means a fixed colour
	socket int
	colour []float64
}

// projectFallback finds what gave the material its colour before any
// projection: the node and output linked into Base Color, or its plain
// value. On a rerun Base Color is fed by the old projection, so it looks
// through that projection's Fallback node instead.
func (s *Server) projectFallback(ctx context.Context, req *mcp.CallToolRequest, tree, bsdf string) (fallbackSource, error) {
	in := bsdf + `.inputs["Base Color"]`
	for pass := range 2 {
		res, err := s.batch(ctx, req, "", bridge.Get(in, "default_value"), bridge.List(in+".links").Props(map[string]string{
			"node": "from_node.name", "socket": "from_socket.identifier"}))
		if err != nil {
			if pass == 1 {
				break // an older projection without a Fallback node
			}
			return fallbackSource{}, err
		}
		val, err := decode[struct {
			Value []float64 `json:"default_value"`
		}](res[0])
		if err != nil {
			return fallbackSource{}, err
		}
		links, err := decode[[]struct {
			Node, Socket string
		}](res[1])
		if err != nil {
			return fallbackSource{}, err
		}
		if len(links) == 0 {
			return fallbackSource{colour: val.Value}, nil
		}
		l := links[0]
		if !strings.HasPrefix(l.Node, projPrefix) {
			node := bridge.Item(tree+".nodes", l.Node)
			socks, err := s.nodeSockets(ctx, req, node, "outputs")
			if err != nil {
				return fallbackSource{}, err
			}
			i, err := pickSocket(socks, l.Socket, "outputs", l.Node)
			if err != nil {
				return fallbackSource{}, err
			}
			return fallbackSource{node: l.Node, socket: i}, nil
		}
		in = socket(bridge.Item(tree+".nodes", projPrefix+"Fallback"), "inputs", mixA)
	}
	// An older projection without a Fallback node: keep its plain colour.
	return fallbackSource{colour: []float64{0.8, 0.8, 0.8, 1}}, nil
}

type excluded struct {
	fill          string
	mask, maskOut string // 1 inside the areas, ramping to 0 over their feather
	uv            string // surround: the image coordinate pushed out of every area
}

// excludeGraph plans a view's exclude areas on its image coordinate (the
// output of "<title> Map"). Each area normalises the offset from its centre
// by its semi-axes, so its edge is radius 1: Euclidean for an ellipse, the
// larger axis for a rectangle. For the surround fill, a point inside radius
// s (the edge plus feather plus 2 px, clear of the Cubic filter's reach into
// the area) is scaled out along the ray from the centre to radius s, so it
// samples the photo just outside the area; points beyond s are unchanged.
// Areas chain, so a point pushed from one into another is pushed again.
func excludeGraph(v projView, title string, w, h float64, node func(name, typ string, inputs, props map[string]any), link func(from, o, to, i string)) (excluded, error) {
	ex := excluded{fill: strings.ToLower(v.ExcludeFill), uv: title + " Map"}
	if ex.fill == "" {
		ex.fill = "surround"
	}
	if ex.fill != "surround" && ex.fill != "fallback" {
		return ex, fmt.Errorf("exclude_fill is surround or fallback, got %q", v.ExcludeFill)
	}
	for k, e := range v.Exclude {
		var cx, cy, rx, ry float64
		rect := false
		switch {
		case len(e.Ellipse) == 4 && e.Rect == nil:
			cx, cy, rx, ry = e.Ellipse[0], e.Ellipse[1], e.Ellipse[2], e.Ellipse[3]
		case len(e.Rect) == 4 && e.Ellipse == nil:
			rect = true
			cx, cy, rx, ry = e.Rect[0]+e.Rect[2]/2, e.Rect[1]+e.Rect[3]/2, e.Rect[2]/2, e.Rect[3]/2
		default:
			return ex, fmt.Errorf("exclude %d: give one of ellipse [cx, cy, rx, ry] or rect [x, y, w, h]", k)
		}
		if rx <= 0 || ry <= 0 {
			return ex, fmt.Errorf("exclude %d: size must be positive", k)
		}
		if e.Feather < 0 {
			return ex, fmt.Errorf("exclude %d: feather must be 0 or more pixels, got %g", k, e.Feather)
		}
		short := min(rx, ry)
		f := e.Feather / short
		// the centre, nudged a millionth so the exact centre has a ray too
		c := []float64{cx/w - 1e-6, 1 - cy/h, 0}
		p := fmt.Sprintf("%s Exclude %d", title, k)
		node(p+" Offset", "ShaderNodeVectorMath", map[string]any{"1": c}, map[string]any{"operation": "SUBTRACT"})
		link(ex.uv, "Vector", p+" Offset", "0")
		node(p+" Norm", "ShaderNodeVectorMath", map[string]any{"1": []float64{w / rx, h / ry, 0}}, map[string]any{"operation": "MULTIPLY"})
		link(p+" Offset", "Vector", p+" Norm", "0")
		if rect {
			node(p+" Abs", "ShaderNodeVectorMath", nil, map[string]any{"operation": "ABSOLUTE"})
			node(p+" Axes", "ShaderNodeSeparateXYZ", nil, nil)
			node(p+" Radius", "ShaderNodeMath", nil, map[string]any{"operation": "MAXIMUM"})
			link(p+" Norm", "Vector", p+" Abs", "0")
			link(p+" Abs", "Vector", p+" Axes", "Vector")
			link(p+" Axes", "X", p+" Radius", "0")
			link(p+" Axes", "Y", p+" Radius", "1")
		} else {
			node(p+" Radius", "ShaderNodeVectorMath", nil, map[string]any{"operation": "LENGTH"})
			link(p+" Norm", "Vector", p+" Radius", "0")
		}
		mask, maskOut := p+" Inside", "Value"
		if f > 0 {
			node(mask, "ShaderNodeMapRange", map[string]any{"From Min": 1.0, "From Max": 1 + f, "To Min": 1.0, "To Max": 0.0}, nil)
			maskOut = "Result"
		} else {
			node(mask, "ShaderNodeMath", map[string]any{"1": 1.0}, map[string]any{"operation": "LESS_THAN"})
		}
		link(p+" Radius", "Value", mask, "0")
		if ex.mask == "" {
			ex.mask, ex.maskOut = mask, maskOut
		} else {
			node(p+" Any", "ShaderNodeMath", nil, map[string]any{"operation": "MAXIMUM"})
			link(ex.mask, ex.maskOut, p+" Any", "0")
			link(mask, maskOut, p+" Any", "1")
			ex.mask, ex.maskOut = p+" Any", "Value"
		}
		if ex.fill != "surround" {
			continue
		}
		s := 1 + f + 2/short
		node(p+" Push", "ShaderNodeMath", map[string]any{"0": s}, map[string]any{"operation": "DIVIDE"})
		link(p+" Radius", "Value", p+" Push", "1")
		node(p+" Out", "ShaderNodeMath", map[string]any{"1": 1.0}, map[string]any{"operation": "MAXIMUM"})
		link(p+" Push", "Value", p+" Out", "0")
		node(p+" Scaled", "ShaderNodeVectorMath", nil, map[string]any{"operation": "SCALE"})
		link(p+" Offset", "Vector", p+" Scaled", "0")
		link(p+" Out", "Value", p+" Scaled", "Scale")
		node(p+" UV", "ShaderNodeVectorMath", map[string]any{"1": c}, map[string]any{"operation": "ADD"})
		link(p+" Scaled", "Vector", p+" UV", "0")
		ex.uv = p + " UV"
	}
	return ex, nil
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
