package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// server/internal/db is frozen against new domain methods on *DB and new repository-internal imports
// (docs/server/architecture.md "Database store boundary", tracking #34788 / #52508).
//
// Two shrink-only ratchets hold the package from source alone, reading every non-test *.go file in
// server/internal/db whatever its build constraints:
//
//   - TestDBExportedMethodsOnlyShrink holds the exported method count on DB / *DB to
//     testdata/db_root.txt (key db_exported_methods) and to the merge-base count when CI_BASE_SHA
//     is set;
//   - TestDBInternalImportsOnlyShrink holds the set of repository-internal packages (server module
//     internal/... and github.com/nwverse/persona/...) imported by non-test *.go files in
//     server/internal/db to testdata/db_imports.txt, which only loses lines.
//
// New domain persistence belongs in its owning bounded-context store package using db.Executor /
// db.NewExecutor(d) (or a narrower db.Querier / db.TxRunner seam), never by adding another method to
// *db.DB or another business/*wire import to server/internal/db.

const (
	dbRootPkg            = "internal/db"
	dbRootBaseline       = "db_root.txt"
	dbImportsBaseline    = "db_imports.txt"
	dbRootUpdateEnv      = "DB_ROOT_UPDATE"
	dbImportsUpdateEnv   = "DB_IMPORTS_UPDATE"
	dbRootLowerCmd       = "python3 scripts/ci/lower_baselines.py --only db-root"
	dbImportsLowerCmd    = "python3 scripts/ci/lower_baselines.py --only db-imports"
	dbRootDoc            = `see docs/server/architecture.md "Database store boundary"`
	dbRootMethodsWhy     = "server/internal/db already carries ~1,600 exported *DB methods and is linked by both persona-hub and persona-manager; piling new domain queries onto *DB couples every domain and the hub binary to one monolithic store"
	dbRootMethodsFix     = "put the new domain store in its own bounded-context package over db.Executor / db.NewExecutor(d) (or db.Querier / db.TxRunner) instead of adding an exported method to *db.DB"
	dbRootImportsWhy     = "every business or *wire package imported by server/internal/db pulls domain vocabulary into the shared database layer linked by persona-hub and persona-manager"
	dbRootImportsFix     = "keep the domain's wire/type mapping in the domain's own store package over db.Executor / db.NewExecutor(d) instead of importing another internal package from server/internal/db"
	dbRootGoodExample    = "server/internal/db/executor.go (db.NewExecutor / db.Executor) and server/internal/assistant/dispatch/dispatchwaitpg/store.go"
	dbExportedMethodsKey = "db_exported_methods"
)

var dbRootKeys = []string{dbExportedMethodsKey}

// dbSurface is what the two internal/db ratchets measure from one tree of root *.go files:
//   - methods: sorted unique exported method names declared on receiver DB or *DB in non-test files;
//     counting every declaration (build variants included) keeps a build-tagged variant from hiding growth;
//   - methodCount: total exported method declarations on DB / *DB across non-test files;
//   - internalImports: sorted unique repository-internal import paths (server module paths stripped to
//     their module-relative form "internal/...", other repo paths such as github.com/nwverse/persona/sdk/...
//     kept verbatim) imported by non-test files.
type dbSurface struct {
	methodCount     int
	methods         []string
	internalImports []string
}

func isDBReceiverType(e ast.Expr) bool {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "DB"
}

// measureDBSurface parses every non-test *.go file in files (keyed by base name) and reports its
// exported DB/*DB method count and repository-internal imports.
func measureDBSurface(files map[string][]byte) (dbSurface, []string) {
	var (
		surf     dbSurface
		problems []string
		methods  = map[string]bool{}
		imports  = map[string]bool{}
	)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, files[name], parser.SkipObjectResolution)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		for _, imp := range f.Imports {
			raw, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: bad import %s: %v", name, imp.Path.Value, err))
				continue
			}
			if rel, ok := strings.CutPrefix(raw, modulePath); ok {
				imports[rel] = true
			} else if strings.HasPrefix(raw, repoPath) {
				imports[raw] = true
			}
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 || !fd.Name.IsExported() {
				continue
			}
			if isDBReceiverType(fd.Recv.List[0].Type) {
				surf.methodCount++
				methods[fd.Name.Name] = true
			}
		}
	}
	surf.methods = slices.Sorted(maps.Keys(methods))
	surf.internalImports = slices.Sorted(maps.Keys(imports))
	return surf, problems
}

