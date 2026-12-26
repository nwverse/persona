package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func buildBoundArchive(t testing.TB, n int) *Engine {
	t.Helper()
	e, dir := tierTestEngine(t)
	now := time.Date(2026, 3, 12, 0, 0, 0, 0, time.UTC)
	e.SetClock(func() time.Time { return now })
	for i := range n {
		date := now.AddDate(0, 0, i-n)
		title, body := "Archive", "sandstone"
		if i%7 == 0 || i == n-1 {
			title, body = "sandstone", "Notes"
		}
		if i%17 == 0 {
			body = "sand stone scattered"
		}
		tierWrite(t, dir, fmt.Sprintf("docs/file-%05d.json", i), fmt.Sprintf(`{"id":"file-%05d","title":%q,"content":%q,"modified_at":%q}`, i, title, body, date.Format(time.RFC3339)))
	}
	tierWrite(t, dir, "projects/example/summary.md", "sandstone\ncedar\nchalk\n")
	tierWrite(t, dir, "recordings/example/meta.json", `{"id":"example","title":"Workshop","started_at":"2026-03-10T00:00:00Z"}`)
	tierWrite(t, dir, "recordings/example/transcript.md", "quarryvisit sandstone\n")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSearchBoundParityAndGlobalPriority(t *testing.T) {
	for _, n := range []int{67, 1100} {
		e := buildBoundArchive(t, n)
		want := stage1SearchCoverage(e, "sandstone", nil)
		smallSegments(t)
		updateIndex(t, e)
		cold := &Engine{Store: e.Store}
		cold.SetClock(e.now)
		got := stage1SearchCoverage(cold, "sandstone", nil)
		if !reflect.DeepEqual(got, want) || !strings.Contains(got.text, fmt.Sprintf("file-%05d", n-1)) {
			t.Fatalf("ranking or coverage changed: %+v vs %+v", got, want)
		}
		if n > 1000 && e.Store.search.directory.Load() != nil && cold.find.reads.Load() >= int64(n) {
			t.Fatal("the best title in the last batch did not prune any reads")
		}
		for _, q := range []string{"cedar chalk", "quarryvisit", "chalk sandstone", "absentword"} {
			fast := stage1SearchCoverage(cold, q, nil)
			e.Store.search.broken.Store(true)
			full := stage1SearchCoverage(e, q, nil)
			e.Store.search.broken.Store(false)
			if !reflect.DeepEqual(fast, full) {
				t.Fatalf("%s: %+v vs %+v", q, fast, full)
			}
		}
	}
}

func TestSearchPhysicalSnapshotInvalidation(t *testing.T) {
	e := buildBoundArchive(t, 32)
	updateIndex(t, e)
	req := newSearchRequest(t.Context(), e, "", false, nil)
	filter := e.searchFilter(words("quarryvisit"))
	req.prepare(filter)
	if req.directory != nil && (req.didWalk || len(req.order.files) != 1) {
		t.Fatalf("unexpected candidate vector: %d", len(req.order.files))
	}
	writeOld(t, e, "docs/file-00000.json", `{"id":"one","title":"externaladdition"}`, 2*time.Hour)
	writeOld(t, e, "docs/brandnew.md", "externaladdition", 2*time.Hour)
	if got := stage1SearchCoverage(e, "externaladdition", nil); got.total != 2 {
		t.Fatalf("missed an external edit: %+v", got)
	}
	e.Store.bumpMutationVersion()
	req.prepare(filter)
	if !req.didWalk {
		t.Fatal("store version drift retained an old snapshot")
	}
	updateIndex(t, e)
	if v, _ := e.Store.verifiedDirectory(filter.snap); v != nil {
		t.Fatal("accepted a superseded segment set")
	}
	v := e.Store.search.directory.Load()
	if v != nil {
		v.mu.Lock()
		v.watch.close()
		v.mu.Unlock()
	}
	if got := stage1SearchCoverage(e, "externaladdition", nil); got.total != 2 {
		t.Fatal(got)
	}
}

func TestSourceHintFallback(t *testing.T) {
	e := buildBoundArchive(t, 19)
	smallSegments(t)
	updateIndex(t, e)
	const rel = "docs/file-00018.json"
	want := stage1SearchCoverage(e, "sandstone", nil)
	snap := e.Store.search.current()
	if v := e.Store.search.directory.Load(); v != nil {
		hint := v.hints[rel]
		for _, bad := range []sourceHint{{}, {stamp: fileTime{mod: 1, ok: true}, at: time.Unix(1, 0)}, {stamp: hint.stamp}} {
			v.hints[rel] = bad
			if got := stage1SearchCoverage(e, "sandstone", nil); !reflect.DeepEqual(got, want) {
				t.Fatal(got)
			}
		}
		delete(v.hints, rel)
		if got := stage1SearchCoverage(e, "sandstone", nil); !reflect.DeepEqual(got, want) {
			t.Fatal(got)
		}
	}
	if err := os.WriteFile(snap.segs[0].path, []byte("damaged segment"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := stage1SearchCoverage(e, "sandstone", nil); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestRecordingIndexAndCacheHonorBothJournals(t *testing.T) {
	for _, journal := range []string{recordingJournal, kbdocCommitJournalFile} {
		t.Run(journal, func(t *testing.T) {
			e := buildBoundArchive(t, 2)
			updateIndex(t, e)
			const rel = "recordings/example/transcript.md"
			if _, ok := indexHolds(t, e.Store.Dir)[rel]; !ok {
				t.Fatal("clean transcript not indexed")
			}
			load := func() *recordingProjection {
				r := e.Store.recordingSearchSourceContext(t.Context())
				r.shared = &e.find
				return r.projection("example")
			}
			old := load()
			if load() != old {
				t.Fatal("clean recording was not reused")
			}
			before, err := e.Store.recordingDiskSnapshot("example")
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(recordingUndo{Version: 1, ID: "example", Files: before})
			if err != nil {
				t.Fatal(err)
			}
			tierWrite(t, e.Store.Dir, "recordings/example/"+journal, string(data))
			writeOld(t, e, rel, "unacceptedtranscript", 2*time.Hour)
			writeOld(t, e, "recordings/example/meta.json", `{"id":"example","title":"unacceptedtitle"}`, 2*time.Hour)
			updateIndex(t, e)
			if load() == old {
				t.Fatal("journal reused a clean cache entry")
			}
			for _, q := range []string{"quarryvisit", "unacceptedtranscript", "unacceptedtitle"} {
				got := stage1SearchCoverage(e, q, nil)
				if (got.hitCount > 0) != (q == "quarryvisit") {
					t.Fatalf("%s: %+v", q, got)
				}
			}
			if indexEverHolds(t, e.Store.Dir, rel, gramKey('u', 'n', 'a')) {
				t.Fatal("rejected text entered postings")
			}
			tierWrite(t, e.Store.Dir, "recordings/example/"+journal, "{")
			if got := stage1SearchCoverage(e, "unacceptedtranscript", nil); got.total != 0 {
				t.Fatal(got)
			}
		})
	}
}

func TestSearchTextBudgetAndConcurrentAdmission(t *testing.T) {
	e := buildBoundArchive(t, 12)
	updateIndex(t, e)
	p := func(i int) string { return filepath.Join(e.Store.Dir, fmt.Sprintf("docs/file-%05d.json", i)) }
	first, _, ok := e.find.text(p(0), 1)
	if !ok {
		t.Fatal("missing file")
	}
	limit := int64(first.cost()*2 + 64)
	e.SetFindCacheLimits(limit, 128)
	for _, i := range []int{1, 0, 2, 2} {
		e.find.text(p(i), 1)
	}
	if e.find.texts[p(2)] == nil || e.find.texts[p(0)] == nil || e.find.texts[p(1)] != nil {
		t.Fatal("second touch failed to replace the least recent entry")
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 12 {
				e.find.text(p((i+j)%12), 2)
				e.SetFindCacheLimits(limit, 128)
				if got := stage1SearchCoverage(e, "quarryvisit", nil); got.total != 1 {
					t.Errorf("lost recording: %+v", got)
				}
			}
		}()
	}
	wg.Wait()
	n, bytes := 0, 0
	for entry := e.find.oldest; entry != nil; entry = entry.newer {
		n++
		if n > len(e.find.texts) {
			t.Fatal("cycle in cache")
		}
		bytes += entry.cost()
	}
	if bytes != e.find.bytes || int64(bytes) > limit || n != len(e.find.texts) {
		t.Fatalf("entries %d, retained %d, charged %d", n, bytes, e.find.bytes)
	}
}

func BenchmarkSearchBounded(b *testing.B) {
	for _, q := range []string{"sandstone", "cedar chalk", "quarryvisit"} {
		for _, indexed := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/indexed=%v", q, indexed), func(b *testing.B) {
				e := buildBoundArchive(b, 1200)
				if indexed {
					if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					if got := stage1SearchCoverage(e, q, nil); got.hitCount == 0 {
						b.Fatal(got)
					}
				}
			})
		}
	}
}
