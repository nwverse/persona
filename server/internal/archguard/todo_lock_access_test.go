package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The assistant root owns the to-do book through a single *task/book.Book (Service.workBook). The lock field
// Book.mu orders the in-memory rows against store writes. Direct uses of that field object from the root package
// are the sites the owner cannot order; after the book move there must be none, and testdata/todo_lock_access.txt is
// an empty file. The guard resolves the field object from the imported Book declaration, never from a root type.
const (
	todoLockList   = "todo_lock_access.txt"
	todoLockUpdate = "TODO_LOCK_ACCESS_UPDATE"
	todoLockWhy    = "Book.mu is the one lock that orders the in-memory todo book against its store writes; the owner is task/book, and the root must call named Book operations rather than take the lock"
	bookImportPath = "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// todoLockFields are the state fields the owner must keep private. The scan checks mu; the whole set is asserted so a
// later rename cannot expose the row map, write lock, review lock or approval lock through a similarly named field.
var todoLockFields = []string{"mu", "writing", "rows", "reviewWriting", "planApprovalMu"}

// bookOwner resolves task/book.Book and its private state fields from the root package's import graph.
func bookOwner(root *types.Package) (*types.Struct, *types.Var, error) {
	if root == nil {
		return nil, nil, fmt.Errorf("assistant root package did not type-check")
	}
	var bookPkg *types.Package
	for _, imp := range root.Imports() {
		if imp.Path() == bookImportPath {
			bookPkg = imp
			break
		}
	}
	if bookPkg == nil {
		return nil, nil, fmt.Errorf("root does not import %s: the book owner is missing", bookImportPath)
	}
	obj := bookPkg.Scope().Lookup("Book")
	if obj == nil {
		return nil, nil, fmt.Errorf("%s has no type Book", bookImportPath)
	}
	named, ok := obj.Type().(*types.Named)
	if !ok {
		return nil, nil, fmt.Errorf("%s.Book is not a named struct", bookImportPath)
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return nil, nil, fmt.Errorf("%s.Book is not a struct", bookImportPath)
	}
	var mu *types.Var
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		for _, want := range todoLockFields {
			if f.Name() == want {
				if f.Exported() {
					return nil, nil, fmt.Errorf("Book.%s is exported; the owner state must be private", want)
				}
				if want == "mu" {
					mu = f
				}
			}
		}
	}
	if mu == nil {
		return nil, nil, fmt.Errorf("Book.mu field is missing")
	}
	for _, want := range todoLockFields {
		if field(st, want) == nil {
			return nil, nil, fmt.Errorf("Book.%s field is missing", want)
		}
	}
	// The root Service must reach the owner through exactly one field, a pointer to Book or an atomic one.
	svc := root.Scope().Lookup("Service")
	if svc == nil {
		return nil, nil, fmt.Errorf("root package has no Service type")
	}
	s, ok := svc.Type().Underlying().(*types.Struct)
	if !ok {
		return nil, nil, fmt.Errorf("root Service is not a struct")
	}
	workBookCount := 0
	for i := 0; i < s.NumFields(); i++ {
		f := s.Field(i)
		if f.Name() != "workBook" {
			continue
		}
		workBookCount++
		named, ok := pointee(f.Type()).(*types.Named)
		if !ok || named.Obj().Pkg() != bookPkg || named.Obj().Name() != "Book" {
			return nil, nil, fmt.Errorf("Service.workBook must be a pointer or an atomic.Pointer to %s.Book, got %s", bookImportPath, f.Type())
		}
	}
	if workBookCount != 1 {
		return nil, nil, fmt.Errorf("Service must have exactly one workBook field, found %d", workBookCount)
	}
	return st, mu, nil
}

// pointee is what t points to, as *T or as atomic.Pointer[T]; nil for any other type.
func pointee(t types.Type) types.Type {
	switch t := t.(type) {
	case *types.Pointer:
		return t.Elem()
	case *types.Named:
		if o := t.Obj(); o.Pkg() != nil && o.Pkg().Path() == "sync/atomic" && o.Name() == "Pointer" && t.TypeArgs().Len() == 1 {
			return t.TypeArgs().At(0)
		}
	}
	return nil
}

func field(st *types.Struct, name string) *types.Var {
	for i := 0; i < st.NumFields(); i++ {
		if f := st.Field(i); f.Name() == name {
			return f
		}
	}
	return nil
}

