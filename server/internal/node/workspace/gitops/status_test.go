package gitops

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestStatusWatchBoundary(t *testing.T) {
	const rename = "2 R. N... 100644 100644 100644 a b R100 new name\x00? old\nname"
	out := "# branch.head main\x00" + strings.Repeat("? a\x00", 299) + rename + "\x00# branch.upstream origin/main\x00? last"
	// A header after the rename exposes a scan that continued past the requested prefix.
	var st GitStatus
	got := parseStatusV2(out, &st, 300)
	if len(got) != 300 || got[299].Path != "new name" || got[299].OrigPath != "? old\nname" || st.Upstream != "" {
		t.Fatalf("watch parsed %d files, upstream %q", len(got), st.Upstream)
	}
	all := ParseStatusV2(out, &st)
	if len(all) != 301 || all[300].Path != "last" || st.Branch != "main" || !st.Gone {
		t.Fatalf("full status parsed %d files, branch %q, gone %t", len(all), st.Branch, st.Gone)
	}
	for _, limit := range []int{0, 299, 300, 301, 302} {
		if !slices.Equal(FirstStatusFiles(out, limit), all[:min(limit, len(all))]) {
			t.Errorf("wrong file prefix at %d", limit)
		}
	}
}

func TestRapidStatusFilePrefix(t *testing.T) {
	records := []struct {
		raw  string
		file GitFile
	}{
		{"# unrecognized", GitFile{}},
		{"1 short", GitFile{}},
		{"? a\nb", GitFile{Path: "a\nb", Index: "?", Worktree: "?"}},
		{"1 .M N... 1 1 1 a b two words", GitFile{Path: "two words", Index: ".", Worktree: "M"}},
		{"2 C. N... 1 1 1 a b C100 copy\x00? old", GitFile{Path: "copy", OrigPath: "? old", Index: "C", Worktree: "."}},
		{"u UU N... 1 1 1 1 a b c both", GitFile{Path: "both", Index: "U", Worktree: "U"}},
	}
	rapid.Check(t, func(t *rapid.T) {
		var raw []string
		var want []GitFile
		for _, r := range rapid.SliceOfN(rapid.SampledFrom(records), 0, 32).Draw(t, "records") {
			raw = append(raw, r.raw)
			if r.file.Path != "" {
				want = append(want, r.file)
			}
		}
		out := strings.Join(raw, "\x00")
		limit := rapid.IntRange(0, len(want)+1).Draw(t, "limit")
		if !slices.Equal(ParseStatusV2(out, &GitStatus{}), want) || !slices.Equal(FirstStatusFiles(out, limit), want[:min(len(want), limit)]) {
			t.Fatalf("wrong status or prefix of %d for %q", limit, out)
		}
	})
}
