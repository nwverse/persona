package node

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// TestNodeTestsRunInIsolatedHome guards the TestMain wiring in hostorca_test.go so tests in this
// package can never resolve node.sock, runtime.sock, or node-attach.sock into the developer's real
// ~/.persona directory.
func TestNodeTestsRunInIsolatedHome(t *testing.T) {
	marker := os.Getenv(nodeTestHomeMarker)
	if marker == "" {
		t.Fatalf("%s is not set; TestMain did not isolate HOME", nodeTestHomeMarker)
	}
	if home := os.Getenv("HOME"); home != marker {
		t.Fatalf("HOME = %q, want isolated test home %q", home, marker)
	}
	current, legacy := compat.EnvNames("PERSONA_HOME")
	if v := os.Getenv(current); v != "" {
		t.Fatalf("%s = %q, want empty in isolated test home", current, v)
	}
	if v := os.Getenv(legacy); v != "" {
		t.Fatalf("%s = %q, want empty in isolated test home", legacy, v)
	}
	for _, sock := range []string{AttachSocketPath(), nodeclient.SocketPath(), RuntimeSocketPath()} {
		if !strings.HasPrefix(sock, marker+string(filepath.Separator)) {
			t.Fatalf("socket path %q escapes isolated test home %q", sock, marker)
		}
	}
}

// TestNodeTestsNeverPassPathAsNewVersion guards against calling New(dir) with a directory/temp-dir
// expression instead of a version string (the mistake in file_archive_test.go and
// modelrun_agy_pool_test.go that led tests to create a Node pointing at the outer HOME).
func TestNodeTestsNeverPassPathAsNewVersion(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			ident, ok := call.Fun.(*ast.Ident)
			if !ok || ident.Name != "New" {
				return true
			}
			arg := call.Args[0]
			switch expr := arg.(type) {
			case *ast.CallExpr:
				if sel, ok := expr.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "TempDir", "MkdirTemp", "Join":
						t.Errorf("%s: New(...) takes a version string, not %s(...)", fset.Position(call.Pos()), sel.Sel.Name)
					}
				}
			case *ast.SelectorExpr:
				if expr.Sel.Name == "dir" || expr.Sel.Name == "home" || expr.Sel.Name == "DataDir" {
					t.Errorf("%s: New(...) takes a version string, not path field .%s", fset.Position(call.Pos()), expr.Sel.Name)
				}
			}
			return true
		})
	}
}