// todoLockAccesses lists the root functions that name the Book.mu field object.
func todoLockAccesses(info *types.Info, files []*ast.File, mu *types.Var) []string {
	found := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && info.Uses[id] == mu {
					found[relayAccessor(d)+" mu"] = true
				}
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// parseTodoLockAccess reads the list, "<function>: mu" per line.
func parseTodoLockAccess(text string) (listed []string, problems []string) {
	for n, line := range strings.Split(text, "\n") {
		if line = listLine(line); line == "" {
			continue
		}
		function, fields, ok := strings.Cut(line, ": ")
		if !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"<function>: mu\"", todoLockList, n+1))
			continue
		}
		for field := range strings.FieldsSeq(fields) {
			listed = append(listed, function+" "+field)
		}
	}
	slices.Sort(listed)
	return listed, problems
}

func todoLockFnName(access string) string {
	if at := strings.LastIndex(access, " "); at >= 0 {
		return access[:at]
	}
	return access
}

func todoLockDeclarations(files []*ast.File) []string {
	decls := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			decls[relayAccessor(d)] = true
		}
	}
	return slices.Sorted(maps.Keys(decls))
}

// judgeTodoLockAccess keeps the merge-base shrink rule. The current owner move requires both the live scan and the
// listed file to be empty; the count/rename checks remain for the comparison with the base list.
func judgeTodoLockAccess(now, listed, base, decls []string) (failures []string) {
	for _, access := range now {
		if _, ok := slices.BinarySearch(listed, access); !ok {
			failures = append(failures, "takes the todo book's lock and is not listed: "+access)
		}
	}
	for _, access := range listed {
		if _, ok := slices.BinarySearch(now, access); !ok {
			failures = append(failures, "is listed and takes the lock no more, take it off: "+access)
		}
	}
	if base == nil {
		return failures
	}
	if len(listed) > len(base) {
		failures = append(failures, fmt.Sprintf("testdata/%s lists %d functions, %d at the merge base: the count only gets fewer", todoLockList, len(listed), len(base)))
	}
	declSet := map[string]bool{}
	for _, d := range decls {
		declSet[d] = true
	}
	baseFns := map[string]bool{}
	for _, access := range base {
		baseFns[todoLockFnName(access)] = true
	}
	var renamed []string
	for _, access := range listed {
		fn := todoLockFnName(access)
		if baseFns[fn] || strings.HasPrefix(fn, "(*Book).") || strings.HasPrefix(fn, "(Book).") {
			continue
		}
		renamed = append(renamed, fn)
	}
	slices.Sort(renamed)
	var gone []string
	for fn := range baseFns {
		if !declSet[fn] {
			gone = append(gone, fn)
		}
	}
	slices.Sort(gone)
	if len(renamed) > len(gone) {
		failures = append(failures, fmt.Sprintf("new todo-lock name(s) not at the merge base and not a Book method: %s; %d base function(s) are gone (%s), at most %d rename(s) allowed", strings.Join(renamed, ", "), len(gone), strings.Join(gone, ", "), len(gone)))
	}
	return failures
}

