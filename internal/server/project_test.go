package server

import (
	"image"
	"math"
	"strconv"
	"strings"
	"testing"
)

// pixelOf applies the planned Mapping node for view to a world point and
// returns the image pixel (y down) it samples.
func pixelOf(t *testing.T, nodes []projNode, title string, size image.Point, world [3]float64) (float64, float64) {
	t.Helper()
	for _, n := range nodes {
		if n.Name != projPrefix+title+" Map" {
			continue
		}
		sc := n.Values[`inputs["Scale"].default_value`].([]float64)
		loc := n.Values[`inputs["Location"].default_value`].([]float64)
		h := world[0]
		if ax := viewAxes[strings.ToUpper(title)].axis; ax == "Y" {
			h = world[1]
		}
		u := sc[0]*h + loc[0]
		v := sc[1]*world[2] + loc[1]
		return u * float64(size.X), (1 - v) * float64(size.Y)
	}
	t.Fatalf("no %s Map node", title)
	return 0, 0
}

func TestProjectGraphMapping(t *testing.T) {
	sheet := image.Pt(300, 100)
	in := projectIn{Image: "sheet.png", Scale: 0.04, Views: []projView{
		{View: "front", Origin: []float64{50, 50}},
		{View: "LEFT", Origin: []float64{150, 50}},
		{View: "Back", Origin: []float64{250, 50}},
		{View: "RIGHT", Origin: []float64{150, 50}},
	}}
	nodes, _, _, err := projectGraph(in, map[string]image.Point{"sheet.png": sheet})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		title  string
		world  [3]float64
		px, py float64
	}{
		{"Front", [3]float64{0, 0, 0}, 50, 50},
		{"Front", [3]float64{1, 0, 0}, 75, 50}, // +X is image right from a camera at -Y
		{"Front", [3]float64{0, 0, 1}, 50, 25}, // up is image up
		{"Back", [3]float64{1, 0, 0}, 225, 50}, // from +Y, +X is image left
		{"Left", [3]float64{0, 1, 0}, 125, 50}, // from -X, +Y is image left
		{"Right", [3]float64{0, 1, 0}, 175, 50},
	} {
		px, py := pixelOf(t, nodes, tc.title, sheet, tc.world)
		if math.Abs(px-tc.px) > 1e-9 || math.Abs(py-tc.py) > 1e-9 {
			t.Errorf("%s: world %v samples (%g, %g), want (%g, %g)", tc.title, tc.world, px, py, tc.px, tc.py)
		}
	}
}

