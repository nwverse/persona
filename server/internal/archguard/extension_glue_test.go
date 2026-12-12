package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func extensionGlueNames(t *testing.T, pkg string, files map[string][]byte) []string {
	t.Helper()
	var names []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkg, name), files[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch decl := node.(type) {
			case *ast.FuncDecl:
				if pkg == "builtinext" && strings.HasPrefix(decl.Name.Name, "Provide") {
					names = append(names, decl.Name.Name)
				}
			case *ast.TypeSpec:
				if pkg == "modapi" && decl.Name.Name == "Host" {
					names = append(names, modapiHostMethods(t, decl)...)
				}
				if _, ok := decl.Type.(*ast.StructType); ok && pkg == "builtinext" && decl.Name.IsExported() {
					names = append(names, "struct "+decl.Name.Name)
				}
			case *ast.File, *ast.GenDecl:
				return true
			}
			return false
		})
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func modapiHostMethods(t *testing.T, decl *ast.TypeSpec) []string {
	t.Helper()
	host, ok := decl.Type.(*ast.InterfaceType)
	if !ok {
		t.Fatal("modapi.Host must declare its methods directly")
	}
	var methods []string
	for _, field := range host.Methods.List {
		if len(field.Names) == 0 {
			methods = append(methods, "embedded "+hostWidthTypeName(field.Type))
		} else {
			methods = append(methods, field.Names[0].Name)
		}
	}
	return methods
}

func TestExtensionGlueOnlyShrinks(t *testing.T) {
	mergeBase := domainMergeBase(t)
	for _, guard := range []struct{ pkg, baseline string }{
		{"modapi", "modapi_host.txt"},
		{"builtinext", "builtinext_providers.txt"},
	} {
		t.Run(guard.pkg, func(t *testing.T) {
			files := readRootGoFiles(t, filepath.Join(serverDir, "internal", guard.pkg))
			got := extensionGlueNames(t, guard.pkg, files)
			allowed := readList(t, guard.baseline)
			for _, name := range missing(got, allowed) {
				t.Errorf("internal/%s adds %s: use public sdk/go/* and generic standard built-in extension registration instead", guard.pkg, name)
			}
			for _, name := range missing(allowed, got) {
				t.Errorf("remove %s from testdata/%s so it cannot return", name, guard.baseline)
			}
			if base, ok := testdataAtBase(t, mergeBase, guard.baseline); ok {
				if added := missing(allowed, listLines(base)); len(added) > 0 {
					t.Errorf("testdata/%s adds %q: legacy extension glue may only shrink", guard.baseline, added)
				}
			}
		})
	}
}

func TestPlantedExtensionGlue(t *testing.T) {
	t.Run("Host", func(t *testing.T) {
		got := extensionGlueNames(t, "modapi", map[string][]byte{
			"host.go": []byte(`package modapi
type Host interface { Tasks() TaskPort; Weather() WeatherPort; ExtraPorts }
type Other interface { Unrelated() }`),
		})
		if added := missing(got, []string{"Tasks"}); !slices.Equal(added, []string{"Weather", "embedded ExtraPorts"}) {
			t.Fatalf("new Host ports: %q", added)
		}
	})
	t.Run("providers", func(t *testing.T) {
		got := extensionGlueNames(t, "builtinext", map[string][]byte{
			"program.go": []byte(`package builtinext
func AddProgram() {}
func RegisterStandard() {}
func StandardExtensions() {}
func ProvideVoice() {}`),
			"extra_windows.go": []byte(`package builtinext
type (Weather struct{}; private struct{})
func ProvideWeather() {}`),
			"fake_test.go": []byte(`package builtinext; func ProvideFake() {}`),
		})
		if added := missing(got, []string{"ProvideVoice"}); !slices.Equal(added, []string{"ProvideWeather", "struct Weather"}) {
			t.Fatalf("new providers: %q", added)
		}
	})
}