func TestTodoLockAccess(t *testing.T) {
	path := serverModule + "/" + assistantRootPkg
	root := checkedServerPackage(path)
	if root.err != nil {
		t.Fatal(root.err)
	}
	// Another build's file has no types here and must not name the deleted root type.
	for _, f := range root.other {
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "todoBook" {
				t.Errorf("%s names the deleted root todoBook type in another build file", root.dir.fset.Position(id.Pos()))
			}
			return true
		})
	}
	_, mu, err := bookOwner(root.pkg)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range taskWorkOwnerChecks(root.pkg) {
		t.Error(guardDiagnostic(t.Name(), failure+". WHY the work owner is task/work.State reached only through Service.tasks.work",
			"call the named task/work.State operations; keep its fields private and the single pointer field"))
	}
	now := todoLockAccesses(root.info, root.active, mu)
	text := readTestdata(t, todoLockList)
	listed, problems := parseTodoLockAccess(text)
	if os.Getenv(todoLockUpdate) != "" && len(problems) == 0 {
		head, _, _ := strings.Cut(text, "\n\n")
		listed = slices.DeleteFunc(listed, func(access string) bool { return !slices.Contains(now, access) })
		if err := os.WriteFile(filepath.Join("testdata", todoLockList), []byte(head+"\n\n"+formatRelayAccess(listed)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var base []string
	if text, ok := testdataAtBase(t, domainMergeBase(t), todoLockList); ok {
		base, _ = parseTodoLockAccess(text)
	}
	decls := todoLockDeclarations(root.active)
	for _, failure := range slices.Concat(problems, judgeTodoLockAccess(now, listed, base, decls)) {
		t.Error(guardDiagnostic(t.Name(), failure+". WHY "+todoLockWhy,
			"call a named task/book.Book operation; the root must not name Book.mu and the list must stay empty"))
	}
	if len(now) != 0 {
		t.Errorf("the root still names Book.mu in %d function(s); the owner move requires zero direct lock access", len(now))
	}
	if strings.TrimSpace(text) != "" {
		t.Errorf("testdata/%s must be empty after the book move, found %d listed line(s)", todoLockList, len(listed))
	}
	t.Logf("%d functions name Book.mu", len(now))
}

// workImportPath is the task-work owner package (#43445, #43790). The root reaches its State through exactly one
// Service.tasks.work pointer; the State fields that hold T, C, the sends leaf lock, reviews and the task maps
// stay private. Service.work (agents_work.go's workBook) is a different field and must not be confused with it.
const workImportPath = "github.com/nwverse/persona/server/internal/assistant/task/work"

var workPrivateFields = []string{"mu", "completionMu", "sendsSaving", "reviews", "working", "receipted", "sendsOut"}

// workStateNamed resolves task/work.State from the root package's import graph.
func workStateNamed(root *types.Package) (*types.Named, *types.Package, error) {
	var workPkg *types.Package
	for _, imp := range root.Imports() {
		if imp.Path() == workImportPath {
			workPkg = imp
			break
		}
	}
	if workPkg == nil {
		return nil, nil, fmt.Errorf("root does not import %s: the work owner is missing", workImportPath)
	}
	obj := workPkg.Scope().Lookup("State")
	if obj == nil {
		return nil, workPkg, fmt.Errorf("%s has no type State", workImportPath)
	}
	named, ok := obj.Type().(*types.Named)
	if !ok {
		return nil, workPkg, fmt.Errorf("%s.State is not a named struct", workImportPath)
	}
	return named, workPkg, nil
}

// taskWorkOwnerChecks verifies the single assembly path and the private State fields. It returns every violation so a
// planted package can exercise each counterexample independently.
func taskWorkOwnerChecks(root *types.Package) []string {
	var failures []string
	if obj := root.Scope().Lookup("tasksState"); obj != nil {
		failures = append(failures, "the root still declares the old tasksState type; the owner is task/work.State")
	}
	svcObj := root.Scope().Lookup("Service")
	if svcObj == nil {
		return append(failures, "root package has no Service type")
	}
	svcNamed, ok := svcObj.Type().(*types.Named)
	if !ok {
		return append(failures, "root Service is not a named struct")
	}
	svcSt, ok := svcNamed.Underlying().(*types.Struct)
	if !ok {
		return append(failures, "root Service is not a struct")
	}
	tsField := field(svcSt, "tasks")
	if tsField == nil {
		return append(failures, "Service.tasks (taskServices) field is missing")
	}
	tsNamed, ok := tsField.Type().(*types.Named)
	if !ok {
		failures = append(failures, "Service.tasks must hold the root taskServices struct")
		return failures
	}
	if tsNamed.Obj().Pkg() != root || tsNamed.Obj().Name() != "taskServices" {
		failures = append(failures, "Service.tasks must hold the root taskServices struct")
	}
	tsSt, ok := tsNamed.Underlying().(*types.Struct)
	if !ok {
		failures = append(failures, "Service.tasks must hold the root taskServices struct")
		return failures
	}
	workCount := 0
	for i := 0; i < tsSt.NumFields(); i++ {
		f := tsSt.Field(i)
		if named, ok := f.Type().(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == workImportPath && named.Obj().Name() == "State" {
			failures = append(failures, fmt.Sprintf("Service.tasks.%s is a value copy of work.State; the owner field must be a *work.State pointer", f.Name()))
			continue
		}
		named, isState := pointee(f.Type()).(*types.Named)
		if !isState || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != workImportPath || named.Obj().Name() != "State" {
			continue
		}
		workCount++
		if f.Name() != "work" {
			failures = append(failures, fmt.Sprintf("Service.tasks.%s is a work.State pointer; only the work field may hold it", f.Name()))
		}
	}
	if workCount != 1 {
		failures = append(failures, fmt.Sprintf("Service.tasks must hold exactly one *work.State field named work, found %d", workCount))
	}
	if work := field(svcSt, "work"); work != nil {
		if named, isState := pointee(work.Type()).(*types.Named); isState && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == workImportPath && named.Obj().Name() == "State" {
			failures = append(failures, "Service.work is the agents_work workBook field, not the task/work.State owner; the only owner path is Service.tasks.work")
		}
	}
	stateNamed, _, err := workStateNamed(root)
	if err != nil {
		failures = append(failures, err.Error())
		return failures
	}
	stateSt, ok := stateNamed.Underlying().(*types.Struct)
	if !ok {
		failures = append(failures, "work.State is not a struct")
		return failures
	}
	for _, want := range workPrivateFields {
		f := field(stateSt, want)
		if f == nil {
			exported := strings.ToUpper(want[:1]) + want[1:]
			if ef := field(stateSt, exported); ef != nil && ef.Exported() {
				failures = append(failures, fmt.Sprintf("work.State.%s is exported; the owner state must be private", exported))
				continue
			}
			failures = append(failures, fmt.Sprintf("work.State.%s field is missing", want))
			continue
		}
		if f.Exported() {
			failures = append(failures, fmt.Sprintf("work.State.%s is exported; the owner state must be private", want))
		}
	}
	return failures
}

func TestTodoLockAccessesAreFound(t *testing.T) {
	const book = `package book
type lock struct{}
func (*lock) Lock() {}
func (*lock) RLock() {}
type Book struct { mu lock }
`
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"the field itself", `func f(b *Book) { b.mu.Lock() }`, []string{"f mu"}},
		{"a local for the book", `func f(b *Book) { x := b; x.mu.Lock() }`, []string{"f mu"}},
		{"a local for the lock", `func f(b *Book) { m := &b.mu; m.Lock() }`, []string{"f mu"}},
		{"two locals at once", `func f(b, o *Book) { b.mu.Lock(); o.mu.Lock() }`, []string{"f mu"}},
		{"a closure variable", `func f(b *Book) { func() { b.mu.Lock() }() }`, []string{"f mu"}},
		{"a helper returning the book", `func g() *Book { return nil }
func f() { g().mu.Lock() }`, []string{"f mu"}},
		{"a helper returning the lock", `func g(b *Book) *lock { return &b.mu }
func f(b *Book) { g(b).Lock() }`, []string{"g mu"}},
		{"the lock passed on", `func f(b *Book) { use(&b.mu) }
func use(l *lock) { l.Lock() }`, []string{"f mu"}},
		{"an embedded book", `type wrap struct{ Book }
func f(w *wrap) { w.mu.Lock() }`, []string{"f mu"}},
		{"an alias for the type", `type again = Book
func f(b again) { b.mu.Lock() }`, []string{"f mu"}},
		{"a defined type over it", `type shape Book
func f(b shape) { b.mu.Lock() }`, []string{"f mu"}},
		{"a package variable closure", `var kept = func(b *Book) { b.mu.Lock() }`, []string{"var kept mu"}},
		{"another type's lock", `type other struct{ mu lock }
func f(o *other) { o.mu.Lock() }`, nil},
		{"a same-named field elsewhere", `type other struct{ mu lock }
func f(o *other) { o.mu.Lock() }`, nil},
		{"the writing mutex by another name", `func f(b *Book) { _ = b }`, nil},
		{"words", `func f() string { return "b.mu.Lock()" } // b.mu.Lock()`, nil},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "planted.go", book+"\n"+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		pkg, err := new(types.Config).Check("book", fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		st := pkg.Scope().Lookup("Book").Type().Underlying().(*types.Struct)
		mu := st.Field(0)
		got := todoLockAccesses(info, []*ast.File{f}, mu)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: found %q, want %q", tc.name, got, tc.want)
		}
	}

	// The task/work owner shape: one pointer path, private State fields, no revived tasksState.
	const stateFields = "mu int\n\tcompletionMu int\n\tsendsSaving int\n\treviews int\n\tworking map[string]int\n\treceipted map[string]int\n\tsendsOut map[[2]string]int\n"
	rootClean := "type taskServices struct{ work *work.State }\ntype workBook struct{}\n" +
		"type Service struct { tasks taskServices; work workBook }\n"
	for _, tc := range []struct {
		name     string
		workSrc  string
		rootSrc  string
		wantText string
	}{
		{"the owner shape is accepted", "type State struct {\n" + stateFields + "}\n", rootClean, ""},
		{"an exported field is refused", "type State struct { Mu int\n\t" + stateFields[len("mu int\n\t"):] + "}\n", rootClean, "Mu is exported"},
		{"a missing field is refused", "type State struct {\n" + strings.Replace(stateFields, "\treviews int\n", "", 1) + "}\n", rootClean, "reviews field is missing"},
		{"a value copy is refused", "type State struct {\n" + stateFields + "}\n", strings.Replace(rootClean, "work *work.State", "work work.State", 1), "value copy"},
		{"a revived tasksState is refused", "type State struct {\n" + stateFields + "}\n", rootClean + "type tasksState struct{}\n", "old tasksState"},
		{"Service.work must stay the other book", "type State struct {\n" + stateFields + "}\n",
			"type taskServices struct{ work *work.State }\ntype Service struct { tasks taskServices; work *work.State }\n",
			"Service.work is the agents_work workBook field"},
	} {
		got := plantedWorkOwnerFailures(t, tc.workSrc, tc.rootSrc)
		if tc.wantText == "" {
			if len(got) != 0 {
				t.Errorf("%s: unexpected failures %q", tc.name, got)
			}
			continue
		}
		if !slices.ContainsFunc(got, func(f string) bool { return strings.Contains(f, tc.wantText) }) {
			t.Errorf("%s: failures %q do not contain %q", tc.name, got, tc.wantText)
		}
	}
}

// workOwnerImporter supplies the planted task/work package to a root package check.
type workOwnerImporter struct{ work *types.Package }

func (i workOwnerImporter) Import(path string) (*types.Package, error) {
	if path == workImportPath {
		return i.work, nil
	}
	return nil, fmt.Errorf("unexpected import %s", path)
}

// plantedWorkOwnerFailures type-checks a synthetic task/work package and root package and runs the owner checks.
func plantedWorkOwnerFailures(t *testing.T, workSrc, rootSrc string) []string {
	t.Helper()
	fset := token.NewFileSet()
	parse := func(name, src string) *ast.File {
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	workFile := parse("state.go", "package work\n"+workSrc)
	workInfo := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	workPkg, err := new(types.Config).Check(workImportPath, fset, []*ast.File{workFile}, workInfo)
	if err != nil {
		t.Fatal(err)
	}
	rootFile := parse("root.go", "package assistant\nimport work \""+workImportPath+"\"\n"+rootSrc)
	rootInfo := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	rootPkg, err := (&types.Config{Importer: workOwnerImporter{work: workPkg}}).Check(
		"assistant", fset, []*ast.File{rootFile}, rootInfo)
	if err != nil {
		t.Fatal(err)
	}
	return taskWorkOwnerChecks(rootPkg)
}

func TestTodoLockAccessListOnlyShrinks(t *testing.T) {
	list := func(text string) []string {
		listed, problems := parseTodoLockAccess(text)
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return listed
	}
	base := list("f: mu # why\n\n# a comment\ng: mu")
	if text := formatRelayAccess(base); !slices.Equal(list(text), base) {
		t.Fatalf("written and read again: %q", text)
	}
	for _, tc := range []struct {
		name        string
		now, listed string
		base        []string
		decls       []string
		failures    int
	}{
		{"as listed", "f: mu\ng: mu", "f: mu\ng: mu", base, []string{"f", "g"}, 0},
		{"one gone", "g: mu", "g: mu", base, []string{"f", "g"}, 0},
		{"one gone, still listed", "g: mu", "f: mu\ng: mu", base, []string{"f", "g"}, 1},
		{"another function", "f: mu\ng: mu\nh: mu", "f: mu\ng: mu", base, []string{"f", "g", "h"}, 1},
		{"listed grows past the merge base", "f: mu\ng: mu\nh: mu", "f: mu\ng: mu\nh: mu", base, []string{"f", "g", "h"}, 2},
		{"base absent, exact match", "f: mu", "f: mu", nil, []string{"f"}, 0},
		{"old declaration gone, renamed", "new: mu", "new: mu", list("old: mu"), []string{"new"}, 0},
		{"old still declared, unrelated new", "h: mu", "h: mu", list("g: mu"), []string{"g", "h"}, 1},
		{"Book method allowed, two old gone", "(*Book).m: mu", "(*Book).m: mu", list("g1: mu\ng2: mu"), []string{"(*Book).m"}, 0},
		{"Book method but count grows", "g: mu\n(*Book).m: mu", "g: mu\n(*Book).m: mu", list("g: mu"), []string{"g", "(*Book).m"}, 1},
		{"one gone funds one rename", "newA: mu\nnewB: mu\nkeep: mu", "newA: mu\nnewB: mu\nkeep: mu", list("gone1: mu\nkeep: mu\ndrop1: mu"), []string{"keep", "drop1", "newA", "newB"}, 1},
	} {
		if got := len(judgeTodoLockAccess(list(tc.now), list(tc.listed), tc.base, tc.decls)); got != tc.failures {
			t.Errorf("%s: %q, want %d failures", tc.name, list(tc.now), tc.failures)
		}
	}
	if _, problems := parseTodoLockAccess("f mu"); len(problems) != 1 {
		t.Errorf("problems = %v", problems)
	}
}
