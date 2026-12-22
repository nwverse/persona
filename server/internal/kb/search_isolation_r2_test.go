package kb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIndexFilesWalkDoesNotTakeSearchWalkLock(t *testing.T) {
	dir := t.TempDir()
	for i := range 40 {
		path := filepath.Join(dir, "docs", "page-"+string(rune('a'+i%26))+"-"+time.Unix(int64(i), 0).Format("150405")+".md")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("indexed text\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{Store: &Store{Dir: dir}}
	u := &indexUpdate{e: e}

	e.find.walkMu.Lock()
	defer e.find.walkMu.Unlock()
	done := make(chan struct {
		n   int
		bad string
		err error
	}, 1)
	go func() {
		ents, err := u.indexFiles(context.Background())
		bad := ""
		for _, ent := range ents {
			if !strings.HasPrefix(ent.rel, "docs/") || strings.Contains(ent.rel, ".md/") {
				bad = ent.rel
				break
			}
		}
		done <- struct {
			n   int
			bad string
			err error
		}{len(ents), bad, err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("indexFiles: %v", got.err)
		}
		if got.n != 40 {
			t.Fatalf("indexFiles returned %d files, want 40", got.n)
		}
		if got.bad != "" {
			t.Fatalf("indexFiles built a malformed relative path %q", got.bad)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("indexFiles blocked behind the foreground directory-walk lock")
	}
}

func TestIndexFilesCancellationStopsTheWalk(t *testing.T) {
	e := &Engine{Store: &Store{Dir: t.TempDir()}}
	u := &indexUpdate{e: e}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := u.indexFiles(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("indexFiles error = %v, want context.Canceled", err)
	}
}

func TestFindRecordingEntryAndHitsShareOneFrozenRevision(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(dir, KindRecording, "r1")
	if err := os.MkdirAll(rec, 0o700); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(rec, "meta.json")
	textPath := filepath.Join(rec, "transcript.md")
	if err := os.WriteFile(metaPath, []byte(`{"id":"r1","title":"Frozen title"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(textPath, []byte("frozen transcript\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := (&Store{Dir: dir}).recordingSearchSourceContext(context.Background())
	metas := cache.metas()
	if len(metas) != 1 || metas["r1"] == nil || metas["r1"].Title != "Frozen title" {
		t.Fatalf("frozen metas = %+v", metas)
	}

	// A later committed revision changes both files. The Find cache must keep serving the revision its entry list
	// used, not read the new transcript for the hit.
	if err := os.WriteFile(metaPath, []byte(`{"id":"r1","title":"Changed title"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(textPath, []byte("changed transcript\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := cache.get("r1")
	if string(files["meta.json"]) == `{"id":"r1","title":"Changed title"}` || string(files["transcript.md"]) != "frozen transcript\n" {
		t.Fatalf("hit snapshot changed after the entry snapshot: %+v", files)
	}
}

func TestExtraDirsWalkStopsImmediatelyOnCancellation(t *testing.T) {
	primary := t.TempDir()
	extra := t.TempDir()
	for i := range 100 {
		path := filepath.Join(extra, "note-"+string(rune('a'+i%26))+"-"+time.Unix(int64(i), 0).Format("150405")+".md")
		if err := os.WriteFile(path, []byte("external note without the query\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{Store: &Store{Dir: primary}, ExtraDirs: []string{extra}}

	for _, mode := range []string{"filtered", "tiered"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var visits atomic.Int64
			oldHook := extraDirWalkHook
			extraDirWalkHook = func(string) {
				if visits.Add(1) == 1 {
					cancel()
				}
			}
			t.Cleanup(func() { extraDirWalkHook = oldHook })

			switch mode {
			case "filtered":
				if _, err := e.SearchFilteredContext(ctx, "needle", false, 10, nil); err != nil {
					t.Fatal(err)
				}
			case "tiered":
				_, _, _, _, _, partial, err := e.SearchCoverageContext(ctx, "needle", "", false, 10, nil)
				if err != nil {
					t.Fatal(err)
				}
				if !partial {
					t.Fatal("canceled tiered external-directory search was not partial")
				}
			}
			if got := visits.Load(); got > 2 {
				t.Fatalf("WalkDir visited %d entries after cancellation; SkipAll did not stop it", got)
			}
		})
	}
}
