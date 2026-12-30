package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Tool logic belongs in Go. The shim reads and writes data and runs
// operators; deciding, filtering, counting and geometry happen here, over
// what it returns. A Python comprehension, lambda or conditional inside a
// Go string literal is logic that has leaked back into the shim (where it
// is untyped, untested by go test, and was the cause of the hidden-object
// mesh_check bug). The count reached zero on 2026-12-31; keep it there.
var (
	pythonish   = regexp.MustCompile(`\bbpy\.|\b_o\b|\$\d`)
	pythonLogic = regexp.MustCompile(`\bfor\b[^"]*\bin\b|\blambda\b|\bif\b[^"]*\belse\b|\bif\b`)
)

func TestNoPythonLogicInGo(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err == nil && pythonish.MatchString(s) && pythonLogic.MatchString(s) {
				found = append(found, fset.Position(lit.Pos()).String()+": "+s)
			}
			return true
		})
	}
	sort.Strings(found)
	if len(found) > 0 {
		t.Errorf("Python logic in Go strings; read the data (bridge.List, bridge.Array, bridge.Nested, plain props) and decide in Go:\n  %s",
			strings.Join(found, "\n  "))
	}
}

// TestNoPythonLogicCatches makes sure the detector itself still sees the
// forms it exists for.
func TestNoPythonLogicCatches(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want bool
	}{
		{"=[o.name for o in _o.objects if o.type == 'MESH']", true},
		{"[bpy.data.objects.remove(o) for o in bpy.data.objects]", true},
		{"=_o.parent.name if _o.parent else None", true},
		{"=(lambda p: p)(_o.location)", true},
		{"=len(_o.vertices)", false},
		{"parent.name", false},
		{"nothing to simulate: add cloth, a soft body or a rigid body with blender_add_physics", false},
		{"bpy.data.objects[\"Cube\"].modifiers", false},
	} {
		if got := pythonish.MatchString(tc.s) && pythonLogic.MatchString(tc.s); got != tc.want {
			t.Errorf("%q: flagged=%v, want %v", tc.s, got, tc.want)
		}
	}
}
