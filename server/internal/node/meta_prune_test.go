package node

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
)

// pruneSources are real (scrubbed) transcripts: one with background tasks still running (the start of
// claude-background.jsonl without the notifications that end them), one with a title and last words, and two with
// finished background tasks, in three working directories.
func pruneSources(t *testing.T) [][]byte {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("..", "transcript", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	bg := read("claude-background.jsonl")
	var running []byte
	for _, line := range bytes.SplitAfter(bg, []byte("\n")) {
		if !bytes.Contains(line, []byte("<task-notification>")) {
			running = append(running, line...)
		}
	}
	return [][]byte{running, read("claude-compact.jsonl"), read("claude-notifications.jsonl"), bg}
}

// writePruneTranscripts writes count transcripts into dir, cycling through pruneSources, each a minute older than the last.
func writePruneTranscripts(t *testing.T, dir string, count int, newest time.Time) []string {
	t.Helper()
	srcs := pruneSources(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, count)
	for i := range paths {
		p := filepath.Join(dir, fmt.Sprintf("cccccccc-0000-0000-0000-%012d.jsonl", i))
		if err := os.WriteFile(p, srcs[i%len(srcs)], 0o600); err != nil {
			t.Fatal(err)
		}
		at := newest.Add(-time.Duration(i) * time.Minute) // each directory's newest transcript gives its time
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}
	return paths
}

func heapInUse() int64 {
	var ms runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&ms)
	return int64(ms.HeapAlloc)
}

// A node read 1,000 transcripts that were then deleted: what it kept for each (the quick meta and the background-task
// scan) goes, all but one small entry per working directory, and the recent directories built from them stay exactly
// as they were.
func TestPruneGoneMetas(t *testing.T) {
	const count = 1000
	n := &Node{}
	dir := filepath.Join(t.TempDir(), "projects", "-work-project")
	paths := writePruneTranscripts(t, dir, count+1, time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	kept, paths := paths[count], paths[:count]

	start := heapInUse()
	for _, p := range append([]string{kept}, paths...) {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		n.metadata().Read(p, st)
	}
	if n.transcriptMetaCache.Scans().Value(paths[0]).BackgroundCount() == 0 || n.transcriptMetaCache.Metas().Value(paths[1]).Tail().LastText == "" || n.transcriptMetaCache.Metas().Value(paths[1]).Tail().Title == "" {
		t.Fatal("the fixtures should give running background tasks, a title and last words")
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	before := n.dirsByUse()
	keptMeta := n.transcriptMetaCache.Metas().Value(kept)
	wantDirs := map[string]time.Time{} // each deleted transcript's directory, with its newest one's mtime
	for _, p := range paths {
		if m := n.transcriptMetaCache.Metas().Value(p); m.Tail().Cwd != "" && m.Tail().Mtime.After(wantDirs[m.Tail().Cwd]) {
			wantDirs[m.Tail().Cwd] = m.Tail().Mtime
		}
	}
	if len(wantDirs) < 2 {
		t.Fatalf("the fixtures should run in several directories: %v", wantDirs)
	}
	held := heapInUse() - start

	n.metadata().PruneGone(map[string]bool{kept: true})
	left := heapInUse() - start
	t.Logf("%d transcripts read, then deleted: the node held %.1f MB (%.1f KB each); after the prune it holds %.1f KB (%.0f B each)",
		count, float64(held)/(1<<20), float64(held)/count/1024, float64(left)/1024, float64(left)/count)

	if n.transcriptMetaCache.Scans().Len() != 1 || n.transcriptMetaCache.Scans().Value(kept) == nil {
		t.Fatalf("background-task scans left: %d, want only the existing transcript's", n.transcriptMetaCache.Scans().Len())
	}
	if n.transcriptMetaCache.Metas().Len() != 1 {
		t.Fatalf("metas: %d entries, want only the existing transcript's", n.transcriptMetaCache.Metas().Len())
	}
	if !reflect.DeepEqual(n.transcriptMetaCache.GoneDirs().Snapshot(), wantDirs) {
		t.Errorf("directories of the gone transcripts\n got %v\nwant %v", n.transcriptMetaCache.GoneDirs().Snapshot(), wantDirs)
	}
	if !reflect.DeepEqual(n.transcriptMetaCache.Metas().Value(kept), keptMeta) {
		t.Error("an existing transcript's meta changed")
	}
	if after := n.dirsByUse(); !reflect.DeepEqual(after, before) {
		t.Errorf("recent directories changed\n got %v\nwant %v", after, before)
	}

	// A transcript made again at a pruned path is read in full, its background tasks from the start.
	src, err := os.ReadFile(kept)
	if err != nil {
		t.Fatal(err)
	}
	back := paths[4*7] // the same source as kept: count is a multiple of the four sources
	if err := os.WriteFile(back, src, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(back)
	if err != nil {
		t.Fatal(err)
	}
	m := n.metadata().Read(back, st)
	m = m.WithStampOf(keptMeta)
	if !reflect.DeepEqual(m, keptMeta) {
		t.Errorf("a transcript back at a pruned path\n got %+v\nwant %+v", m, keptMeta)
	}
	if sc := n.transcriptMetaCache.Scans().Value(back); sc == nil || sc.Offset() != st.Size() {
		t.Error("a transcript back at a pruned path should be scanned for background tasks again")
	}
}

func TestScanOfflinePrunesGoneMetas(t *testing.T) {
	n, _ := claudeHome(t)
	n.transcriptMetaCache.ClearMetaAndScans()
	dir := filepath.Join(n.home, ".claude", "projects", "-work-project")
	paths := writePruneTranscripts(t, dir, 8, time.Now()) // inside the offline window: listed, so read through n.meta
	if len(n.scanOffline()) == 0 {
		t.Fatal("the transcripts should be listed")
	}
	read := cachedMetas(n)
	deleted := 0
	for _, p := range paths[:4] {
		if _, ok := n.transcriptMetaCache.Metas().Get(p); ok {
			deleted++
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if deleted == 0 {
		t.Fatal("none of the deleted transcripts was read (the test's premise)")
	}
	n.scanOffline()
	if cached := cachedMetas(n); cached != read {
		t.Fatalf("pruned again within a minute: %d metas, want %d", cached, read)
	}
	metadata.ResetPruneTime()
	n.scanOffline()
	if cached := cachedMetas(n); cached != read-deleted {
		t.Fatalf("%d metas after the prune, want %d", cached, read-deleted)
	}
	for _, p := range paths[:4] {
		if _, ok := n.transcriptMetaCache.Scans().Get(p); ok {
			t.Errorf("%s: background-task scan kept", filepath.Base(p))
		}
	}
}

func cachedMetas(n *Node) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.transcriptMetaCache.Metas().Len()
}
