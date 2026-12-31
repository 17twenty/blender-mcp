package server

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/17twenty/blender-mcp/internal/bridge"
)

// missingKey matches the add-on's error for a name that is not in a
// bpy.data collection, e.g. bpy.data.objects["Arm Lft"].
var missingKey = regexp.MustCompile(`bpy\.data\.(\w+)\["((?:[^"\\]|\\.)*)"\]\S*\): KeyError: 'bpy_prop_collection\[key\]: key "((?:[^"\\]|\\.)*)" not found'`)

var singular = map[string]string{
	"objects": "object", "materials": "material", "meshes": "mesh", "images": "image", "collections": "collection",
	"armatures": "armature", "cameras": "camera", "lights": "light", "node_groups": "node group", "actions": "action",
	"textures": "texture", "curves": "curve", "worlds": "world", "scenes": "scene",
}

// explainMissing replaces the add-on's three-level traceback for a missing
// name with one line naming the nearest existing names. The traceback was
// 40 lines, printed twice, for a typo.
func (s *Server) explainMissing(ctx context.Context, req *mcp.CallToolRequest, err error) error {
	m := missingKey.FindStringSubmatch(err.Error())
	if m == nil || m[2] != m[3] {
		return err
	}
	coll, name := m[1], m[3]
	what := singular[coll]
	if what == "" {
		what = strings.TrimSuffix(coll, "s")
	}
	res, lerr := s.batch(ctx, req, "", bridge.List("bpy.data."+coll, "name"))
	if lerr != nil {
		return fmt.Errorf("no %s %q in this file", what, name)
	}
	items, derr := decode[[]struct {
		Name string `json:"name"`
	}](res[0])
	if derr != nil {
		return fmt.Errorf("no %s %q in this file", what, name)
	}
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.Name
	}
	if close := nearest(name, names, 5); len(close) > 0 {
		return fmt.Errorf("no %s %q in this file; did you mean %s?", what, name, quoteList(close))
	}
	return fmt.Errorf("no %s %q in this file (it has %d %s)", what, name, len(names), coll)
}

// nearest returns up to n names closest to want: same name ignoring case
// first, then by edit distance, keeping those within a third of its length.
func nearest(want string, names []string, n int) []string {
	type cand struct {
		name string
		d    int
	}
	lw := strings.ToLower(want)
	var cs []cand
	for _, nm := range names {
		l := strings.ToLower(nm)
		d := editDistance(lw, l)
		if l == lw {
			d = 0
		} else if strings.Contains(l, lw) || strings.Contains(lw, l) {
			d = min(d, 1)
		}
		if d <= max(2, len(want)/3) {
			cs = append(cs, cand{nm, d})
		}
	}
	slices.SortStableFunc(cs, func(a, b cand) int { return a.d - b.d })
	out := []string{}
	for i := 0; i < len(cs) && i < n; i++ {
		out = append(out, cs[i].name)
	}
	return out
}

func quoteList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = fmt.Sprintf("%q", x)
	}
	return strings.Join(q, ", ")
}
