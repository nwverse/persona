package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The assistant root keeps a set of small per-feature state books. Each entry in testdata/single_owner_state.txt names
// the owner type (Service or the root fleetBook) and field, then the only production files allowed to read or write
// that field. A move must shrink the list; a field that disappeared leaves no row, and a file that no longer touches
// its field is stale. The field object is resolved through the type graph, so a same-named field on another type is
// not counted. See PLAN-5 C5 (#43445, #43790).
const (
	singleOwnerStateList = "single_owner_state.txt"
	singleOwnerWhy       = "the field has one owner file set; move the access with the owner or keep the field in the file that owns it"
)

// singleOwnerRow is one "<Owner>.<field>: file.go ..." list line.
type singleOwnerRow struct {
	owner string
	field string
	files []string
}

func parseSingleOwnerState(text string) (rows []singleOwnerRow, problems []string) {
	seen := map[string]bool{}
	for n, raw := range strings.Split(text, "\n") {
		line := listLine(raw)
		if line == "" {
			continue
		}
		left, filesText, ok := strings.Cut(line, ":")
		if !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"Owner.field: file.go ...\"", singleOwnerStateList, n+1))
			continue
		}
		owner, field, ok := strings.Cut(left, ".")
		if !ok || owner == "" || field == "" {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"Service.field\" or \"fleetBook.field\" before the colon", singleOwnerStateList, n+1))
			continue
		}
		if owner != "Service" && owner != "fleetBook" {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: owner must be Service or fleetBook, got %q", singleOwnerStateList, n+1, owner))
			continue
		}
		files := strings.Fields(filesText)
		if len(files) == 0 {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: %s.%s lists no files", singleOwnerStateList, n+1, owner, field))
			continue
		}
		for _, f := range files {
			if filepath.Base(f) != f || !strings.HasSuffix(f, ".go") {
				problems = append(problems, fmt.Sprintf("testdata/%s:%d: %s must be a bare .go file name, got %q", singleOwnerStateList, n+1, owner, f))
			}
		}
		key := owner + "." + field
		if seen[key] {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: duplicate row %s", singleOwnerStateList, n+1, key))
			continue
		}
		seen[key] = true
		slices.Sort(files)
		rows = append(rows, singleOwnerRow{owner: owner, field: field, files: files})
	}
	return rows, problems
}

// singleOwnerNamed resolves the owner named type.
func singleOwnerNamed(pkg *types.Package, owner string) (*types.Named, error) {
	obj := pkg.Scope().Lookup(owner)
	if obj == nil {
		return nil, fmt.Errorf("root package has no %s type", owner)
	}
	named, ok := obj.Type().(*types.Named)
	if !ok {
		return nil, fmt.Errorf("%s is not a named struct", owner)
	}
	if _, ok := named.Underlying().(*types.Struct); !ok {
		return nil, fmt.Errorf("%s is not a struct", owner)
	}
	return named, nil
}

// singleOwnerField resolves a direct or promoted field Var; nil when absent or a method.
func singleOwnerField(named *types.Named, pkg *types.Package, field string) *types.Var {
	obj, _, _ := types.LookupFieldOrMethod(named, true, pkg, field)
	v, ok := obj.(*types.Var)
	if !ok {
		return nil
	}
	return v
}

// singleOwnerAccessFiles maps file basenames to whether they name the exact field object.
func singleOwnerAccessFiles(info *types.Info, files []*ast.File, fset *token.FileSet, obj types.Object) map[string]bool {
	found := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || info.Uses[id] != obj {
					return true
				}
				found[filepath.Base(fset.Position(id.Pos()).Filename)] = true
				return true
			})
		}
	}
	return found
}

