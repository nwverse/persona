package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/wirecount"
)

func executionDomain(pkg string) bool {
	return slices.ContainsFunc(executionDomains, func(root string) bool { return under(pkg, root) })
}

// executionDomainRoot returns the recognized domain root containing pkg. Node homes live below internal/node, so
// their own subtree must not be mistaken for the forbidden node root.
func executionDomainRoot(pkg string) string {
	for _, root := range executionDomains {
		if under(pkg, root) {
			return root
		}
	}
	return ""
}

// Inspect the local import graph across build tags and platforms. Domain tests
// must stand alone too. Tests of unrelated dependencies do not enter the graph.
func executionImportProblems(files []goFile) []string {
	imports := make(map[string][]string)
	var roots []string
	for _, f := range files {
		if executionDomain(f.pkg) || slices.ContainsFunc(localExecutors, func(root string) bool { return under(f.pkg, root) }) {
			roots = append(roots, f.pkg)
		} else if f.test {
			continue
		}
		for _, imp := range f.imports {
			if dep, ok := strings.CutPrefix(imp, modulePath); ok {
				imports[f.pkg] = append(imports[f.pkg], dep)
			}
		}
	}

	forbidden := slices.Concat([]string{"internal/node", "internal/nodecmd"}, hubPart, managerPart)
	var problems []string
	var visit func(string, string, string, map[string]bool)
	visit = func(pkg, path, ownDomain string, seen map[string]bool) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		for _, dep := range imports[pkg] {
			next := path + " -> " + dep
			if slices.ContainsFunc(forbidden, func(root string) bool {
				if !under(dep, root) {
					return false
				}
				// internal/node is the device-plane namespace, not one implementation
				// package. Registered execution domains and local executors are the same
				// edges their legacy top-level paths already allow during the hybrid window.
				if root == "internal/node" && (executionDomain(dep) || slices.ContainsFunc(localExecutors, func(execRoot string) bool {
					return under(dep, execRoot)
				})) {
					return false
				}
				return ownDomain == "" || !under(dep, ownDomain)
			}) {
				problems = append(problems, next)
				continue
			}
			visit(dep, next, ownDomain, seen)
		}
	}
	for _, root := range roots {
		// Keep the visited set per root: a package reached first from another root must
		// not suppress this root's own-domain path and verdict.
		visit(root, root, executionDomainRoot(root), make(map[string]bool))
	}
	return problems
}

func TestExecutionDomainsDoNotImportNode(t *testing.T) {
	for _, path := range executionImportProblems(serverGoFiles(t)) {
		t.Errorf("execution domain imports a node or management package: %s; depend on contracts and inject implementations from nodecmd", path)
	}
}

// Registered execution domains and local executors may import one another across the
// legacy/node hybrid paths, including their own subtrees. The node root, shared node
// kits and ordinary node domains stay forbidden, as do the hub and manager.
func TestExecutionNodeHomeAllowsRegisteredDeviceDomains(t *testing.T) {
	own := "internal/node/execpolicy"
	files := []goFile{
		{pkg: own, test: true, imports: []string{modulePath + own}},
		{pkg: own, imports: []string{modulePath + own + "/records"}},
		{pkg: "internal/agentexec/modelswitch", imports: []string{modulePath + "internal/node/agentexec/claude"}},
		{pkg: own, imports: []string{modulePath + "internal/node/sessionexec"}},
		{pkg: own, imports: []string{modulePath + "internal/node/preview/local"}},
	}
	if got := executionImportProblems(files); len(got) != 0 {
		t.Fatalf("registered device-domain imports = %v, want none", got)
	}
	for _, dep := range []string{
		"internal/node", "internal/node/nodekit", "internal/node/secgate", "internal/node/larkgateport",
		"internal/assistant",
	} {
		got := executionImportProblems([]goFile{{pkg: own, imports: []string{modulePath + dep}}})
		want := []string{own + " -> " + dep}
		if !slices.Equal(got, want) {
			t.Errorf("forbidden import %s problems = %v, want %v", dep, got, want)
		}
	}
}

// Check signatures, aliases and literals as well as the contract fields counted
// by the wire ratchet, including in adapter subpackages.
func executionUntypedMaps(file *ast.File) []token.Pos {
	var positions []token.Pos
	for m := range ast.Preorder(file) {
		if typ, ok := m.(*ast.MapType); ok && wirecount.IsMapAny(typ) {
			positions = append(positions, typ.Pos())
		}
	}
	return positions
}

func TestExecutionDomainsKeepPayloadsTyped(t *testing.T) {
	for _, f := range serverGoFiles(t) {
		if f.test || !(executionDomain(f.pkg) || under(f.pkg, "internal/taskworkspace/local")) {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, filepath.Join(serverDir, f.pkg, f.name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pos := range executionUntypedMaps(file) {
			t.Errorf("%s: use a typed execution payload or an existing protocol type instead of an untyped map", set.Position(pos))
		}
	}
}