func dbRootMethodMessage(what string) string {
	return "RULE db-root-methods " + what + ". WHY " + dbRootMethodsWhy + ". FIX " + dbRootMethodsFix +
		". GOOD " + dbRootGoodExample + ". " + dbRootDoc
}

func dbRootImportMessage(what string) string {
	return "RULE db-root-imports " + what + ". WHY " + dbRootImportsWhy + ". FIX " + dbRootImportsFix +
		". GOOD " + dbRootGoodExample + ". " + dbRootDoc
}

// dbMethodProblems evaluates the exported *DB method count against the baseline and optional merge base.
// When baseLimits is nil (the PR introducing the ratchet), the merge-base count still bounds the count;
// once baseLimits exists, raising the baseline fails as well.
func dbMethodProblems(now dbSurface, limits map[string]int, base *dbSurface, baseLimits map[string]int) []string {
	var problems []string
	limit := limits[dbExportedMethodsKey]
	if baseLimits != nil {
		if was, ok := baseLimits[dbExportedMethodsKey]; ok && limit > was {
			problems = append(problems, dbRootMethodMessage(
				fmt.Sprintf("testdata/%s raised %s from %d to %d", dbRootBaseline, dbExportedMethodsKey, was, limit)))
		}
	}
	effective := limit
	if base != nil {
		effective = min(effective, base.methodCount)
	}
	if now.methodCount > effective {
		detail := fmt.Sprintf("%s has %d exported *DB methods, above its limit %d (baseline %d",
			dbRootPkg, now.methodCount, effective, limit)
		if base != nil {
			detail += fmt.Sprintf("; %d at the merge base", base.methodCount)
			if gained := hostWidthGained(now.methods, base.methods); len(gained) > 0 {
				detail += fmt.Sprintf("; added: %s", strings.Join(gained, ", "))
			}
		}
		detail += ")"
		problems = append(problems, dbRootMethodMessage(detail))
	}
	return problems
}

// dbImportProblems evaluates the repository-internal non-test imports of server/internal/db against
// the frozen allowlist and optional merge base.
func dbImportProblems(now, list, base, baseList []string, hasBase bool) []string {
	var problems []string
	for _, imp := range now {
		if !slices.Contains(list, imp) {
			problems = append(problems, dbRootImportMessage(
				fmt.Sprintf("%s imports %s, which is not in testdata/%s", dbRootPkg, imp, dbImportsBaseline)))
		} else if hasBase && !slices.Contains(base, imp) {
			problems = append(problems, dbRootImportMessage(
				fmt.Sprintf("%s re-added import %s since the merge base on a stale line in testdata/%s",
					dbRootPkg, imp, dbImportsBaseline)))
		}
	}
	for _, line := range list {
		if baseList != nil && !slices.Contains(baseList, line) {
			problems = append(problems, dbRootImportMessage(
				fmt.Sprintf("testdata/%s adds %q: it only loses lines", dbImportsBaseline, line)))
		}
	}
	return problems
}

