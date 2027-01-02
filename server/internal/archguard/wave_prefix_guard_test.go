package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Temporary refactor-wave prefixes (W122*, W123B*, NewW122*, ParseW123*) must not
// settle into production exported declarations under server/internal/. Use stable
// domain names instead.
var wavePrefixedExport = regexp.MustCompile(`^(?:New|Parse)?W\d+[A-Za-z_]`)

func wavePrefixProblems(files map[string][]byte) ([]string, error) {
	var out []string
	for name, src := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		record := func(ident *ast.Ident) {
			if ident == nil || !ast.IsExported(ident.Name) {
				return
			}
			if wavePrefixedExport.MatchString(ident.Name) {
				pos := fset.Position(ident.Pos())
				out = append(out, fmt.Sprintf("RULE no-wave-prefix-export internal/%s:%d declares %s. "+
					"WHY temporary wave prefixes (W122*, W123*) leak migration history into package APIs. "+
					"FIX rename %s to a stable domain identifier without a wave prefix",
					filepath.ToSlash(name), pos.Line, ident.Name, ident.Name))
			}
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				record(d.Name)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						record(s.Name)
						if it, ok := s.Type.(*ast.InterfaceType); ok && it.Methods != nil {
							for _, field := range it.Methods.List {
								for _, m := range field.Names {
									record(m)
								}
							}
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							record(n)
						}
					}
				}
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func TestNoWavePrefixedExports(t *testing.T) {
	internalRoot := filepath.Join(serverDir, "internal")
	files := map[string][]byte{}
	err := filepath.WalkDir(internalRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(internalRoot, p)
		if err != nil {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = src
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	problems, err := wavePrefixProblems(files)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(guardDiagnostic(t.Name(), p, "Rename the symbol to a stable domain identifier without a wave prefix"))
	}
}

func TestNoWavePrefixedExportsPlanted(t *testing.T) {
	files := map[string][]byte{
		"node/assistant/bad.go": []byte(`package assistant

const W123RoundFresh = "fresh"

type W122SegmentTurnState struct{}

type Port interface {
	W122Logf(string, ...any)
}

func NewW122SegmentTurnState() W122SegmentTurnState { return W122SegmentTurnState{} }
func ParseW123CodexNotification() {}
func ValidDomainName() {}
func W2C() {} // W2C matches wave prefix too unless guarded, ensuring short wave tags are caught
`),
	}
	problems, err := wavePrefixProblems(files)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"W123RoundFresh",
		"W122SegmentTurnState",
		"W122Logf",
		"NewW122SegmentTurnState",
		"ParseW123CodexNotification",
		"W2C",
	}
	if len(problems) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(problems), len(want), strings.Join(problems, "\n"))
	}
	joined := strings.Join(problems, "\n")
	for _, w := range want {
		if !strings.Contains(joined, "declares "+w+".") {
			t.Errorf("missing problem for %s in:\n%s", w, joined)
		}
	}
	if strings.Contains(joined, "ValidDomainName") {
		t.Errorf("unexpected problem for ValidDomainName:\n%s", joined)
	}
}