func TestProjectGraphWiring(t *testing.T) {
	sizes := map[string]image.Point{"a.png": {10, 10}, "b.png": {20, 10}}
	for _, tc := range []struct {
		name   string
		views  []projView
		has    []string
		hasnt  []string
		images map[string]string // node -> image path
	}{
		{"all four", []projView{{View: "FRONT", Origin: []float64{0, 0}}, {View: "BACK", Origin: []float64{0, 0}}, {View: "LEFT", Origin: []float64{0, 0}}, {View: "RIGHT", Origin: []float64{0, 0}}},
			[]string{"Front Back", "Sides", "Side Weight", "Result"}, nil, nil},
		{"front, side and back (one side borrowed)", []projView{{View: "FRONT", Origin: []float64{0, 0}}, {View: "LEFT", Origin: []float64{0, 0}}, {View: "BACK", Origin: []float64{0, 0}, Image: "b.png"}},
			[]string{"Front Back", "Side Weight", "Result"}, []string{"Sides", "Right"}, map[string]string{"Back": "b.png", "Front": "a.png"}},
		{"front only", []projView{{View: "FRONT", Origin: []float64{0, 0}}},
			[]string{"Front", "Result"}, []string{"Front Back", "Side Weight"}, nil},
		{"side only", []projView{{View: "RIGHT", Origin: []float64{0, 0}}},
			[]string{"Right", "Result"}, []string{"Side Weight"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes, links, out, err := projectGraph(projectIn{Image: "a.png", Scale: 1, Views: tc.views}, sizes)
			if err != nil {
				t.Fatal(err)
			}
			byName := map[string]projNode{}
			for _, n := range nodes {
				if _, dup := byName[n.Name]; dup {
					t.Errorf("node %q planned twice", n.Name)
				}
				byName[n.Name] = n
			}
			if _, ok := byName[out]; !ok || out != projPrefix+"Result" {
				t.Errorf("output %q is not a planned node", out)
			}
			for _, l := range links {
				if _, ok := byName[l.From]; !ok {
					t.Errorf("link from unplanned %q", l.From)
				}
				if _, ok := byName[l.To]; !ok {
					t.Errorf("link to unplanned %q", l.To)
				}
			}
			for _, h := range tc.has {
				if _, ok := byName[projPrefix+h]; !ok {
					t.Errorf("missing node %q", h)
				}
			}
			for _, h := range tc.hasnt {
				if _, ok := byName[projPrefix+h]; ok {
					t.Errorf("unexpected node %q", h)
				}
			}
			for node, img := range tc.images {
				ref, _ := byName[projPrefix+node].Values["image"].(map[string]any)["$ref"].(string)
				if !strings.Contains(ref, img) {
					t.Errorf("%s loads %q, want %s", node, ref, img)
				}
			}
		})
	}
}

