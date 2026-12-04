package archguard

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The assistant root package only shrinks (docs/server/architecture.md "The assistant root package", #22545). Package
// assistant, server/internal/assistant without its subpackages, compiles as one test binary of about 1.07M lines, so
// every change there pays for all of it, and new files were most of its growth. TestAssistantRootOnlyShrinks counts it
// from the source alone, with go/parser and every file whatever its build constraints, and holds the counts to
// testdata/assistant_root.txt. New code goes to its component package internal/assistant/<component> or to a module.
//
// The PRs open the day the ratchet landed keep their room: testdata/assistant_root_pending.txt has a row
// "<key> <ref> <name>" for each file or Service field one adds (ref a PR number, or issue-N for room an issue reserved).
// A row adds one to its key's limit only while its file or field is in the tree, so the room is that PR's alone. Rows
// only come off: python3 scripts/test/assistant_root_pending.py fold takes a landed one into the baseline (one row
// less, one more in the baseline: the limit stays) and drops one whose PR closed without it.

const (
	assistantRootPkg      = "internal/assistant"
	assistantRootDoc      = `see docs/server/architecture.md "The assistant root package"`
	assistantRootBaseline = "assistant_root.txt"
	assistantRootPending  = "assistant_root_pending.txt"
	// assistantRootUpdate lowers the baseline to the counts now, never raising a number
	// (python3 scripts/ci/lower_baselines.py --only assistant-root runs it).
	assistantRootUpdate = "ASSISTANT_ROOT_UPDATE"
	assistantRootLower  = "python3 scripts/ci/lower_baselines.py --only assistant-root"
	assistantRootWhy    = "the root package compiles as one test binary of about 1.07M lines (about a minute and " +
		"17 GiB per compile), and every change in it pays for all of it"
)

// assistantRootMode says what a count above its baseline does.
type assistantRootMode int

const (
	printedOnly assistantRootMode = iota // logged, never failed
	hardLimit                            // fails
)

// An assistantRootKey is one count of the root package, in the baseline's order.
type assistantRootKey struct {
	key  string // its name in the baseline and the allowance rows
	mode assistantRootMode
	rule string // the RULE its message names
	what string // what it counts, plural
	// fix and good are what its failure says to do instead, and where that is done (a path under the repository).
	fix, good string
}

// assistantRootKeys is the ratchet. Turning a key hard is its mode alone: the line counts turn hard once the platform
// base and the knowledge component have landed (#22547), the method count when the components take Service's methods.
var assistantRootKeys = []assistantRootKey{
	{"src_files", hardLimit, "assistant-root-files", "source files",
		"put it in its component package internal/assistant/<component> or a module",
		"server/internal/assistant/kbsent/sent.go"},
	{"test_files", hardLimit, "assistant-root-test-files", "test files",
		"test the code in its component package internal/assistant/<component> or its module; a test of code that " +
			"stays in the root goes into the existing test file of what it tests",
		"server/internal/assistant/kbsent/sent_test.go"},
	{"service_fields", hardLimit, "assistant-root-fields", "Service fields",
		"keep the state in its component package internal/assistant/<component>, which owns it and declares the Host " +
			"interface it needs from the rest",
		"server/internal/assistant/kbsent/sent.go (kbSentStore)"},
	{"service_methods", printedOnly, "assistant-root-methods", "Service methods",
		"give the behaviour to its component package internal/assistant/<component> or a module",
		"server/internal/assistant/kbsent/sent.go"},
	{"src_lines", printedOnly, "assistant-root-src-lines", "source lines",
		"put new code in its component package internal/assistant/<component> or a module",
		"server/internal/assistant/kbsent/sent.go"},
	{"test_lines", printedOnly, "assistant-root-test-lines", "test lines",
		"test new code in its component package internal/assistant/<component> or its module",
		"server/internal/assistant/kbsent/sent_test.go"},
}

// assistantRootNamed are the keys an allowance row can name: their counts are counts of names.
var assistantRootNamed = []string{"src_files", "test_files", "service_fields"}

func assistantRootKeyOf(key string) (assistantRootKey, bool) {
	i := slices.IndexFunc(assistantRootKeys, func(k assistantRootKey) bool { return k.key == key })
	if i < 0 {
		return assistantRootKey{}, false
	}
	return assistantRootKeys[i], true
}

func assistantRootMessage(k assistantRootKey, what string) string {
	return "RULE " + k.rule + " " + what + ". WHY " + assistantRootWhy + ". FIX " + k.fix + ". GOOD " + k.good +
		". " + assistantRootDoc
}

// An assistantRootTree is what the ratchet counts in one tree of the root package: each key's count, and the names
// behind the named ones (file names; field names, an embedded field by its type's name), sorted.
type assistantRootTree struct {
	counts map[string]int
	names  map[string][]string
}

// measureAssistantRoot counts the root package's files, by base name (only *.go; a subdirectory is another package).
// Every file counts, whatever its build constraints, and the methods are every build variant's.
func measureAssistantRoot(files map[string][]byte) (assistantRootTree, error) {
	tree := assistantRootTree{counts: map[string]int{}, names: map[string][]string{}}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		src := files[name]
		lines := bytes.Count(src, []byte("\n"))
		if len(src) > 0 && src[len(src)-1] != '\n' {
			lines++
		}
		if strings.HasSuffix(name, "_test.go") {
			tree.counts["test_files"]++
			tree.counts["test_lines"] += lines
			tree.names["test_files"] = append(tree.names["test_files"], name)
			continue
		}
		tree.counts["src_files"]++
		tree.counts["src_lines"] += lines
		tree.names["src_files"] = append(tree.names["src_files"], name)
		if !bytes.Contains(src, []byte("Service")) {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return tree, err
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil && len(d.Recv.List) == 1 && isServiceType(d.Recv.List[0].Type) {
					tree.counts["service_methods"]++
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					ts, ok := s.(*ast.TypeSpec)
					if !ok || ts.Name.Name != "Service" {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					for _, field := range st.Fields.List {
						for _, n := range fieldNames(field) {
							tree.counts["service_fields"]++
							tree.names["service_fields"] = append(tree.names["service_fields"], n)
						}
					}
				}
			}
		}
	}
	slices.Sort(tree.names["service_fields"])
	return tree, nil
}

