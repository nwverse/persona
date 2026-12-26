package runtimereg

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestForkLineCacheAndAliasesOf(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	valid := func(id string) bool { return id != "" && id != "bad id" }

	rootPath := write("root", `{"type":"user"}`+"\n")
	midPath := write("mid", `{"type":"user","forkedFrom":{"sessionId":"root"}}`+"\n")
	nowPath := write("now", `{"type":"user","forkedFrom":{"sessionId":"mid"}}`+"\n")
	partialPath := write("partial", `{"type":"user","forkedFrom":{"sessionId":"root"}}`) // no newline yet
	cycleAPath := write("cycleA", `{"type":"user","forkedFrom":{"sessionId":"cycleB"}}`+"\n")
	cycleBPath := write("cycleB", `{"type":"user","forkedFrom":{"sessionId":"cycleA"}}`+"\n")
	invalidPath := write("invalid", `{"type":"user","forkedFrom":{"sessionId":"bad id"}}`+"\n")

	paths := map[string]string{
		"root":    rootPath,
		"mid":     midPath,
		"now":     nowPath,
		"partial": partialPath,
		"cycleA":  cycleAPath,
		"cycleB":  cycleBPath,
		"invalid": invalidPath,
	}
	ownPath := func(id string) string { return paths[id] }

	cache := NewForkLineCache(2)
	// Nil cache and empty path return nil safely.
	if got := (*ForkLineCache)(nil).Line(nowPath, ownPath, valid); got != nil {
		t.Fatalf("nil cache returned %v", got)
	}
	if got := cache.Line("", ownPath, valid); got != nil {
		t.Fatalf("empty path returned %v", got)
	}

	// Follows newest-first fork chain and caches it.
	if got := cache.Line(nowPath, ownPath, valid); !slices.Equal(got, []string{"mid", "root"}) {
		t.Fatalf("fork line = %v, want [mid root]", got)
	}
	// Partial first line (no trailing newline) is not cached, so once finished it is read.
	if got := cache.Line(partialPath, ownPath, valid); len(got) != 0 {
		t.Fatalf("partial line = %v, want empty", got)
	}
	write("partial", `{"type":"user","forkedFrom":{"sessionId":"root"}}`+"\n")
	if got := cache.Line(partialPath, ownPath, valid); !slices.Equal(got, []string{"root"}) {
		t.Fatalf("completed partial line = %v, want [root]", got)
	}

	// Cycles terminate without infinite recursion.
	if got := cache.Line(cycleAPath, ownPath, valid); !slices.Equal(got, []string{"cycleB", "cycleA"}) {
		t.Fatalf("cycle line = %v, want [cycleB cycleA]", got)
	}
	// Invalid forkedFrom ID stops cleanly.
	if got := cache.Line(invalidPath, ownPath, valid); len(got) != 0 {
		t.Fatalf("invalid id line = %v, want empty", got)
	}

	// AliasesOf stops at own id or another listed row, then appends unique unlisted earlier IDs.
	listed := func(id string) bool { return id == "other" }
	got := AliasesOf("root", "now", []string{"before1", "other", "now", "root", "before2", "before1"}, listed, []string{"mid", "root", "ancient"})
	want := []string{"now", "mid", "before1", "before2"}
	if !slices.Equal(got, want) {
		t.Fatalf("AliasesOf = %v, want %v", got, want)
	}
	gotListed := AliasesOf("paseo-1", "mine", nil, listed, []string{"other", "behind"})
	if !slices.Equal(gotListed, []string{"mine"}) {
		t.Fatalf("AliasesOf stopped at listed row = %v, want [mine]", gotListed)
	}
}
