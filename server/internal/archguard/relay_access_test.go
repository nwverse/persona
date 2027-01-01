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

// The messages that wait for conversations, what is saved with them and their lock belong to conversation/relay.Ledger
// (#43445). The assistant root package has it behind one pointer and only calls its methods: relayOwner holds it to that.
//
// testdata/relay_access.txt lists the functions of the root package that touch the types which held that state before, with
// the fields they touch. It is empty, it only gets fewer, and those types do not come back. An access is a use of a field
// as the type checker sees it, never a spelling: the code nearly always went through a local (b := &s.relays), a parameter
// (rs *relayState) or a closure's variable, and a search for s.relays found a tenth of it.
//
// RELAY_ACCESS_UPDATE=1 takes the accesses that are gone off the list. It adds none.
const (
	relayAccessList   = "relay_access.txt"
	relayAccessUpdate = "RELAY_ACCESS_UPDATE"
	relayAccessWhy    = "the relay's queue, its lock and what is saved with them have one owner, and a write from anywhere else is one it cannot order or undo"
	relayLedgerPkg    = serverModule + "/" + assistantRootPkg + "/conversation/relay"
)

var relayStateTypes = []string{"relayBook", "relayState"}

// relayOwner says how pkg, the assistant root package, has more of the relay's state than a pointer to the ledger, whose
// methods alone reach it. It returns the names of the types of relayStateTypes that pkg declares.
func relayOwner(pkg *types.Package) (declared, problems []string) {
	for _, name := range relayStateTypes {
		if pkg.Scope().Lookup(name) != nil {
			declared, problems = append(declared, name), append(problems, "declares "+name+" again")
		}
	}
	service, _ := pkg.Scope().Lookup("Service").(*types.TypeName)
	if service == nil {
		return declared, append(problems, "has no type Service: when it has moved, point this check at it")
	}
	held, _, _ := types.LookupFieldOrMethod(service.Type(), true, pkg, "relays")
	relays, ok := held.(*types.Var)
	if !ok || !relays.IsField() {
		return declared, append(problems, "has no field Service.relays: when it has moved, point this check at it")
	}
	is := types.TypeString(relays.Type(), nil)
	pointer, ok := types.Unalias(relays.Type()).(*types.Pointer)
	if !ok {
		return declared, append(problems, "Service.relays is "+is+", want a pointer to the ledger")
	}
	ledger, ok := types.Unalias(pointer.Elem()).(*types.Named)
	if !ok || ledger.Obj().Name() != "Ledger" || ledger.Obj().Pkg() == nil || ledger.Obj().Pkg().Path() != relayLedgerPkg ||
		ledger.TypeParams().Len() > 0 || ledger.TypeArgs().Len() > 0 {
		return declared, append(problems, "Service.relays is "+is+", want *"+relayLedgerPkg+".Ledger")
	}
	fields, ok := ledger.Underlying().(*types.Struct)
	if !ok {
		return declared, append(problems, "the ledger is no struct any more")
	}
	for f := range fields.Fields() {
		if f.Exported() || f.Embedded() {
			problems = append(problems, "the ledger's field "+f.Name()+" is open to every package")
		}
	}
	home := ledger.Obj().Pkg()
	for _, fn := range exportedMethods(pointer) {
		if slices.Contains([]string{"Lock", "TryLock", "Unlock", "RLock", "RUnlock"}, fn.Name()) {
			problems = append(problems, "the ledger's lock is taken by "+fn.Name()+" from outside")
		}
		for result := range fn.Signature().Results().Variables() {
			if lends(result.Type(), home) {
				problems = append(problems, "the ledger's method "+fn.Name()+" lends "+types.TypeString(result.Type(), nil))
			}
			// What the ledger hands out for others to work with (Receipts) is held to the same.
			if named, ok := types.Unalias(result.Type()).(*types.Named); ok && named.Obj().Pkg() == home {
				for _, inner := range exportedMethods(types.NewPointer(named)) {
					problems = append(problems, lentToCallbacks(named.Obj().Name()+"."+inner.Name(), inner.Signature())...)
				}
			}
		}
		problems = append(problems, lentToCallbacks(fn.Name(), fn.Signature())...)
	}
	return declared, problems
}

func exportedMethods(t types.Type) (out []*types.Func) {
	for method := range types.NewMethodSet(t).Methods() {
		if fn := method.Obj().(*types.Func); fn.Exported() {
			out = append(out, fn)
		}
	}
	return out
}

