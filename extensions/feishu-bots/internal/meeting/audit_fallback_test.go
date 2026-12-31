package meeting

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The concrete store does not expose a one-shot write-fault hook. Keep the
// persistence retry inside the same merge API even if the first write fails.
func TestAuditCalendarFailureNeverFallsBackToAppend(t *testing.T) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, "manager.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "join" {
			continue
		}
		found := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			branch, ok := n.(*ast.IfStmt)
			if !ok {
				return true
			}
			cond, ok := branch.Cond.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := cond.Fun.(*ast.Ident)
			if !ok || id.Name != "hasCalendarIdentity" {
				return true
			}
			found = true
			ast.Inspect(branch.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "SaveMeeting" {
					t.Errorf("%v: append bypasses calendar merging", fs.Position(sel.Pos()))
				}
				return true
			})
			return false
		})
		if !found {
			t.Fatal("calendar branch moved; update the structural assertion")
		}
		return
	}
	t.Fatal("join implementation missing")
}