func TestDBExportedMethodsOnlyShrink(t *testing.T) {
	t.Parallel()
	files := readRootGoFiles(t, filepath.Join(serverDir, "internal", "db"))
	now, parseProblems := measureDBSurface(files)
	if len(parseProblems) != 0 {
		t.Fatal(strings.Join(parseProblems, "; "))
	}
	if now.methodCount == 0 {
		t.Fatalf("no exported *DB methods found in %s", dbRootPkg)
	}
	text := readTestdata(t, dbRootBaseline)
	limits, problems := parseRootBaseline(dbRootBaseline, text, dbRootKeys)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	if os.Getenv(dbRootUpdateEnv) != "" {
		counts := map[string]int{dbExportedMethodsKey: now.methodCount}
		if lowered := lowerRootCounts(text, counts); lowered != text {
			if err := os.WriteFile(filepath.Join("testdata", dbRootBaseline), []byte(lowered), 0o644); err != nil {
				t.Fatal(err)
			}
			limits, problems = parseRootBaseline(dbRootBaseline, lowered, dbRootKeys)
			if len(problems) != 0 {
				t.Fatal(strings.Join(problems, "; "))
			}
		}
	}
	var (
		base       *dbSurface
		baseLimits map[string]int
	)
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		baseSurf, baseParseProblems := measureDBSurface(rootFilesAt(t, mergeBase, dbRootPkg, maps.Clone(files)))
		if len(baseParseProblems) != 0 {
			t.Fatalf("merge-base %s: %s", dbRootPkg, strings.Join(baseParseProblems, "; "))
		}
		base = &baseSurf
		if before, ok := testdataAtBase(t, mergeBase, dbRootBaseline); ok {
			baseLimits, problems = parseRootBaseline(dbRootBaseline, before, dbRootKeys)
			if len(problems) != 0 {
				t.Fatal(strings.Join(problems, "; "))
			}
		}
	}
	t.Logf("%s: db_exported_methods=%d (baseline %d)", dbRootPkg, now.methodCount, limits[dbExportedMethodsKey])
	if now.methodCount < limits[dbExportedMethodsKey] {
		t.Logf("notice: %s is %d, below baseline %d: %s lowers it",
			dbExportedMethodsKey, now.methodCount, limits[dbExportedMethodsKey], dbRootLowerCmd)
	}
	for _, problem := range dbMethodProblems(now, limits, base, baseLimits) {
		t.Error(guardDiagnostic(t.Name(), problem, dbRootMethodsFix))
	}
}

func TestDBInternalImportsOnlyShrink(t *testing.T) {
	t.Parallel()
	files := readRootGoFiles(t, filepath.Join(serverDir, "internal", "db"))
	now, parseProblems := measureDBSurface(files)
	if len(parseProblems) != 0 {
		t.Fatal(strings.Join(parseProblems, "; "))
	}
	if len(now.internalImports) == 0 {
		t.Fatalf("no repository-internal imports found in %s", dbRootPkg)
	}
	text := readTestdata(t, dbImportsBaseline)
	if os.Getenv(dbImportsUpdateEnv) != "" {
		if lowered := keepListed(text, now.internalImports); lowered != text {
			if err := os.WriteFile(filepath.Join("testdata", dbImportsBaseline), []byte(lowered), 0o644); err != nil {
				t.Fatal(err)
			}
			text = lowered
		}
	}
	list := listLines(text)
	var baseImports, baseList []string
	mergeBase := domainMergeBase(t)
	if mergeBase != "" {
		baseSurf, baseParseProblems := measureDBSurface(rootFilesAt(t, mergeBase, dbRootPkg, maps.Clone(files)))
		if len(baseParseProblems) != 0 {
			t.Fatalf("merge-base %s: %s", dbRootPkg, strings.Join(baseParseProblems, "; "))
		}
		baseImports = baseSurf.internalImports
		if before, ok := testdataAtBase(t, mergeBase, dbImportsBaseline); ok {
			baseList = append([]string{}, listLines(before)...)
		}
	}
	t.Logf("%s: internal_imports=%d (allowlist %d)", dbRootPkg, len(now.internalImports), len(list))
	for _, line := range list {
		if !slices.Contains(now.internalImports, line) {
			t.Logf("notice: testdata/%s lists %s, which is gone: %s drops it", dbImportsBaseline, line, dbImportsLowerCmd)
		}
	}
	for _, problem := range dbImportProblems(now.internalImports, list, baseImports, baseList, mergeBase != "") {
		t.Error(guardDiagnostic(t.Name(), problem, dbRootImportsFix))
	}
}