// lentToCallbacks says which functions the parameters of method take, by themselves or as the methods of an interface, that
// are given more than values: a table, a list, a pointer or another function. Such a one runs under the lock and could
// change what the ledger has, or keep it. One that is asked about a value, or told of one, is fine.
func lentToCallbacks(method string, sig *types.Signature) (problems []string) {
	check := func(name string, callback *types.Signature) {
		for i := range callback.Params().Len() {
			t := callback.Params().At(i).Type()
			if types.TypeString(t, nil) == "context.Context" || callback.Variadic() && i == callback.Params().Len()-1 { // the call makes that list
				continue
			}
			switch types.Unalias(t).Underlying().(type) {
			case *types.Map, *types.Slice, *types.Pointer, *types.Chan, *types.Signature, *types.Interface:
				problems = append(problems, "the ledger's method "+method+" gives "+name+" "+types.TypeString(t, nil)+", which it could change or keep")
			}
		}
	}
	for param := range sig.Params().Variables() {
		t := types.Unalias(param.Type())
		if list, ok := t.Underlying().(*types.Slice); ok && sig.Variadic() {
			t = types.Unalias(list.Elem())
		}
		switch u := t.Underlying().(type) {
		case *types.Signature:
			check("its callback "+param.Name(), u)
		case *types.Interface:
			if relayCollaborators[types.TypeString(t, nil)] {
				continue
			}
			for fn := range u.Methods() {
				check(param.Name()+"."+fn.Name(), fn.Signature())
			}
		}
	}
	return problems
}

// relayCollaborators are the interfaces an operation takes whose methods get more than values for a reason of their own.
var relayCollaborators = map[string]bool{
	"context.Context": true,
	// The store an answer is committed to in one transaction, and the part of it that is the to-dos'. What they get are the
	// rows of that transaction, never the queues.
	relayLedgerPkg + ".AnswerStore":  true,
	relayLedgerPkg + ".AnswerCommit": true,
	// Told the ids of the hand-overs that went with the messages, in a list made for it.
	relayLedgerPkg + ".Relocation": true,
}

// lends reports whether a value of type t is a lock, or points to something of pkg that others can change.
func lends(t types.Type, pkg *types.Package) bool {
	if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "sync" {
		return true
	}
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(p.Elem()).(*types.Named)
	return !ok || named.Obj().Pkg() == pkg || lends(named, pkg)
}

// structAccesses lists the uses in files of the fields of the package's structs called names, "<function> <field>" once
// each, sorted.
func structAccesses(pkg *types.Package, info *types.Info, files []*ast.File, names ...string) ([]string, error) {
	fields := map[types.Object]bool{}
	for _, name := range names {
		obj := pkg.Scope().Lookup(name)
		if obj == nil {
			return nil, fmt.Errorf("%s has no type %s: when it has moved, point this check at it", pkg.Path(), name)
		}
		s, ok := obj.Type().Underlying().(*types.Struct)
		if !ok {
			return nil, fmt.Errorf("%s is no struct any more", name)
		}
		for f := range s.Fields() {
			fields[f] = true
		}
	}
	found := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && fields[info.Uses[id]] {
					found[relayAccessor(d)+" "+id.Name] = true
				}
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(found)), nil
}

// relayAccessor names a declaration: a method with its receiver's type, or the first name a var declares.
func relayAccessor(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return d.Name.Name
		}
		return "(" + types.ExprString(d.Recv.List[0].Type) + ")." + d.Name.Name
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			if v, ok := spec.(*ast.ValueSpec); ok {
				return "var " + v.Names[0].Name
			}
		}
	}
	return "a declaration"
}

// parseAccessList reads testdata/<name>, "<function>: <field> <field> ..." per line, as structAccesses gives it.
func parseAccessList(name, text string) (listed []string, problems []string) {
	for n, line := range strings.Split(text, "\n") {
		if line = listLine(line); line == "" {
			continue
		}
		function, fields, ok := strings.Cut(line, ": ")
		if !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"<function>: <field> ...\"", name, n+1))
			continue
		}
		for field := range strings.FieldsSeq(fields) {
			listed = append(listed, function+" "+field)
		}
	}
	slices.Sort(listed)
	return listed, problems
}

// judgeAccessList holds the accesses of what there are to testdata/<name>, and that list to the one at the merge base (nil
// without one).
func judgeAccessList(name, what string, now, listed, base []string) (failures []string) {
	for _, access := range now {
		if _, ok := slices.BinarySearch(listed, access); !ok {
			failures = append(failures, "touches "+what+" and is not listed: "+access)
		}
	}
	for _, access := range listed {
		if _, ok := slices.BinarySearch(now, access); !ok {
			failures = append(failures, "is listed and touches it no more, take it off: "+access)
		}
	}
	if base != nil && len(listed) > len(base) {
		failures = append(failures, fmt.Sprintf("testdata/%s lists %d accesses, %d at the merge base: they only get fewer", name, len(listed), len(base)))
	}
	return failures
}

