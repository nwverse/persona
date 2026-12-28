package secgate

import (
	"testing"

	"pgregory.net/rapid"
)

func TestCheckGitRangeDiffRejectsRemergeFlags(t *testing.T) {
	allowAll := func(string) bool { return true }
	denied := [][]string{
		{"--remerge-diff", "A...B"},
		{"--no-dual-color", "--remerge-diff", "A...B"},
		{"--diff-merges=remerge", "A...B"},
		{"--diff-merges", "remerge", "A...B"},
		{"--diff-merges=r", "A...B"},
		{"--diff-merges", "r", "A...B"},
		{"--diff-merges=unknown", "A...B"},
	}
	for _, args := range denied {
		if CheckGitLogShowDiff("range-diff", args, allowAll, allowAll) {
			t.Errorf("CheckGitLogShowDiff(range-diff, %q) = true, want false (remerge invokes external merge drivers)", args)
		}
	}

	allowed := [][]string{
		{"--no-dual-color", "--diff-merges", "first-parent", "A...B"},
		{"--diff-merges=combined", "A...B", "--", "src"},
	}
	for _, args := range allowed {
		if !CheckGitLogShowDiff("range-diff", args, allowAll, allowAll) {
			t.Errorf("CheckGitLogShowDiff(range-diff, %q) = false, want true", args)
		}
	}
}

func TestRapidGitLogShowDiffNeverAllowsRemerge(t *testing.T) {
	allowAll := func(string) bool { return true }
	subs := []string{"log", "show", "diff", "diff-tree", "diff-index", "diff-files", "range-diff", "shortlog", "stash-show"}
	remergeForms := [][]string{
		{"--remerge-diff"},
		{"--diff-merges=remerge"},
		{"--diff-merges", "remerge"},
		{"--diff-merges=r"},
		{"--diff-merges", "r"},
	}
	safePrefixFlags := [][]string{
		{},
		{"--stat"},
		{"--no-color"},
		{"--no-dual-color"},
	}
	rapid.Check(t, func(rt *rapid.T) {
		sub := rapid.SampledFrom(subs).Draw(rt, "sub")
		prefix := rapid.SampledFrom(safePrefixFlags).Draw(rt, "prefix")
		remerge := rapid.SampledFrom(remergeForms).Draw(rt, "remerge")
		ref := rapid.SampledFrom([]string{"HEAD", "A...B", "origin/main..HEAD"}).Draw(rt, "ref")

		args := make([]string, 0, len(prefix)+len(remerge)+1)
		args = append(args, prefix...)
		args = append(args, remerge...)
		args = append(args, ref)
		if CheckGitLogShowDiff(sub, args, allowAll, allowAll) {
			rt.Fatalf("CheckGitLogShowDiff(%q, %q) allowed remerge option", sub, args)
		}
	})
}