// judgeSingleOwnerRows compares the listed files with the actual access files. missing holds keys whose field no
// longer exists; access is keyed by "Owner.field".
func judgeSingleOwnerRows(rows []singleOwnerRow, missing map[string]bool, access map[string]map[string]bool) []string {
	var failures []string
	for _, row := range rows {
		key := row.owner + "." + row.field
		if missing[key] {
			failures = append(failures, fmt.Sprintf("lists %s, which the %s struct no longer has; remove the row", key, row.owner))
			continue
		}
		actual := access[key]
		for _, listed := range row.files {
			if !actual[listed] {
				failures = append(failures, fmt.Sprintf("lists %s in %s, which no longer accesses %s", listed, key, key))
			}
		}
		var extra []string
		for f := range actual {
			if !slices.Contains(row.files, f) {
				extra = append(extra, f)
			}
		}
		slices.Sort(extra)
		for _, f := range extra {
			failures = append(failures, fmt.Sprintf("%s accesses %s in %s, which is not listed; move the access with its owner or list the file", f, key, f))
		}
	}
	return failures
}

func TestSingleOwnerStateAccess(t *testing.T) {
	root := checkedServerPackage(serverModule + "/" + assistantRootPkg)
	if root.err != nil {
		t.Fatal(root.err)
	}
	text, err := os.ReadFile(filepath.Join("testdata", singleOwnerStateList))
	if err != nil {
		t.Fatal(err)
	}
	rows, problems := parseSingleOwnerState(string(text))
	for _, problem := range problems {
		t.Error(guardDiagnostic(t.Name(), problem, singleOwnerWhy))
	}
	svc, err := singleOwnerNamed(root.pkg, "Service")
	if err != nil {
		t.Fatal(err)
	}
	var fleet *types.Named
	for _, row := range rows {
		if row.owner != "fleetBook" {
			continue
		}
		if fleet == nil {
			fleet, err = singleOwnerNamed(root.pkg, "fleetBook")
			if err != nil {
				t.Fatal(err)
			}
		}
		break
	}
	missing := map[string]bool{}
	access := map[string]map[string]bool{}
	for _, row := range rows {
		named := svc
		if row.owner == "fleetBook" {
			named = fleet
		}
		key := row.owner + "." + row.field
		obj := singleOwnerField(named, root.pkg, row.field)
		if obj == nil {
			missing[key] = true
			continue
		}
		access[key] = singleOwnerAccessFiles(root.info, root.active, root.dir.fset, obj)
	}
	for _, failure := range judgeSingleOwnerRows(rows, missing, access) {
		t.Error(guardDiagnostic(t.Name(), failure, singleOwnerWhy))
	}
}