func TestRelayStateAccess(t *testing.T) {
	path := serverModule + "/" + assistantRootPkg
	root := checkedServerPackage(path)
	if root.err != nil {
		t.Fatal(root.err)
	}
	// Another build's file has no types here, so it may not name the state at all.
	for _, f := range root.other {
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && (id.Name == "relays" || slices.Contains(relayStateTypes, id.Name)) {
				t.Errorf("%s touches the relay's state in another build", root.dir.fset.Position(id.Pos()))
			}
			return true
		})
	}
	declared, owned := relayOwner(root.pkg)
	now, err := structAccesses(root.pkg, root.info, root.active, declared...)
	if err != nil {
		t.Fatal(err)
	}
	text := readTestdata(t, relayAccessList)
	allowed, problems := parseAccessList(relayAccessList, text)
	if os.Getenv(relayAccessUpdate) != "" && len(problems) == 0 {
		text = pruneAccessList(text, now)
		if err := os.WriteFile(filepath.Join("testdata", relayAccessList), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		allowed, _ = parseAccessList(relayAccessList, text)
	}
	problems = append(problems, accessesWithoutStep(relayAccessList, text)...)
	var base []string
	if text, ok := testdataAtBase(t, domainMergeBase(t), relayAccessList); ok {
		base, _ = parseAccessList(relayAccessList, text)
	}
	for _, failure := range slices.Concat(owned, problems, judgeAccessList(relayAccessList, "the relay's state", now, allowed, base)) {
		t.Error(guardDiagnostic(t.Name(), failure+". WHY "+relayAccessWhy, "make it an operation of server/internal/assistant/conversation/relay"))
	}
	functions := map[string]bool{}
	for _, access := range now {
		functions[access[:strings.LastIndex(access, " ")]] = true
	}
	t.Logf("%d functions touch the relay's state, %d accesses", len(functions), len(now))
}