// isServiceType says whether a receiver's type is Service or *Service.
func isServiceType(e ast.Expr) bool {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "Service"
}

// fieldNames are a struct field's names: each of its names, or an embedded one's type name.
func fieldNames(f *ast.Field) []string {
	if len(f.Names) > 0 {
		out := make([]string, len(f.Names))
		for i, n := range f.Names {
			out[i] = n.Name
		}
		return out
	}
	e := f.Type
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
			continue
		case *ast.IndexExpr:
			e = x.X
			continue
		case *ast.IndexListExpr:
			e = x.X
			continue
		case *ast.SelectorExpr:
			return []string{x.Sel.Name}
		case *ast.Ident:
			return []string{x.Name}
		}
		return []string{"embedded"}
	}
}

// readAssistantRoot is the *.go files directly in dir, by base name.
func readAssistantRoot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = src
	}
	return files
}

// An assistantRootRow is one allowance: a file or field an open PR (ref a PR number) or an issue (issue-N) adds.
type assistantRootRow struct{ key, ref, name string }

func (r assistantRootRow) String() string { return r.key + " " + r.ref + " " + r.name }

// assistantRootLists are the baseline's numbers and the allowance rows.
type assistantRootLists struct {
	baseline map[string]int
	rows     []assistantRootRow
}

