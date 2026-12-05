package archguard

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A shard build of the assistant root package compiles its source files, its untagged test files and the test files
// of one cluster (assistant_shard_test.go). A test file that names a helper only another cluster's test files declare
// still compiles in the default build, which CI runs, and fails to compile in every shard without that cluster: the
// shards broke within hours of the tags landing (#22704). Compiling the fourteen shards in CI would cost about 30 s
// and 10 GiB each, so TestAssistantShardRefs reads the references from the source, with go/parser and no type
// checking. A test file references
//
//   - every identifier go/parser leaves unresolved in it: the parser resolves the file's own top-level declarations
//     and every local scope (parameters, results, receivers, type parameters, := and var in function bodies, range
//     and type-switch variables), and never the name after a selector's dot or a struct literal's field key;
//   - an identifier key of a map or array literal whose type is spelled out (map[K]V{k: v}), when the parser did not
//     resolve it either;
//   - the unexported name after a selector's dot (x.name), read as a field or method: another package's unexported
//     names cannot be selected, so the package itself declares it.
//
// A file untagged, or tagged for cluster X, may not reference a package-level name (function, type, variable,
// constant) or an unexported field or method that only test files of clusters other than X declare. A name a source
// file or an untagged test file also declares is compiled by every shard. Keys of a literal whose map type has a name
// are not read, and an unexported field or method counts as declared in every file that declares a field or method of
// that name, on whatever type.

const (
	assistantShardRefsDoc  = `see docs/operations/testing.md "Shard tags for the assistant root package's tests"`
	assistantShardRefsGood = "server/internal/assistant/testkit_todo_test.go"
)

func TestAssistantShardRefs(t *testing.T) {
	names, err := filepath.Glob(filepath.Join("..", "assistant", "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no files in internal/assistant: %v", err)
	}
	files := map[string]string{}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(n)] = string(b)
	}
	for _, p := range assistantShardRefProblems(files) {
		t.Error(p)
	}
}

// shardRefFile is what one file of the root package declares and, for a test file, references.
type shardRefFile struct {
	name    string
	pkg     string // its package clause: names resolve only within one package (assistant, or assistant_test)
	cluster string // a tagged test file's shard cluster; "" for an untagged test file and a source file
	test    bool
	decls   []string      // package-level functions, types, variables and constants
	members []string      // unexported names of struct fields, interface methods and methods, each once
	uses    []shardRefUse // a test file's references, each name's first
}

type shardRefUse struct {
	name   string
	member bool // the name after a selector's dot
	line   int
}

// assistantShardRefProblems checks the root package's files, by base name: no test file references a name that only
// test files of clusters other than its own declare. A file that does not parse is skipped: the default build fails
// on it.
func assistantShardRefProblems(files map[string]string) []string {
	names := slices.Sorted(maps.Keys(files))
	fset := token.NewFileSet()
	read := make([]*shardRefFile, len(names))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				read[i] = readShardRefFile(fset, names[i], files[names[i]])
			}
		})
	}
	for i := range names {
		next <- i
	}
	close(next)
	wg.Wait()

	type ref struct {
		pkg, name string
		member    bool
	}
	declaredIn := map[ref][]*shardRefFile{}
	for _, f := range read {
		if f == nil {
			continue
		}
		for _, n := range f.decls {
			declaredIn[ref{f.pkg, n, false}] = append(declaredIn[ref{f.pkg, n, false}], f)
		}
		for _, n := range f.members {
			declaredIn[ref{f.pkg, n, true}] = append(declaredIn[ref{f.pkg, n, true}], f)
		}
	}
	var out []string
	for _, f := range read {
		if f == nil || !f.test {
			continue
		}
		for _, u := range f.uses {
			in := declaredIn[ref{f.pkg, u.name, u.member}]
			if len(in) == 0 || slices.ContainsFunc(in, func(d *shardRefFile) bool {
				return d.cluster == "" || d.cluster == f.cluster
			}) {
				continue
			}
			out = append(out, shardRefMessage(f, u, in))
		}
	}
	return out
}

