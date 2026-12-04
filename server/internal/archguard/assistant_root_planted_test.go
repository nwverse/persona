package archguard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The assistant root ratchet over planted trees: a tree that gains a file or a field fails, one that loses passes with
// the hint to lower the baseline, an allowance row admits exactly its file, the printed-only counts never fail, and
// with a merge base the lists only go down.

// plantedRoot is a small root package: two source files (one only built with a tag, counted all the same), one test
// file, a Service of three fields (one embedded) and two methods.
func plantedRoot() map[string][]byte {
	return map[string][]byte{
		"service.go": []byte("package assistant\n\nimport \"sync\"\n\ntype Service struct {\n\tsync.Mutex\n" +
			"\ta, b int\n}\n\nfunc (s *Service) Run() {}\n"),
		"extra_linux.go":  []byte("//go:build linux\n\npackage assistant\n\nfunc (Service) Name() string { return \"\" }\n"),
		"service_test.go": []byte("package assistant\n"),
	}
}

const plantedBaseline = "# header\nsrc_files 2\ntest_files 1\nservice_fields 3\nservice_methods 2  # printed\n" +
	"src_lines 15\ntest_lines 1\n"

func plantedTree(t *testing.T, files map[string][]byte) assistantRootTree {
	t.Helper()
	tree, err := measureAssistantRoot(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func plantedLists(t *testing.T, baseline, pending string) assistantRootLists {
	t.Helper()
	lists, problems := parseAssistantRootLists(baseline, pending)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	return lists
}

// with is files plus the named ones (a Go file with only its package clause, unless text is given).
func with(files map[string][]byte, add map[string]string) map[string][]byte {
	out := map[string][]byte{}
	for k, v := range files {
		out[k] = v
	}
	for k, v := range add {
		if v == "" {
			v = "package assistant\n"
		}
		out[k] = []byte(v)
	}
	return out
}

func failuresWith(t *testing.T, v assistantRootVerdict, want ...string) {
	t.Helper()
	if len(v.failures) != len(want) {
		t.Fatalf("%d failures, want %d:\n%s", len(v.failures), len(want), strings.Join(v.failures, "\n"))
	}
	for i, w := range want {
		if !strings.Contains(v.failures[i], w) {
			t.Errorf("failure %d:\n got %s\nwant …%s…", i, v.failures[i], w)
		}
	}
}

func TestAssistantRootCountsThePlantedTree(t *testing.T) {
	tree := plantedTree(t, plantedRoot())
	want := map[string]int{"src_files": 2, "test_files": 1, "service_fields": 3, "service_methods": 2,
		"src_lines": 15, "test_lines": 1}
	for k, n := range want {
		if tree.counts[k] != n {
			t.Errorf("%s = %d, want %d", k, tree.counts[k], n)
		}
	}
	if got := tree.names["service_fields"]; !slices.Equal(got, []string{"Mutex", "a", "b"}) {
		t.Errorf("fields %q", got)
	}
	v := judgeAssistantRoot(tree, plantedLists(t, plantedBaseline, ""), nil)
	failuresWith(t, v)
	if len(v.notices) != 0 {
		t.Errorf("notices on a tree at its baseline: %q", v.notices)
	}
}

func TestAssistantRootFailsOnANewFile(t *testing.T) {
	lists := plantedLists(t, plantedBaseline, "")
	grown := plantedTree(t, with(plantedRoot(), map[string]string{"new.go": "", "new_test.go": ""}))
	failuresWith(t, judgeAssistantRoot(grown, lists, nil),
		"RULE assistant-root-files internal/assistant has 3 source files, above its limit 2: baseline 2 + 0 "+
			"allowances in the tree (with CI_BASE_SHA",
		"RULE assistant-root-test-files internal/assistant has 2 test files, above its limit 1")
	// With a merge base the message names the new files.
	base := &assistantRootBase{tree: plantedTree(t, plantedRoot())}
	v := judgeAssistantRoot(grown, lists, base)
	failuresWith(t, v, "RULE assistant-root-files internal/assistant gained new.go (3 source files, limit 2: "+
		"baseline 2 + 0 allowances in the tree; 2 at the merge base). WHY ",
		"RULE assistant-root-test-files internal/assistant gained new_test.go")
	for _, f := range v.failures {
		if !strings.Contains(f, ". WHY ") || !strings.Contains(f, ". FIX ") || !strings.Contains(f, ". GOOD ") ||
			!strings.HasSuffix(f, assistantRootDoc) {
			t.Errorf("message without RULE/WHY/FIX/GOOD/citation: %s", f)
		}
	}
}

func TestAssistantRootFailsOnANewServiceField(t *testing.T) {
	files := plantedRoot()
	files["service.go"] = []byte(strings.Replace(string(files["service.go"]), "\ta, b int\n", "\ta, b int\n\tc string\n", 1))
	v := judgeAssistantRoot(plantedTree(t, files), plantedLists(t, plantedBaseline, ""),
		&assistantRootBase{tree: plantedTree(t, plantedRoot())})
	failuresWith(t, v, "RULE assistant-root-fields internal/assistant gained c (4 Service fields, limit 3")
}

// A file in, another out, is no rise: the counts are what hold, and a rename is neutral.
func TestAssistantRootTakesASwap(t *testing.T) {
	files := with(plantedRoot(), map[string]string{"renamed.go": "package assistant\n\nfunc (s *Service) Run() {}\n"})
	delete(files, "extra_linux.go")
	v := judgeAssistantRoot(plantedTree(t, files), plantedLists(t, plantedBaseline, ""),
		&assistantRootBase{tree: plantedTree(t, plantedRoot())})
	failuresWith(t, v)
}

func TestAssistantRootPassesALossWithTheHint(t *testing.T) {
	files := plantedRoot()
	delete(files, "extra_linux.go")
	v := judgeAssistantRoot(plantedTree(t, files), plantedLists(t, plantedBaseline, ""),
		&assistantRootBase{tree: plantedTree(t, plantedRoot())})
	failuresWith(t, v)
	want := "src_files is 1 (0 allowances in the tree), under its baseline 2: " + assistantRootLower + " lowers it"
	if !slices.Contains(v.notices, want) {
		t.Errorf("no lowering hint %q in %q", want, v.notices)
	}
}

func TestAssistantRootAllowanceAdmitsExactlyItsFile(t *testing.T) {
	pending := "src_files 4512 allowed.go\nservice_fields issue-9 owned  # reserved\n"
	lists := plantedLists(t, plantedBaseline, pending)
	base := &assistantRootBase{tree: plantedTree(t, plantedRoot()), lists: &lists}
	// Its own file passes, and the tree says the row can fold.
	v := judgeAssistantRoot(plantedTree(t, with(plantedRoot(), map[string]string{"allowed.go": ""})), lists, base)
	failuresWith(t, v)
	if !slices.ContainsFunc(v.notices, func(n string) bool { return strings.Contains(n, "allowance src_files allowed.go is in the tree") }) {
		t.Errorf("no fold notice in %q", v.notices)
	}
	// Another file does not, whether or not the row's own landed too.
	failuresWith(t, judgeAssistantRoot(plantedTree(t, with(plantedRoot(), map[string]string{"other.go": ""})), lists, base),
		"internal/assistant gained other.go (3 source files, limit 2: baseline 2 + 0 allowances in the tree")
	failuresWith(t, judgeAssistantRoot(plantedTree(t, with(plantedRoot(),
		map[string]string{"allowed.go": "", "other.go": ""})), lists, base),
		"internal/assistant gained other.go (4 source files, limit 3: baseline 2 + 1 allowances in the tree")
	// Without a base the limit holds the same.
	failuresWith(t, judgeAssistantRoot(plantedTree(t, with(plantedRoot(), map[string]string{"other.go": ""})), lists, nil),
		"internal/assistant has 3 source files, above its limit 2")
	// A field row admits its field.
	files := plantedRoot()
	files["service.go"] = []byte(strings.Replace(string(files["service.go"]), "\ta, b int\n", "\ta, b int\n\towned bool\n", 1))
	failuresWith(t, judgeAssistantRoot(plantedTree(t, files), lists, base))
}

func TestAssistantRootPrintsLinesAndMethods(t *testing.T) {
	files := plantedRoot()
	files["service.go"] = append(files["service.go"], []byte("\nfunc (s *Service) More() {}\n\n// more\n")...)
	v := judgeAssistantRoot(plantedTree(t, files), plantedLists(t, plantedBaseline, ""),
		&assistantRootBase{tree: plantedTree(t, plantedRoot())})
	failuresWith(t, v)
	for _, rule := range []string{"assistant-root-methods", "assistant-root-src-lines"} {
		if !slices.ContainsFunc(v.notices, func(n string) bool { return strings.HasPrefix(n, "RULE "+rule+" ") }) {
			t.Errorf("no notice for %s in %q", rule, v.notices)
		}
	}
	if !strings.Contains(strings.Join(v.summary, ", "), "src_lines 19 (baseline 15; 15 at the merge base; printed only)") {
		t.Errorf("summary %q", v.summary)
	}
}

func TestAssistantRootListsOnlyGoDown(t *testing.T) {
	pending := "src_files 4512 allowed.go\ntest_files 4513 allowed_test.go\n"
	baseLists := plantedLists(t, plantedBaseline, pending)
	baseTree := plantedTree(t, plantedRoot())
	base := &assistantRootBase{tree: baseTree, lists: &baseLists}
	judge := func(baseline, pending string) assistantRootVerdict {
		return judgeAssistantRoot(baseTree, plantedLists(t, baseline, pending), base)
	}
	// Dropping a row and a fold (a row off, one more in the baseline) pass.
	failuresWith(t, judge(plantedBaseline, "src_files 4512 allowed.go\n"))
	failuresWith(t, judge(strings.Replace(plantedBaseline, "src_files 2", "src_files 3", 1), "test_files 4513 allowed_test.go\n"))
	// A raise, a new row, or a row that swaps its file does not.
	failuresWith(t, judge(strings.Replace(plantedBaseline, "src_files 2", "src_files 3", 1), pending),
		"RULE assistant-root-files testdata/assistant_root.txt and assistant_root_pending.txt let src_files reach 4, above the 3")
	failuresWith(t, judge(plantedBaseline, pending+"src_files 4514 later.go\n"),
		"let src_files reach 4, above the 3", `adds the allowance "src_files 4514 later.go", which the merge base lacks`)
	failuresWith(t, judge(plantedBaseline, "src_files 4512 swapped.go\ntest_files 4513 allowed_test.go\n"),
		`adds the allowance "src_files 4512 swapped.go"`)
	// A count the merge base held above its lists (it was printed only there) may become the baseline, no more.
	bare := plantedLists(t, plantedBaseline, "")
	grownBase := &assistantRootBase{tree: plantedTree(t, with(plantedRoot(), map[string]string{"x.go": ""})), lists: &bare}
	failuresWith(t, judgeAssistantRoot(grownBase.tree,
		plantedLists(t, strings.Replace(plantedBaseline, "src_files 2", "src_files 3", 1), ""), grownBase))
	failuresWith(t, judgeAssistantRoot(grownBase.tree,
		plantedLists(t, strings.Replace(plantedBaseline, "src_files 2", "src_files 4", 1), ""), grownBase),
		"let src_files reach 4, above the 3")
}

func TestAssistantRootListProblems(t *testing.T) {
	_, problems := parseAssistantRootLists("src_files 2\nsrc_files 3\nbogus 1\ntest_files x\n",
		"src_files 1 a_test.go\ntest_files 1 a.go\nservice_methods 1 Run\nsrc_files pr-1 a.go\nsrc_files 1 a.go\nsrc_files 1 a.go\n")
	want := []string{"src_files is there twice", `"bogus 1" is not`, `"test_files x" is not`, "no test_files line",
		"no service_fields line", "no service_methods line", "no src_lines line", "no test_lines line",
		`"src_files 1 a_test.go" is not`, `"test_files 1 a.go" is not`, `"service_methods 1 Run" is not`,
		`"src_files pr-1 a.go" is not`, `lists "src_files 1 a.go" twice`}
	if len(problems) != len(want) {
		t.Fatalf("%d problems, want %d:\n%s", len(problems), len(want), strings.Join(problems, "\n"))
	}
	for i, w := range want {
		if !strings.Contains(problems[i], w) {
			t.Errorf("problem %d: %s, want …%s…", i, problems[i], w)
		}
	}
}

func TestAssistantRootLowersNeverRaises(t *testing.T) {
	text := "# header\nsrc_files        3\ntest_files       1\nservice_fields   3\nservice_methods  9  # printed\n" +
		"src_lines        99\ntest_lines       0\n"
	lists := plantedLists(t, text, "src_files 4512 allowed.go\n")
	tree := plantedTree(t, with(plantedRoot(), map[string]string{"allowed.go": ""}))
	got := lowerAssistantRoot(text, lists, tree)
	// src_files: 3 in the tree, one an allowance's, so 2; test_lines stays at 0 though the tree has 1.
	want := "# header\nsrc_files        2\ntest_files       1\nservice_fields   3\nservice_methods  2  # printed\n" +
		"src_lines        16\ntest_lines       0\n"
	if got != want {
		t.Errorf("lowered:\n%s\nwant:\n%s", got, want)
	}
}

func TestAssistantRootGoodPathsExist(t *testing.T) {
	for _, k := range assistantRootKeys {
		good, _, _ := strings.Cut(k.good, " (")
		if _, err := os.Stat(filepath.Join(serverDir, "..", filepath.FromSlash(good))); err != nil {
			t.Errorf("%s's GOOD path %s does not exist", k.rule, good)
		}
	}
}
