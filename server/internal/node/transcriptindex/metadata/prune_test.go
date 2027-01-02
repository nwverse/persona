package metadata

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
)

// An entry read again between the snapshot and the re-lock is left alone (the file may be back by then); a gone one
// leaves the cache and is not stat'ed again, its directory kept.
func TestPruneGoneMetasKeepsEntriesReadMeanwhile(t *testing.T) {
	dir := t.TempDir()
	n := testReader()
	back, gone := filepath.Join(dir, "back.jsonl"), filepath.Join(dir, "gone.jsonl")
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, p := range []string{back, gone} {
		n.cache.Metas().Put(p, FromTail(transcripttail.QuickMeta{Size: 10, Cwd: "/work/project/f1", Mtime: at, Title: "old"}).WithReadAt(time.Now()))
		n.cache.Scans().Put(p, &Scan{})
	}
	check := n.pruneCandidates(nil)
	if len(check) != 2 {
		t.Fatalf("candidates: %v", check)
	}
	fresh := FromTail(transcripttail.QuickMeta{Size: 20, Cwd: "/work/project/f1", Title: "new"}).WithReadAt(time.Now().Add(time.Second))
	n.cache.Metas().Put(back, fresh) // what n.meta leaves when it reads the file again in between
	n.dropGoneMetas(check, []string{back, gone})
	if !reflect.DeepEqual(n.cache.Metas().Value(back), fresh) || n.cache.Scans().Value(back) == nil {
		t.Errorf("an entry read again was pruned: %+v", n.cache.Metas().Value(back))
	}
	if m, ok := n.cache.Metas().Get(gone); ok || n.cache.Scans().Value(gone) != nil {
		t.Errorf("gone entry not pruned: %+v", m)
	}
	if want := map[string]time.Time{"/work/project/f1": at}; !reflect.DeepEqual(n.cache.GoneDirs().Snapshot(), want) {
		t.Errorf("directories of the gone transcripts: %v, want %v", n.cache.GoneDirs().Snapshot(), want)
	}
	if check := n.pruneCandidates(nil); len(check) != 1 {
		t.Errorf("candidates after the prune: %v, want only the entry read again", check)
	}
}

// backgroundTasks forgets a transcript that was deleted, so a file made again at that path is scanned from its start.
func TestBackgroundTasksForgetsDeletedTranscript(t *testing.T) {
	src := pruneSources(t)[0]
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	n := testReader()
	n.BackgroundTasks(path)
	if sc := n.cache.Scans().Value(path); sc == nil || len(sc.meta.Background) == 0 {
		t.Fatal("the fixture should have background tasks")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	n.BackgroundTasks(path)
	if n.cache.Scans().Len() != 0 {
		t.Fatalf("a deleted transcript's scan stays: %d entries", n.cache.Scans().Len())
	}
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	n.BackgroundTasks(path)
	if sc := n.cache.Scans().Value(path); sc == nil || sc.off != int64(len(src)) || len(sc.meta.Background) == 0 {
		t.Fatal("a transcript made again is scanned from its start")
	}
}

// scanOffline prunes at most once a minute, and the transcripts it globs are not stat'ed for it.

func pruneSources(t *testing.T) [][]byte {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "transcript", "testdata", name))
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