// readShardRefFile parses one file: with go/parser's object resolution for a test file, whose references are read.
func readShardRefFile(fset *token.FileSet, name, src string) *shardRefFile {
	test := strings.HasSuffix(name, "_test.go")
	mode := parser.SkipObjectResolution
	if test {
		mode = 0
	}
	af, err := parser.ParseFile(fset, name, src, mode)
	if err != nil {
		return nil
	}
	f := &shardRefFile{name: name, pkg: af.Name.Name, test: test}
	if test {
		f.cluster = assistantShardClusterOf(src)
	}
	for _, d := range af.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name != "init" {
				f.decls = append(f.decls, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					f.decls = append(f.decls, sp.Name.Name)
				case *ast.ValueSpec:
					for _, n := range sp.Names {
						if n.Name != "_" {
							f.decls = append(f.decls, n.Name)
						}
					}
				}
			}
		}
	}
	members := map[string]bool{}
	member := func(name string) {
		if name != "" && name != "_" && !token.IsExported(name) {
			members[name] = true
		}
	}
	used := map[shardRefUse]bool{}
	use := func(id *ast.Ident, isMember bool) {
		u := shardRefUse{name: id.Name, member: isMember}
		if !used[u] {
			used[u] = true
			u.line = fset.Position(id.Pos()).Line
			f.uses = append(f.uses, u)
		}
	}
	ast.Inspect(af, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BlockStmt:
			return test // a type declared in a source function's body is not a test's to select from
		case *ast.FuncDecl:
			if n.Recv != nil {
				member(n.Name.Name)
			}
		case *ast.StructType:
			for _, field := range n.Fields.List {
				if len(field.Names) == 0 {
					member(receiverTypeName(field.Type)) // an embedded field is named for its type
				}
				for _, id := range field.Names {
					member(id.Name)
				}
			}
		case *ast.InterfaceType:
			for _, m := range n.Methods.List {
				for _, id := range m.Names {
					member(id.Name)
				}
			}
		case *ast.SelectorExpr:
			if test && !n.Sel.IsExported() {
				use(n.Sel, true)
			}
		case *ast.CompositeLit:
			switch n.Type.(type) {
			case *ast.MapType, *ast.ArrayType:
				for _, e := range n.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok && test {
						if id, ok := kv.Key.(*ast.Ident); ok && id.Obj == nil {
							use(id, false)
						}
					}
				}
			}
		}
		return true
	})
	if test {
		for _, id := range af.Unresolved {
			use(id, false)
		}
	}
	f.members = slices.Sorted(maps.Keys(members))
	slices.SortFunc(f.uses, func(a, b shardRefUse) int { return cmp.Or(a.line-b.line, strings.Compare(a.name, b.name)) })
	return f
}

// assistantShardClusterOf is the shard cluster a file's build constraint names in the form TestAssistantShardTags
// accepts, or "" (no shard tag, or one that test refuses).
func assistantShardClusterOf(src string) string {
	build := ""
	for rest := src; rest != ""; {
		var l string
		l, rest, _ = strings.Cut(rest, "\n")
		if strings.HasPrefix(l, "package ") {
			break
		}
		if strings.HasPrefix(l, "//go:build ") {
			build = strings.TrimPrefix(l, "//go:build ")
		}
	}
	if m := shardClauseRE.FindStringSubmatch(build); m != nil {
		return m[1]
	}
	if m := shardCombinedRE.FindStringSubmatch(build); m != nil {
		return m[1]
	}
	return ""
}

func shardRefMessage(f *shardRefFile, u shardRefUse, in []*shardRefFile) string {
	var clusters, where []string
	for _, d := range in {
		if !slices.Contains(clusters, d.cluster) {
			clusters = append(clusters, d.cluster)
		}
		where = append(where, d.name)
	}
	what, decl := u.name, u.name
	if u.member {
		what, decl = "."+u.name+", a field or method", "the field or method "+u.name
	}
	broken := "every shard but " + strings.Join(clusters, ", ")
	if f.cluster != "" {
		broken = "the " + f.cluster + " shard"
	}
	fix := "move " + decl + " into testkit_" + clusters[0] + "_test.go, which every shard compiles"
	if f.cluster == "" && len(clusters) == 1 && !strings.HasPrefix(f.name, "testkit_") {
		fix += ", or tag " + f.name + " `//go:build !assistant_shard || assistant_" + clusters[0] + "` if it is a " +
			clusters[0] + " test"
	}
	return fmt.Sprintf("RULE assistant-shard-refs internal/assistant/%s:%d uses %s, declared only in %s test files (%s). "+
		"WHY a shard build compiles the source files, the untagged test files and its own cluster's test files, so %s "+
		"fails to compile %s. FIX %s. GOOD %s. %s", f.name, u.line, what, strings.Join(clusters, ", "),
		strings.Join(where, ", "), broken, f.name, fix, assistantShardRefsGood, assistantShardRefsDoc)
}