// pruneAccessList takes the accesses that are not in now off the list in text and leaves its comments as they are.
func pruneAccessList(text string, now []string) string {
	var kept []string
	for line := range strings.SplitSeq(text, "\n") {
		function, fields, ok := strings.Cut(listLine(line), ": ")
		if !ok {
			kept = append(kept, line)
			continue
		}
		left := slices.DeleteFunc(strings.Fields(fields), func(field string) bool { return !slices.Contains(now, function+" "+field) })
		if len(left) == 0 {
			continue
		}
		line, why, commented := strings.Cut(line, " # ")
		line = function + ": " + strings.Join(left, " ")
		if commented {
			line += " # " + why
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// accessesWithoutStep names the functions of the list in text that do not say "# <step>: <why>", with a step the head of the
// list explains ("#   <step>: ...").
func accessesWithoutStep(name, text string) (problems []string) {
	steps := map[string]bool{}
	for n, line := range strings.Split(text, "\n") {
		if step, ok := strings.CutPrefix(line, "#   "); ok {
			step, _, _ = strings.Cut(step, ":")
			steps[step] = true
			continue
		}
		if listLine(line) == "" {
			continue
		}
		_, comment, _ := strings.Cut(line, " # ")
		if step, why, _ := strings.Cut(comment, ": "); !steps[step] || why == "" {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"# <step>: <why>\" with a step the head of the list explains", name, n+1))
		}
	}
	return problems
}

// formatRelayAccess writes accesses as the list has them, a line for each function.
func formatRelayAccess(accesses []string) string {
	var b strings.Builder
	last := ""
	for _, access := range accesses {
		at := strings.LastIndex(access, " ")
		if function := access[:at]; function != last {
			if last != "" {
				b.WriteString("\n")
			}
			b.WriteString(function + ":")
			last = function
		}
		b.WriteString(access[at:])
	}
	return b.String() + "\n"
}

func TestRelayAccessesAreFound(t *testing.T) {
	const state = `package assistant
type lock struct{}
func (*lock) Lock() {}
type relayState struct { DeploymentFailures, Queue map[string]int }
type relayBook struct { mu lock; st relayState; draining map[string]bool }
func (b *relayBook) clock() int { return 0 }
type other struct { mu lock; Queue map[string]int; st struct{ Queue int } }
type Service struct { relays relayBook; supervise other }
`
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"the field itself", `func f(s *Service) { s.relays.mu.Lock() }`, []string{"f mu"}},
		{"a local for the book", `func (s *Service) f() { b := &s.relays; b.st.DeploymentFailures = nil }`, []string{"(*Service).f DeploymentFailures", "(*Service).f st"}},
		{"two locals at once", `func f(s *Service) { b, r := &s.supervise, &s.relays; b.mu.Lock(); _ = r.draining }`, []string{"f draining"}},
		{"a local for the state", `func f(s *Service) { st := &s.relays.st; delete(st.Queue, "") }`, []string{"f Queue", "f st"}},
		{"a copy", `func f(s *Service) { next := s.relays.st; next.Queue = nil }`, []string{"f Queue", "f st"}},
		{"a parameter", `func f(rs *relayState) { rs.Queue["a"] = 1 }`, []string{"f Queue"}},
		{"a closure's variable", `func f(s *Service) { b := &s.relays; func() { b.mu.Lock() }() }`, []string{"f mu"}},
		{"another function's result", `func g(s *Service) *relayBook { return &s.relays }
func f(s *Service) { g(s).mu.Lock() }`, []string{"f mu"}},
		{"a literal", `func f() any { return relayState{Queue: nil} }`, []string{"f Queue"}},
		{"another name for the type", `type again = relayState
type shape relayState
func f(a again, b shape) { a.Queue, b.DeploymentFailures = nil, nil }`, []string{"f DeploymentFailures", "f Queue"}},
		{"a package variable", `var kept = func(b *relayBook) { b.mu.Lock() }`, []string{"var kept mu"}},
		{"the book's own methods", `func f(s *Service) int { return s.relays.clock() }`, nil},
		{"other types with the same names", `func f(s *Service) { b := &s.supervise; b.mu.Lock(); b.Queue = nil; b.st.Queue++ }`, nil},
		{"words", `func f() string { return "s.relays.mu" } // s.relays.st.Queue`, nil},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "planted.go", state+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		pkg, err := new(types.Config).Check("assistant", fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got, err := structAccesses(pkg, info, []*ast.File{f}, relayStateTypes...); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: found %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

// planted type-checks src as the package at path, with deps to import.
func planted(t *testing.T, path, src string, deps map[string]*types.Package) *types.Package {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "planted.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := (&types.Config{Importer: plantedPackages(deps)}).Check(path, fset, []*ast.File{f}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

type plantedPackages map[string]*types.Package

func (i plantedPackages) Import(path string) (*types.Package, error) {
	if pkg := i[path]; pkg != nil {
		return pkg, nil
	}
	return nil, fmt.Errorf("no package %s", path)
}

func TestRelayOwner(t *testing.T) {
	sync := planted(t, "sync", `package sync
type Mutex struct{}
func (*Mutex) Lock() {}
type Locker interface{ Lock() }`, nil)
	const ledger = `type Ledger struct { mu sync.Mutex; queue map[string]int }
func (b *Ledger) Count(id string) int { return b.queue[id] }
func (b *Ledger) Pass() *Mark { return nil }
`
	const service = `type Service struct{ relays *relay.Ledger }`
	for _, tc := range []struct {
		name, ledger, service string
		want                  int
	}{
		{"a pointer to the ledger", ledger, service, 0},
		{"another name for it", ledger, `type book = relay.Ledger; type Service struct{ relays *book }`, 0},
		{"the old types", ledger, `type relayState struct{}; type relayBook struct{}; ` + service, 2},
		{"an old name for the ledger", ledger, `type relayBook = relay.Ledger; type Service struct{ relays *relayBook }`, 1},
		{"no Service", ledger, `var _ relay.Ledger`, 1},
		{"no field", ledger, `type Service struct{ queue *relay.Ledger }`, 1},
		{"a copy", ledger, `type Service struct{ relays relay.Ledger }`, 1},
		{"a type of its own", ledger, `type Ledger struct{ q relay.Ledger }; type Service struct{ relays *Ledger }`, 1},
		{"another type of the package", ledger, `type Service struct{ relays *relay.Mark }`, 1},
		{"a generic one", `type Ledger[T any] struct{ mu sync.Mutex }`, `type Service struct{ relays *relay.Ledger[int] }`, 1},
		{"an exported map", `type Ledger struct{ Queue map[string]int; mu sync.Mutex }`, service, 1},
		{"an embedded lock", `type Ledger struct{ sync.Mutex }`, service, 2},
		{"a lock lent", ledger + `func (b *Ledger) Mu() *sync.Mutex { return &b.mu }`, service, 1},
		{"a lock lent as an interface", ledger + `func (b *Ledger) Mu() sync.Locker { return &b.mu }`, service, 1},
		{"asked about a value", ledger + `func (b *Ledger) Retract(id string, valid func(id string, m Mark) bool, now func() int) {}
type Cards interface{ Live(to string, m Mark) string }
func (b *Ledger) Route(to string, cards Cards) {}`, service, 0},
		{"a table lent to a callback", ledger + `func (b *Ledger) Change(change func(queue map[string]int) bool) error { return nil }`, service, 1},
		{"a table under a name of its own", ledger + `type table map[string]int
type change func(table)
func (b *Ledger) Change(do change) {}`, service, 1},
		{"a list and a pointer lent", ledger + `func (b *Ledger) Each(do ...func(queue []Mark, first *Mark)) {}`, service, 2},
		{"a table lent to an interface", ledger + `type Taking interface{ Take(m Mark) bool; Enter(entries map[string]int) }
func (b *Ledger) Take(w Taking) {}`, service, 1},
		{"a callback that gets another", ledger + `func (b *Ledger) Under(do func(save func() error)) {}`, service, 1},
		{"a table lent by what is handed out", ledger + `type Receipts struct{}
func (Receipts) Register(change func(entries map[string]bool) bool) {}
func (b *Ledger) Receipts() Receipts { return Receipts{} }`, service, 1},
		{"a map lent by its address", ledger + `func (b *Ledger) Queue() *map[string]int { return &b.queue }`, service, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := planted(t, "other", "package other\ntype Mark struct{}", nil)
			relay := planted(t, relayLedgerPkg, "package relay\nimport (\"sync\"; \"other\")\ntype Mark = other.Mark\nvar _ sync.Mutex\n"+tc.ledger, map[string]*types.Package{"sync": sync, "other": other})
			root := planted(t, serverModule+"/"+assistantRootPkg, "package assistant\nimport \""+relayLedgerPkg+"\"\n"+tc.service, map[string]*types.Package{relayLedgerPkg: relay})
			if _, problems := relayOwner(root); len(problems) != tc.want {
				t.Errorf("problems = %q, want %d", problems, tc.want)
			}
		})
	}
}

func TestRelayAccessListOnlyShrinks(t *testing.T) {
	list := func(text string) []string {
		listed, problems := parseAccessList(relayAccessList, text)
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return listed
	}
	base := list("f: Queue mu # why\n\n# a comment\ng: mu")
	if text := formatRelayAccess(base); !slices.Equal(list(text), base) {
		t.Fatalf("written and read again: %q", text)
	}
	for _, tc := range []struct {
		name        string
		now, listed string
		failures    int
	}{
		{"as listed", "f: Queue mu\ng: mu", "f: Queue mu\ng: mu", 0},
		{"one gone", "g: mu", "g: mu", 0},
		{"one gone, still listed", "g: mu", "f: Queue mu\ng: mu", 2},
		{"another function", "f: Queue mu\ng: mu\nh: mu", "f: Queue mu\ng: mu", 1},
		{"another field of a listed function", "f: DeploymentFailures Queue mu\ng: mu", "f: Queue mu\ng: mu", 1},
		{"a longer list", "f: Queue mu\ng: mu\nh: mu", "f: Queue mu\ng: mu\nh: mu", 1},
	} {
		if got := judgeAccessList(relayAccessList, "the relay's state", list(tc.now), list(tc.listed), base); len(got) != tc.failures {
			t.Errorf("%s: %q, want %d failures", tc.name, got, tc.failures)
		}
	}
	if _, problems := parseAccessList(relayAccessList, "f Queue"); len(problems) != 1 {
		t.Errorf("problems = %q", problems)
	}
	const steps = "# Head\n#   state: goes last\n\nf: Queue mu # state: saves\ng: mu # state: loads\n"
	if got, want := pruneAccessList(steps, []string{"f mu"}), "# Head\n#   state: goes last\n\nf: mu # state: saves\n"; got != want {
		t.Errorf("pruned: %q, want %q", got, want)
	}
	if problems := accessesWithoutStep(relayAccessList, steps); len(problems) > 0 {
		t.Errorf("problems = %q", problems)
	}
	if problems := accessesWithoutStep(relayAccessList, steps+"h: mu\ni: mu # state\nj: mu # later: loads\n"); len(problems) != 3 {
		t.Errorf("problems = %q, want one for each of h, i and j", problems)
	}
}