func TestProjectGraphErrors(t *testing.T) {
	sizes := map[string]image.Point{"a.png": {10, 10}}
	ok := []projView{{View: "FRONT", Origin: []float64{0, 0}}}
	for _, tc := range []struct {
		name, want string
		in         projectIn
	}{
		{"no scale", "no scale", projectIn{Image: "a.png", Views: ok}},
		{"no views", "at least one view", projectIn{Image: "a.png", Scale: 1}},
		{"bad view", "not FRONT, BACK, LEFT or RIGHT", projectIn{Image: "a.png", Scale: 1, Views: []projView{{View: "TOP", Origin: []float64{0, 0}}}}},
		{"twice", "given twice", projectIn{Image: "a.png", Scale: 1, Views: append(ok, ok...)}},
		{"no image", "no image", projectIn{Scale: 1, Views: ok}},
		{"bad origin", "origin must be", projectIn{Image: "a.png", Scale: 1, Views: []projView{{View: "FRONT"}}}},
		{"bad side blend", "side_blend", projectIn{Image: "a.png", Scale: 1, Views: ok, SideBlend: []float64{0.9, 0.6}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := projectGraph(tc.in, sizes)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// A view with its own scale (a face close-up) maps with it, not the shared one.
func TestProjectGraphPerViewScale(t *testing.T) {
	sizes := map[string]image.Point{"sheet.png": {300, 100}, "face.png": {100, 200}}
	in := projectIn{Image: "sheet.png", Scale: 0.04, Background: []int{240, 240, 240}, Views: []projView{
		{View: "FRONT", Image: "face.png", Scale: 0.001, Origin: []float64{50, 1500}},
		{View: "LEFT", Origin: []float64{150, 50}, Region: []int{100, 0, 100, 100}},
	}}
	nodes, links, _, err := projectGraph(in, sizes)
	if err != nil {
		t.Fatal(err)
	}
	if px, py := pixelOf(t, nodes, "Front", sizes["face.png"], [3]float64{0.01, 0, 1.49}); math.Abs(px-60) > 1e-9 || math.Abs(py-10) > 1e-9 {
		t.Errorf("face view samples (%g, %g), want (60, 10) at 1 mm/px", px, py)
	}
	if px, _ := pixelOf(t, nodes, "Left", sizes["sheet.png"], [3]float64{0, 0.4, 0}); math.Abs(px-140) > 1e-9 {
		t.Errorf("sheet view samples x %g, want 140 at the shared 4 cm/px", px)
	}
	has := map[string]bool{}
	for _, n := range nodes {
		has[strings.TrimPrefix(n.Name, projPrefix)] = true
	}
	for _, want := range []string{"Fallback", "Front Masked", "Front BG Dist", "Left In 0", "Left Cov 3", "Left Masked"} {
		if !has[want] {
			t.Errorf("missing node %q", want)
		}
	}
	if has["Front In 0"] {
		t.Error("a view without a region got region nodes")
	}
	for _, l := range links {
		if l.To == projPrefix+"Front Back" || l.To == projPrefix+"Result" {
			if !strings.HasSuffix(l.From, "Masked") && !strings.HasPrefix(l.From, projPrefix+"Side") && !strings.Contains(l.From, "Weight") {
				t.Errorf("blend reads %s, not a masked view", l.From)
			}
		}
	}
	if _, _, _, err := projectGraph(projectIn{Image: "sheet.png", Scale: 0.04, Views: []projView{{View: "FRONT", Origin: []float64{0, 0}, Region: []int{0, 0, 0, 10}}}}, sizes); err == nil {
		t.Error("an empty region should fail")
	}
}

// A feathered region fades over its edge instead of cutting: each edge is a
// ramp across `feather` pixels inside the region, not a compare.
func TestProjectGraphFeather(t *testing.T) {
	sizes := map[string]image.Point{"face.png": {1000, 2000}}
	in := projectIn{Image: "face.png", Scale: 0.001, Views: []projView{{View: "FRONT", Origin: []float64{500, 1000}, Region: []int{100, 200, 800, 1600}, Feather: 100}}}
	nodes, _, _, err := projectGraph(in, sizes)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, n := range nodes {
		got[strings.TrimPrefix(n.Name, projPrefix)] = n.Values
	}
	for name, want := range map[string][2]float64{
		"Front In 0": {0.1, 0.2},  // left edge: u 0.1 -> 0.2 ramps 0 -> 1
		"Front In 1": {0.8, 0.9},  // right edge: 0.8 -> 0.9 ramps 1 -> 0
		"Front In 2": {0.1, 0.15}, // bottom: v 0.1 -> 0.15
		"Front In 3": {0.85, 0.9}, // top
	} {
		v := got[name]
		lo, _ := v[`inputs["From Min"].default_value`].(float64)
		hi, _ := v[`inputs["From Max"].default_value`].(float64)
		if v == nil || math.Abs(lo-want[0]) > 1e-9 || math.Abs(hi-want[1]) > 1e-9 {
			t.Errorf("%s ramps %v..%v, want %v", name, lo, hi, want)
		}
	}
	in.Views[0].Feather = -1
	if _, _, _, err := projectGraph(in, sizes); err == nil {
		t.Error("a negative feather should fail")
	}
}

// A view's own match replaces the call's; [] turns matching off for it
// (a face close-up is lit differently from the turnaround the skin colours
// were sampled from, and matching it rejected most of the face).
func TestProjectGraphPerViewMatch(t *testing.T) {
	sizes := map[string]image.Point{"sheet.png": {300, 100}, "face.png": {100, 200}}
	none := [][]int{}
	in := projectIn{Image: "sheet.png", Scale: 0.01, Match: [][]int{{200, 160, 130}}, Views: []projView{
		{View: "FRONT", Image: "face.png", Origin: []float64{50, 100}, Match: &none},
		{View: "LEFT", Origin: []float64{150, 50}},
	}}
	nodes, _, _, err := projectGraph(in, sizes)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, n := range nodes {
		has[strings.TrimPrefix(n.Name, projPrefix)] = true
	}
	if has["Front Match 0"] || !has["Left Match 0"] {
		t.Errorf("want matching on the side view only: front %v, left %v", has["Front Match 0"], has["Left Match 0"])
	}
}

// evalPlan evaluates the planned graph's maths for one image coordinate fed
// in as "<title> Map"'s output, so the exclude areas' radial push and masks
// are checked as numbers, not node names. It knows the node types the
// exclude plan uses.
type evalPlan struct {
	t     *testing.T
	nodes map[string]projNode
	links []projLink
	seed  string
	uv    [3]float64
}

func newEvalPlan(t *testing.T, nodes []projNode, links []projLink, title string, w, h, px, py float64) *evalPlan {
	e := &evalPlan{t: t, nodes: map[string]projNode{}, links: links, seed: projPrefix + title + " Map", uv: [3]float64{px / w, 1 - py/h, 0}}
	for _, n := range nodes {
		e.nodes[n.Name] = n
	}
	return e
}

func (e *evalPlan) input(node, idx, name string) [3]float64 {
	for _, l := range e.links {
		if l.To == node && (l.In == idx || l.In == name) {
			return e.out(l.From, l.Out)
		}
	}
	n := e.nodes[node]
	for _, k := range []string{"inputs[" + idx + "].default_value", `inputs["` + name + `"].default_value`} {
		switch v := n.Values[k].(type) {
		case float64:
			return [3]float64{v}
		case []float64:
			return [3]float64{v[0], v[1], v[2]}
		}
	}
	e.t.Fatalf("%s: input %s/%s is neither linked nor set", node, idx, name)
	return [3]float64{}
}

func (e *evalPlan) out(node, socket string) [3]float64 {
	if node == e.seed {
		return e.uv
	}
	n, ok := e.nodes[node]
	if !ok {
		e.t.Fatalf("no node %s", node)
	}
	op, _ := n.Values["operation"].(string)
	a := func(i int) [3]float64 {
		return e.input(node, strconv.Itoa(i), [...]string{"Vector", "Vector", "Vector", "Scale"}[i])
	}
	f := func(i int) float64 { return e.input(node, strconv.Itoa(i), "Value")[0] }
	switch n.Type {
	case "ShaderNodeVectorMath":
		x := a(0)
		switch op {
		case "SCALE":
			s := a(3)[0]
			return [3]float64{x[0] * s, x[1] * s, x[2] * s}
		case "ABSOLUTE":
			return [3]float64{math.Abs(x[0]), math.Abs(x[1]), math.Abs(x[2])}
		case "LENGTH":
			return [3]float64{math.Sqrt(x[0]*x[0] + x[1]*x[1] + x[2]*x[2])}
		}
		y := a(1)
		switch op {
		case "SUBTRACT":
			return [3]float64{x[0] - y[0], x[1] - y[1], x[2] - y[2]}
		case "ADD":
			return [3]float64{x[0] + y[0], x[1] + y[1], x[2] + y[2]}
		case "MULTIPLY":
			return [3]float64{x[0] * y[0], x[1] * y[1], x[2] * y[2]}
		}
	case "ShaderNodeSeparateXYZ":
		v := e.input(node, "0", "Vector")
		return [3]float64{v[strings.Index("XYZ", socket)]}
	case "ShaderNodeMath":
		x, y := f(0), f(1)
		switch op {
		case "MAXIMUM":
			return [3]float64{math.Max(x, y)}
		case "MINIMUM":
			return [3]float64{math.Min(x, y)}
		case "SUBTRACT":
			return [3]float64{x - y}
		case "MULTIPLY":
			return [3]float64{x * y}
		case "DIVIDE":
			if y == 0 {
				return [3]float64{}
			}
			return [3]float64{x / y}
		case "LESS_THAN":
			if x < y {
				return [3]float64{1}
			}
			return [3]float64{}
		}
	case "ShaderNodeMapRange":
		x := f(0)
		lo, hi := e.input(node, "1", "From Min")[0], e.input(node, "2", "From Max")[0]
		tlo, thi := e.input(node, "3", "To Min")[0], e.input(node, "4", "To Max")[0]
		t := math.Max(0, math.Min(1, (x-lo)/(hi-lo)))
		return [3]float64{tlo + t*(thi-tlo)}
	}
	e.t.Fatalf("evalPlan: %s (%s %s) not supported", node, n.Type, op)
	return [3]float64{}
}

// linkInto names the node feeding node's input in.
func linkInto(links []projLink, node, in string) string {
	for _, l := range links {
		if l.To == projPrefix+node && l.In == in {
			return strings.TrimPrefix(l.From, projPrefix)
		}
	}
	return ""
}

// An exclude area leaves its part of the image out. With the surround fill
// (the default) the view samples its own image at the point pushed out
// along the ray from the area's centre to just past its edge (and its
// feather), so the eye's opening takes the lid skin around it; with the
// fallback fill the view's coverage is 0 there and the material's previous
// colour shows. Outside the areas nothing changes.
func TestProjectGraphExclude(t *testing.T) {
	const w, h = 200.0, 100.0
	sizes := map[string]image.Point{"face.png": {200, 100}}
	plan := func(t *testing.T, fill string, bg []int, ex ...projExclude) ([]projNode, []projLink) {
		t.Helper()
		nodes, links, _, err := projectGraph(projectIn{Image: "face.png", Scale: 0.01, Background: bg, Views: []projView{
			{View: "FRONT", Origin: []float64{100, 50}, Exclude: ex, ExcludeFill: fill}}}, sizes)
		if err != nil {
			t.Fatal(err)
		}
		return nodes, links
	}
	// samples returns the pixel the Fill image samples for pixel (px, py),
	// and the exclude mask there.
	samples := func(t *testing.T, nodes []projNode, links []projLink, px, py float64) (float64, float64, float64) {
		t.Helper()
		e := newEvalPlan(t, nodes, links, "Front", w, h, px, py)
		uv := e.input(projPrefix+"Front Fill", "0", "Vector")
		mask := e.input(projPrefix+"Front Excluded", mixFac, "Factor")[0]
		return uv[0] * w, (1 - uv[1]) * h, mask
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

	t.Run("ellipse surround", func(t *testing.T) {
		nodes, links := plan(t, "", []int{240, 240, 240}, projExclude{Ellipse: []float64{100, 50, 40, 20}})
		// inside: pushed out along (10, 5) to normalised radius 1 + 2 px/20
		sx, sy, m := samples(t, nodes, links, 110, 55)
		dx, dy := sx-100, sy-50
		if r := math.Hypot(dx/40, dy/20); !near(r, 1.1) || math.Abs(dx/dy-2) > 1e-4 || dx <= 0 || m != 1 {
			t.Errorf("(110, 55) samples (%g, %g): radius %g, want 1.1 along (10, 5); mask %g, want 1", sx, sy, r, m)
		}
		// the exact centre still has a way out
		if sx, sy, _ := samples(t, nodes, links, 100, 50); math.Hypot((sx-100)/40, (sy-50)/20) < 1.09 {
			t.Errorf("the centre samples (%g, %g), inside the ellipse", sx, sy)
		}
		// outside: untouched
		if sx, sy, m := samples(t, nodes, links, 170, 50); !near(sx, 170) || !near(sy, 50) || m != 0 {
			t.Errorf("(170, 50) outside samples (%g, %g) with mask %g, want itself and 0", sx, sy, m)
		}
		// the view's colour, then its backdrop test, read the filled colour
		if got := linkInto(links, "Front Masked", mixB); got != "Front Excluded" {
			t.Errorf("Front Masked paints %q, want Front Excluded", got)
		}
		if got := linkInto(links, "Front Display", "Color"); got != "Front Excluded" {
			t.Errorf("Front Display reads %q, want Front Excluded", got)
		}
	})
	t.Run("rect surround", func(t *testing.T) {
		nodes, links := plan(t, "surround", nil, projExclude{Rect: []float64{50, 25, 100, 50}})
		sx, sy, m := samples(t, nodes, links, 110, 55)
		if r := math.Max(math.Abs(sx-100)/50, math.Abs(sy-50)/25); !near(r, 1.08) || m != 1 {
			t.Errorf("(110, 55) samples (%g, %g): radius %g, want 1.08; mask %g", sx, sy, r, m)
		}
		if sx, sy, m := samples(t, nodes, links, 160, 50); !near(sx, 160) || !near(sy, 50) || m != 0 {
			t.Errorf("(160, 50) outside samples (%g, %g) mask %g", sx, sy, m)
		}
	})
	t.Run("feather", func(t *testing.T) {
		nodes, links := plan(t, "", nil, projExclude{Ellipse: []float64{100, 50, 40, 20}, Feather: 10})
		// 10 px over the 20 px semi-axis: the mask ramps over radius 1..1.5
		if _, _, m := samples(t, nodes, links, 100, 75); !near(m, 0.5) {
			t.Errorf("mask halfway through the feather is %g, want 0.5", m)
		}
		if _, sy, _ := samples(t, nodes, links, 100, 55); !near((sy-50)/20, 1.6) {
			t.Errorf("a point inside samples radius %g, want past the feather at 1.6", (sy-50)/20)
		}
	})
	t.Run("two areas", func(t *testing.T) {
		nodes, links := plan(t, "", nil, projExclude{Ellipse: []float64{60, 50, 20, 10}}, projExclude{Ellipse: []float64{140, 50, 20, 10}})
		for _, px := range []float64{62, 138} {
			if sx, sy, m := samples(t, nodes, links, px, 51); m != 1 || math.Min(math.Hypot((sx-60)/20, (sy-50)/10), math.Hypot((sx-140)/20, (sy-50)/10)) < 1.09 {
				t.Errorf("(%g, 51) samples (%g, %g) mask %g: still in an eye", px, sx, sy, m)
			}
		}
	})
	t.Run("fallback", func(t *testing.T) {
		nodes, links := plan(t, "fallback", nil, projExclude{Ellipse: []float64{100, 50, 40, 20}})
		for _, n := range nodes {
			if n.Name == projPrefix+"Front Fill" {
				t.Error("fallback fill planned a second image sample")
			}
		}
		if got := linkInto(links, "Front Masked", mixFac); got != "Front Cov Exclude" {
			t.Fatalf("Front Masked's coverage is %q, want Front Cov Exclude", got)
		}
		for _, c := range []struct{ px, py, want float64 }{{110, 55, 0}, {170, 50, 1}} {
			e := newEvalPlan(t, nodes, links, "Front", w, h, c.px, c.py)
			if got := e.out(projPrefix+"Front Kept", "Value")[0]; got != c.want {
				t.Errorf("(%g, %g) keeps %g of the view, want %g", c.px, c.py, got, c.want)
			}
		}
	})
	for _, tc := range []struct {
		name, fill, want string
		ex               projExclude
	}{
		{"both shapes", "", "one of ellipse", projExclude{Ellipse: []float64{1, 1, 1, 1}, Rect: []float64{0, 0, 1, 1}}},
		{"no shape", "", "one of ellipse", projExclude{}},
		{"short ellipse", "", "one of ellipse", projExclude{Ellipse: []float64{1, 1, 1}}},
		{"empty", "", "positive", projExclude{Rect: []float64{0, 0, 0, 5}}},
		{"negative feather", "", "feather", projExclude{Ellipse: []float64{1, 1, 1, 1}, Feather: -1}},
		{"bad fill", "blur", "surround or fallback", projExclude{Ellipse: []float64{1, 1, 1, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := projectGraph(projectIn{Image: "face.png", Scale: 0.01, Views: []projView{
				{View: "FRONT", Origin: []float64{0, 0}, Exclude: []projExclude{tc.ex}, ExcludeFill: tc.fill}}}, sizes)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
