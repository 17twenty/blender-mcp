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

// maxLogicExprs is how many "=expression" props in this package's Go
// source carry Python logic (comprehensions, lambdas, conditionals). The
// design is tool logic in Go over data the shim reads; these are the
// places it is not yet. Lower it as they are moved into Go; never raise it.
const maxLogicExprs = 48

var pythonLogic = regexp.MustCompile(`\bfor\b|\blambda\b|\bif\b`)

func TestPythonLogicRatchet(t *testing.T) {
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
			if err == nil && strings.HasPrefix(s, "=") && pythonLogic.MatchString(s) {
				found = append(found, fset.Position(lit.Pos()).String())
			}
			return true
		})
	}
	sort.Strings(found)
	t.Logf("%d =expressions with Python logic", len(found))
	if len(found) > maxLogicExprs {
		t.Errorf("%d =expressions carry Python logic, over the ratchet of %d. Move the logic into Go (read the data with bridge.Array or plain props) instead:\n  %s",
			len(found), maxLogicExprs, strings.Join(found, "\n  "))
	}
	if len(found) < maxLogicExprs {
		t.Logf("below the ratchet: lower maxLogicExprs to %d", len(found))
	}
}