// checkSingleOwnerSource type-checks two synthetic files as package assistant and returns the parsed rows' findings.
func checkSingleOwnerSource(t *testing.T, src map[string]string, listed string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var files []*ast.File
	for name, body := range src {
		f, err := parser.ParseFile(fset, name, "package assistant\n"+body, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	pkg, err := new(types.Config).Check("github.com/nwverse/persona/server/internal/assistant", fset, files, info)
	if err != nil {
		t.Fatal(err)
	}
	rows, problems := parseSingleOwnerState(listed)
	if len(problems) != 0 {
		t.Fatalf("invalid list: %v", problems)
	}
	named := map[string]*types.Named{}
	for _, row := range rows {
		if _, ok := named[row.owner]; ok {
			continue
		}
		obj := pkg.Scope().Lookup(row.owner)
		if obj == nil {
			continue // every row of that owner is reported missing below
		}
		n, ok := obj.Type().(*types.Named)
		if !ok {
			continue
		}
		named[row.owner] = n
	}
	missing := map[string]bool{}
	access := map[string]map[string]bool{}
	for _, row := range rows {
		key := row.owner + "." + row.field
		owner := named[row.owner]
		if owner == nil {
			missing[key] = true
			continue
		}
		obj := singleOwnerField(owner, pkg, row.field)
		if obj == nil {
			missing[key] = true
			continue
		}
		access[key] = singleOwnerAccessFiles(info, files, fset, obj)
	}
	return judgeSingleOwnerRows(rows, missing, access)
}

func TestSingleOwnerStateFindsOtherFileAccesses(t *testing.T) {
	src := map[string]string{
		"a.go": "type Service struct{ autoRuns int }\n" +
			"type other struct{ autoRuns int }\n" +
			"func (s *Service) a() { _ = s.autoRuns }\n" +
			"func (o *other) c() { _ = o.autoRuns }\n",
		"b.go": "func (s *Service) b() { _ = s.autoRuns }\n",
	}
	findings := checkSingleOwnerSource(t, src, "Service.autoRuns: a.go")
	if !slices.ContainsFunc(findings, func(f string) bool {
		return strings.Contains(f, "b.go") && strings.Contains(f, "not listed")
	}) {
		t.Errorf("access in an unlisted file not found: %q", findings)
	}
	// The same-named field on another type is not the owner field.
	if slices.ContainsFunc(findings, func(f string) bool { return strings.Contains(f, "other") }) {
		t.Errorf("same-named field on another type counted: %q", findings)
	}
	// Listing both files passes.
	if got := checkSingleOwnerSource(t, src, "Service.autoRuns: a.go b.go"); len(got) != 0 {
		t.Errorf("listed both files, got %q", got)
	}
	// fleetBook fields are resolved on the fleet type.
	fleetSrc := map[string]string{
		"x.go": "type fleetBook struct{ codexTurn int }\nfunc (f *fleetBook) x() { _ = f.codexTurn }\n",
		"y.go": "func (f *fleetBook) y() { _ = f.codexTurn }\n",
	}
	findings = checkSingleOwnerSource(t, fleetSrc, "fleetBook.codexTurn: x.go")
	if !slices.ContainsFunc(findings, func(f string) bool { return strings.Contains(f, "y.go") }) {
		t.Errorf("fleetBook access in y.go not found: %q", findings)
	}
}

func TestSingleOwnerStateFindsStaleRows(t *testing.T) {
	src := map[string]string{
		"a.go": "type Service struct{ autoRuns int }\nfunc (s *Service) a() { _ = s.autoRuns }\n",
	}
	findings := checkSingleOwnerSource(t, src, "Service.autoRuns: a.go gone.go")
	if !slices.ContainsFunc(findings, func(f string) bool {
		return strings.Contains(f, "gone.go") && strings.Contains(f, "no longer accesses")
	}) {
		t.Errorf("listed file without access not found: %q", findings)
	}
	findings = checkSingleOwnerSource(t, src, "Service.missing: a.go")
	if !slices.ContainsFunc(findings, func(f string) bool {
		return strings.Contains(f, "Service.missing") && strings.Contains(f, "no longer has")
	}) {
		t.Errorf("missing field row not found: %q", findings)
	}
	if got := checkSingleOwnerSource(t, src, "Service.autoRuns: a.go"); len(got) != 0 {
		t.Errorf("clean row reported: %q", got)
	}
}

func TestSingleOwnerStateListParsing(t *testing.T) {
	valid := "# header\n\nService.autoRuns: supervise_autoreview.go\n" +
		"fleetBook.codexTurn: fleet_ix_codex.go  # trailing note\n"
	rows, problems := parseSingleOwnerState(valid)
	if len(problems) != 0 {
		t.Fatalf("valid list rejected: %v", problems)
	}
	if len(rows) != 2 || rows[1].files[0] != "fleet_ix_codex.go" {
		t.Fatalf("parsed rows = %+v", rows)
	}
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{"no colon", "Service.x supervise.go", "want \"Owner.field"},
		{"bad owner", "Thing.x: a.go", "owner must be Service or fleetBook"},
		{"no field", "Service.: a.go", "want \"Service.field\""},
		{"no files", "Service.x:", "lists no files"},
		{"path file", "Service.x: dir/a.go", "bare .go file name"},
		{"duplicate", "Service.x: a.go\nService.x: b.go", "duplicate row"},
	} {
		if _, problems := parseSingleOwnerState(tc.text); len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
			t.Errorf("%s: problems = %v, want one containing %q", tc.name, problems, tc.want)
		}
	}
}
