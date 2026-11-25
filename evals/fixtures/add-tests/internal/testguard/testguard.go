// Package testguard verifies that evaluation participants actually add tests,
// rather than only changing implementation code until hidden checks pass.
package testguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// RequireTests checks for named top-level tests and at least one table-driven
// subtest in filename. It intentionally inspects source, not test outcomes.
func RequireTests(t *testing.T, filename string, names ...string) {
	t.Helper()
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("missing added test file %s: %v", filename, err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, data, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	found := make(map[string]bool)
	subtests := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
			continue
		}
		found[fn.Name.Name] = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "Run" {
				subtests = true
			}
			return true
		})
	}
	for _, name := range names {
		if !found[name] {
			t.Errorf("%s must define %s", filename, name)
		}
	}
	if !subtests {
		t.Errorf("%s must use t.Run for table-driven cases", filename)
	}
}
