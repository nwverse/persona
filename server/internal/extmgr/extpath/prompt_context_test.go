package extpath

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestClipLines(t *testing.T) {
	for _, c := range []struct {
		in   string
		most int
		want string
		cut  bool
	}{
		{"short", 10, "short", false},
		{"one\ntwo\nthree", 9, "one\ntwo", true},
		{"一二三四五", 7, "一二", true}, // three bytes a character: never half of one
	} {
		got, cut := ClipLines(c.in, c.most)
		if got != c.want || cut != c.cut {
			t.Errorf("%q at %d: %q %v", c.in, c.most, got, cut)
		}
	}
}

func TestValidDirectionContextID(t *testing.T) {
	for _, good := range []string{"conv_alpha", "dir-01", "550e8400-e29b-41d4-a716-446655440000", "A1_b-2"} {
		if !ValidDirectionContextID(good) {
			t.Errorf("ValidDirectionContextID(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "../escape", "..", ".", ".hidden", "-leading", "a/b", `a\b`, "a..b", "conv alpha", strings.Repeat("a", 129)} {
		if ValidDirectionContextID(bad) {
			t.Errorf("ValidDirectionContextID(%q) = true, want false", bad)
		}
	}
}

func TestScanDirContextFiltersTraversalAndClips(t *testing.T) {
	fsys := fstest.MapFS{
		"agent/directions/conv_alpha.md": {Data: []byte("alpha line")},
		"agent/directions/conv_beta.md":  {Data: []byte("beta line")},
		"agent/directions/.hidden.md":    {Data: []byte("ignored")},
		"agent/directions/readme.txt":    {Data: []byte("ignored")},
	}
	_, files, _, cut, err := ScanDirContext(fsys, "agent/directions", DirectionContextMost, ValidDirectionContextID,
		func(file string, limit int) (string, bool, int, error) {
			b := fsys[file].Data
			text, cut := ClipLines(string(b), limit)
			return text, cut, len(b), nil
		},
		func(s string) string { return s },
	)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(files, []string{"conv_alpha", "conv_beta"}) || len(cut) != 0 {
		t.Fatalf("scan = (%v, %v)", files, cut)
	}
}