func TestAssistantShardRefsPlanted(t *testing.T) {
	const todo, fleet = "//go:build !assistant_shard || assistant_todo\n\npackage assistant\n",
		"//go:build !assistant_shard || assistant_fleet\n\npackage assistant\n"
	files := map[string]string{
		"service.go": "package assistant\n\ntype Service struct{ store int }\n\nfunc (s *Service) reload() {}\n\n" +
			"func sourceHelper() {}\n",
		"fake_test.go": "package assistant\n\ntype memStore struct{}\n\nfunc newMemStore() *memStore { return nil }\n",
		"todo_store_test.go": todo + `
type todoEnv struct{ seeded bool }

var todoFixture = 1

const todoKind = "todo"

func newTodoEnv() *todoEnv { return &todoEnv{seeded: true} }

func (s *Service) seedTodos() {}

func (e *todoEnv) close() {}

func (e *todoEnv) reload() {}
`,
		// a name an untagged file declares too, where the build constraints keep the two apart
		"home_unix_test.go":  "//go:build unix\n\npackage assistant\n\nfunc tempHome() string { return \"\" }\n",
		"home_other_test.go": "//go:build !unix && (!assistant_shard || assistant_todo)\n\npackage assistant\n\nfunc tempHome() string { return \"\" }\n",
		"inbox_route_test.go": `package assistant

func TestInboxRoute(t *testing.T) {
	env := newTodoEnv()
	var held *todoEnv = env
	n := todoFixture
	kinds := map[string]int{todoKind: n}
	s := &Service{store: len(kinds)}
	s.seedTodos()
	s.reload()
	held.Seed()
	_ = tempHome() + sourceHelper()
	_ = newMemStore()
}
`,
		// every local that shadows a todo helper, a selector and a struct literal key named like one, and a field
		// named like a todo method
		"inbox_shadow_test.go": `package assistant

type shadowOpts struct {
	todoKind    string
	newTodoEnv  func()
	close       func()
}

func shadowResults(todoFixture int) (newTodoEnv string) { return "" }

func (todoEnv *Service) shadowRecv() { _ = todoEnv }

func shadowTypeParam[todoEnv any](v todoEnv) {}

func TestInboxShadow(t *testing.T) {
	todoKind := "local"
	var todoFixture = 2
	for newTodoEnv := range 3 { _ = newTodoEnv }
	o := shadowOpts{todoKind: todoKind + string(rune(todoFixture))}
	o.newTodoEnv()
	o.close()
	func(todoEnv int) { _ = todoEnv }(1)
}
`,
		"testkit_inbox_test.go": "package assistant\n\nfunc inboxSeed() int { return todoFixture }\n",
		"fleet_run_test.go": fleet + `
func TestFleetRun(t *testing.T) {
	_ = newTodoEnv()
	_ = fleetHelper() + tempHome()
	_ = newMemStore()
}
`,
		"fleet_helpers_test.go": fleet + "\nfunc fleetHelper() string { return \"\" }\n",
		"todo_unix_test.go": "//go:build unix && (!assistant_shard || assistant_todo)\n\npackage assistant\n\n" +
			"func TestTodoUnix(t *testing.T) { newTodoEnv().close(); _ = todoKind }\n",
	}
	got := assistantShardRefProblems(files)
	want := []string{
		"inbox_route_test.go:4 uses newTodoEnv, declared only in todo test files (todo_store_test.go)",
		"inbox_route_test.go:5 uses todoEnv, declared only in todo test files (todo_store_test.go)",
		"inbox_route_test.go:6 uses todoFixture, declared only in todo test files (todo_store_test.go)",
		"inbox_route_test.go:7 uses todoKind, declared only in todo test files (todo_store_test.go)",
		"inbox_route_test.go:9 uses .seedTodos, a field or method, declared only in todo test files (todo_store_test.go)",
		"testkit_inbox_test.go:3 uses todoFixture, declared only in todo test files (todo_store_test.go)",
		"fleet_run_test.go:6 uses newTodoEnv, declared only in todo test files (todo_store_test.go)",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(g string) bool {
			return strings.HasPrefix(g, "RULE assistant-shard-refs internal/assistant/"+w+". WHY ")
		}) {
			t.Errorf("missing problem %q in:\n%s", w, strings.Join(got, "\n"))
		}
	}
	for _, g := range got {
		untagged := !strings.Contains(g, "internal/assistant/fleet_run_test.go:")
		retag := strings.Contains(g, "internal/assistant/inbox_route_test.go:") // a testkit file takes no tag
		if !strings.Contains(g, ". FIX move ") || !strings.Contains(g, " into testkit_todo_test.go, which every shard compiles") ||
			strings.Contains(g, "`//go:build !assistant_shard || assistant_todo` if it is a todo test. ") != retag ||
			strings.Contains(g, "every shard but todo fails to compile") != untagged ||
			!strings.HasSuffix(g, ". GOOD "+assistantShardRefsGood+". "+assistantShardRefsDoc) {
			t.Errorf("message without its WHY, FIX, GOOD and doc: %s", g)
		}
	}
}