var (
	assistantRootRef   = regexp.MustCompile(`^(?:[1-9][0-9]*|issue-[1-9][0-9]*)$`)
	assistantRootFile  = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.go$`)
	assistantRootIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// parseAssistantRootLists reads the baseline's and the pending file's texts; problems are the lines that are not what
// they should be, as failures.
func parseAssistantRootLists(baselineText, pendingText string) (assistantRootLists, []string) {
	lists := assistantRootLists{baseline: map[string]int{}}
	var problems []string
	for _, line := range listLines(baselineText) {
		f := strings.Fields(line)
		n, err := strconv.Atoi(f[len(f)-1])
		if _, known := assistantRootKeyOf(f[0]); len(f) != 2 || !known || err != nil || n < 0 {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q is not \"<key> <count>\" with one of the keys %s",
				assistantRootBaseline, line, assistantRootKeyNames()))
			continue
		}
		if _, dup := lists.baseline[f[0]]; dup {
			problems = append(problems, fmt.Sprintf("testdata/%s: %s is there twice", assistantRootBaseline, f[0]))
		}
		lists.baseline[f[0]] = n
	}
	for _, k := range assistantRootKeys {
		if _, ok := lists.baseline[k.key]; !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s has no %s line", assistantRootBaseline, k.key))
		}
	}
	seen := map[assistantRootRow]bool{}
	for _, line := range listLines(pendingText) {
		f := strings.Fields(line)
		ok := len(f) == 3 && slices.Contains(assistantRootNamed, f[0]) && assistantRootRef.MatchString(f[1])
		if ok {
			switch f[0] {
			case "src_files":
				ok = assistantRootFile.MatchString(f[2]) && !strings.HasSuffix(f[2], "_test.go")
			case "test_files":
				ok = assistantRootFile.MatchString(f[2]) && strings.HasSuffix(f[2], "_test.go")
			default:
				ok = assistantRootIdent.MatchString(f[2])
			}
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s: %q is not \"<key> <ref> <name>\": key one of %s, "+
				"ref a PR number or issue-N, name a file of that kind or a field name", assistantRootPending, line,
				strings.Join(assistantRootNamed, ", ")))
			continue
		}
		row := assistantRootRow{f[0], f[1], f[2]}
		if seen[row] {
			problems = append(problems, fmt.Sprintf("testdata/%s lists %q twice", assistantRootPending, row))
		}
		seen[row] = true
		lists.rows = append(lists.rows, row)
	}
	return lists, problems
}

func assistantRootKeyNames() string {
	names := make([]string, len(assistantRootKeys))
	for i, k := range assistantRootKeys {
		names[i] = k.key
	}
	return strings.Join(names, ", ")
}

// rowNames are the distinct names the rows give key.
func (l assistantRootLists) rowNames(key string) []string {
	var out []string
	for _, r := range l.rows {
		if r.key == key && !slices.Contains(out, r.name) {
			out = append(out, r.name)
		}
	}
	return out
}

// limit is key's limit in tree: its baseline, plus one per distinct row name the tree has.
func (l assistantRootLists) limit(key string, tree assistantRootTree) (limit, admitted int) {
	for _, n := range l.rowNames(key) {
		if slices.Contains(tree.names[key], n) {
			admitted++
		}
	}
	return l.baseline[key] + admitted, admitted
}

// fullLimit is what the lists allow key at most: its baseline and every row.
func (l assistantRootLists) fullLimit(key string) int { return l.baseline[key] + len(l.rowNames(key)) }

// An assistantRootBase is the merge base with CI_BASE_SHA: its tree (the tree now with the files the change touched
// put back as they were there) and its lists, nil when it has none yet (the change that adds them).
type assistantRootBase struct {
	tree  assistantRootTree
	lists *assistantRootLists
}

// assistantRootVerdict is what the ratchet says of a tree.
type assistantRootVerdict struct {
	summary, notices, failures []string
}

// judgeAssistantRoot holds now to lists, and with a base to the merge base too: a hard count may not rise above its
// limit, nor above its count at the merge base plus the rows its new names took up; the limits the lists give
// (baseline plus every row) may not rise above the merge base's, and no row may be one the merge base lacks.
func judgeAssistantRoot(now assistantRootTree, lists assistantRootLists, base *assistantRootBase) assistantRootVerdict {
	var v assistantRootVerdict
	for _, k := range assistantRootKeys {
		count, baseline := now.counts[k.key], lists.baseline[k.key]
		limit, admitted := lists.limit(k.key, now)
		line := fmt.Sprintf("%s %d (baseline %d", k.key, count, baseline)
		if admitted > 0 {
			line += fmt.Sprintf(" + %d allowances in the tree", admitted)
		}
		if base != nil {
			line += fmt.Sprintf("; %d at the merge base", base.tree.counts[k.key])
		}
		if k.mode == printedOnly {
			line += "; printed only"
		}
		v.summary = append(v.summary, line+")")
		if k.mode == printedOnly {
			if count > baseline {
				v.notices = append(v.notices, assistantRootMessage(k, fmt.Sprintf("internal/assistant has %d %s, %d above "+
					"its baseline %d (printed only until this count turns hard)", count, k.what, count-baseline, baseline)))
			}
			if count < baseline {
				v.notices = append(v.notices, fmt.Sprintf("%s is %d, under its baseline %d: %s lowers it", k.key,
					count, baseline, assistantRootLower))
			}
			continue
		}
		// The names the change added since the merge base that no row admits, and the rows it took up.
		var gained []string
		baseLimit := -1
		if base != nil {
			rowNames := lists.rowNames(k.key)
			took := 0
			for _, n := range now.names[k.key] {
				if slices.Contains(base.tree.names[k.key], n) {
					continue
				}
				if slices.Contains(rowNames, n) {
					took++
				} else {
					gained = append(gained, n)
				}
			}
			baseLimit = base.tree.counts[k.key] + took
		}
		if count > limit || baseLimit >= 0 && count > baseLimit {
			why := fmt.Sprintf("limit %d: baseline %d + %d allowances in the tree", limit, baseline, admitted)
			if baseLimit >= 0 {
				why += fmt.Sprintf("; %d at the merge base", base.tree.counts[k.key])
			}
			what := fmt.Sprintf("internal/assistant gained %s (%d %s, %s)", strings.Join(gained, ", "), count, k.what, why)
			if len(gained) == 0 {
				what = fmt.Sprintf("internal/assistant has %d %s, above its %s", count, k.what, why)
				if baseLimit < 0 {
					what += " (with CI_BASE_SHA set to the merge base, as check-fast's diff mode sets it, this names the new ones)"
				}
			}
			v.failures = append(v.failures, assistantRootMessage(k, what))
		}
		if count-admitted < baseline {
			v.notices = append(v.notices, fmt.Sprintf("%s is %d (%d allowances in the tree), under its baseline %d: "+
				"%s lowers it", k.key, count, admitted, baseline, assistantRootLower))
		}
		for _, n := range lists.rowNames(k.key) {
			if slices.Contains(now.names[k.key], n) {
				v.notices = append(v.notices, fmt.Sprintf("allowance %s %s is in the tree: once its PR has merged, "+
					"python3 scripts/test/assistant_root_pending.py fold --write takes it into the baseline", k.key, n))
			}
		}
	}
	if base == nil || base.lists == nil {
		return v
	}
	for _, key := range assistantRootNamed {
		k, _ := assistantRootKeyOf(key)
		if k.mode != hardLimit {
			continue
		}
		// A key that was printed only at the merge base may have stood above its baseline there: turning it hard
		// may set the baseline up to that count, no further.
		allowed := max(base.lists.fullLimit(key), base.tree.counts[key])
		if full := lists.fullLimit(key); full > allowed {
			v.failures = append(v.failures, assistantRootMessage(k, fmt.Sprintf("testdata/%s and %s let %s reach %d, "+
				"above the %d they allow at the merge base: the baseline and the allowances only go down (a fold "+
				"moves a landed row into the baseline and keeps the sum)", assistantRootBaseline, assistantRootPending,
				key, full, allowed)))
		}
	}
	for _, r := range lists.rows {
		if !slices.Contains(base.lists.rows, r) {
			k, _ := assistantRootKeyOf(r.key)
			v.failures = append(v.failures, assistantRootMessage(k, fmt.Sprintf("testdata/%s adds the allowance %q, "+
				"which the merge base lacks: rows were written for the PRs open the day the ratchet landed, and only "+
				"come off (a PR opened before then asks on #22545)", assistantRootPending, r.String())))
		}
	}
	return v
}

// TestAssistantRootOnlyShrinks holds the root package to its baseline (judgeAssistantRoot). With
// ASSISTANT_ROOT_UPDATE set it first lowers the baseline to the counts now, never raising one.
func TestAssistantRootOnlyShrinks(t *testing.T) {
	dir := filepath.Join(serverDir, filepath.FromSlash(assistantRootPkg))
	now, err := measureAssistantRoot(readAssistantRoot(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if now.counts["src_files"] == 0 || now.counts["service_fields"] == 0 {
		t.Fatalf("counted nothing in %s: %v", dir, now.counts)
	}
	baselineText, pendingText := readTestdata(t, assistantRootBaseline), readTestdata(t, assistantRootPending)
	lists, problems := parseAssistantRootLists(baselineText, pendingText)
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) > 0 {
		return
	}
	if os.Getenv(assistantRootUpdate) != "" {
		if lowered := lowerAssistantRoot(baselineText, lists, now); lowered != baselineText {
			if err := os.WriteFile(filepath.Join("testdata", assistantRootBaseline), []byte(lowered), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("lowered testdata/%s to the counts now", assistantRootBaseline)
			lists, _ = parseAssistantRootLists(lowered, pendingText)
		}
	}
	var base *assistantRootBase
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		base = assistantRootAt(t, mergeBase, dir)
	}
	v := judgeAssistantRoot(now, lists, base)
	t.Log("internal/assistant: " + strings.Join(v.summary, ", "))
	for _, n := range v.notices {
		t.Log("notice: " + n)
	}
	for _, f := range v.failures {
		t.Error(f)
	}
}

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var assistantRootLine = regexp.MustCompile(`(?m)^([a-z_]+)([ \t]+)([0-9]+)`)

// lowerAssistantRoot is the baseline's text with each number lowered to its count now (a hard key's without the
// allowances in the tree), never raised; comments and layout stay.
func lowerAssistantRoot(text string, lists assistantRootLists, now assistantRootTree) string {
	return assistantRootLine.ReplaceAllStringFunc(text, func(m string) string {
		sub := assistantRootLine.FindStringSubmatch(m)
		k, ok := assistantRootKeyOf(sub[1])
		old, err := strconv.Atoi(sub[3])
		if !ok || err != nil {
			return m
		}
		count := now.counts[k.key]
		if k.mode == hardLimit {
			_, admitted := lists.limit(k.key, now)
			count -= admitted
		}
		if count >= old {
			return m
		}
		n := strconv.Itoa(count)
		return sub[1] + sub[2] + n + strings.Repeat(" ", len(sub[3])-len(n))
	})
}

// assistantRootAt is the merge base's tree and lists. The tree is the tree now with every .go file directly in the
// root package that the change touched since mergeBase (committed or not, untracked included) put back as it was
// there, so only the change's own files are read from git.
func assistantRootAt(t *testing.T, mergeBase, dir string) *assistantRootBase {
	t.Helper()
	files := readAssistantRoot(t, dir)
	prefix := "server/" + assistantRootPkg + "/"
	inRoot := func(path string) (string, bool) {
		name, ok := strings.CutPrefix(path, prefix)
		return name, ok && !strings.Contains(name, "/") && strings.HasSuffix(name, ".go")
	}
	touched := strings.Fields(domainGit(t, "diff", "--name-only", "--no-renames", mergeBase, "--", assistantRootPkg))
	untracked := strings.Fields(domainGit(t, "ls-files", "--others", "--exclude-standard", "--full-name", "--", assistantRootPkg))
	var tracked []string
	for _, path := range touched {
		if _, ok := inRoot(path); ok {
			tracked = append(tracked, path)
		}
	}
	for _, path := range untracked {
		if name, ok := inRoot(path); ok {
			delete(files, name)
		}
	}
	blobs := gitBlobs(t, mergeBase, tracked)
	for _, path := range tracked {
		name, _ := inRoot(path)
		if text, ok := blobs[path]; ok {
			files[name] = []byte(text)
		} else {
			delete(files, name) // the change added it
		}
	}
	tree, err := measureAssistantRoot(files)
	if err != nil {
		t.Fatalf("the root package at the merge base %s: %v", mergeBase, err)
	}
	base := &assistantRootBase{tree: tree}
	show := func(name string) (string, bool) {
		out, err := exec.Command("git", "-C", serverDir, "show", mergeBase+":server/internal/archguard/testdata/"+name).Output()
		return string(out), err == nil
	}
	baselineText, ok := show(assistantRootBaseline)
	if !ok {
		return base // the change that adds the ratchet is held to its own lists
	}
	pendingText, _ := show(assistantRootPending)
	lists, problems := parseAssistantRootLists(baselineText, pendingText)
	if len(problems) > 0 {
		t.Fatalf("the lists at the merge base %s do not read: %s", mergeBase, strings.Join(problems, "; "))
	}
	base.lists = &lists
	return base
}

// assistantRootNames is for scripts/test/assistant_root_pending.py, which needs the names the ratchet counts in other
// trees (an open PR's head and its merge base) read exactly as the ratchet reads them. Given a directory,
// TestAssistantRootNames reads each directory under it as the root package's files and writes the names to
// <dir>/<name>.names, "<key> <name>" per line, the server's own to <dir>/self.names, and the server's counts to
// <dir>/self.counts, "<key> <count>" per line. It checks nothing; without the flag it is skipped.
var assistantRootNames = flag.String("assistant-root-names", "",
	"write the names the assistant root ratchet counts in each tree under this directory (scripts/test/assistant_root_pending.py)")

func TestAssistantRootNames(t *testing.T) {
	dir := *assistantRootNames
	if dir == "" {
		t.Skip("only with -assistant-root-names (scripts/test/assistant_root_pending.py)")
	}
	write := func(name string, tree assistantRootTree) {
		t.Helper()
		var b strings.Builder
		for _, key := range assistantRootNamed {
			for _, n := range tree.names[key] {
				b.WriteString(key + " " + n + "\n")
			}
		}
		if err := os.WriteFile(filepath.Join(dir, name+".names"), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		tree, err := measureAssistantRoot(readAssistantRoot(t, filepath.Join(dir, e.Name())))
		if err != nil {
			t.Logf("%s: %v", e.Name(), err)
			continue
		}
		write(e.Name(), tree)
	}
	self, err := measureAssistantRoot(readAssistantRoot(t, filepath.Join(serverDir, filepath.FromSlash(assistantRootPkg))))
	if err != nil {
		t.Fatal(err)
	}
	write("self", self)
	var counts strings.Builder
	for _, k := range assistantRootKeys {
		counts.WriteString(k.key + " " + strconv.Itoa(self.counts[k.key]) + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "self.counts"), []byte(counts.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
