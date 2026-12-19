package kb

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestRepeatedMetadataKeepsFileAndCache(t *testing.T) {
	s := metaCacheTestStore(t)
	item := metaCacheTestItem(KindDoc, "entry")
	item.SensitiveCategories = []string{"finance"}
	if err := s.PutItem(item); err != nil {
		t.Fatal(err)
	}
	list := s.Items(KindDoc)
	before := s.itemMeta.reads.Load()
	path := s.entityPath(KindDoc, item.ID)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		copy := *list[0]
		copy.SensitiveCategories = nil
		if err := s.PutItem(&copy); err != nil {
			t.Fatal(err)
		}
		list = s.Items(KindDoc)
	}
	if next, err := os.Stat(path); err != nil || !os.SameFile(info, next) || s.itemMeta.reads.Load() != before {
		t.Fatalf("replay replaced file or evicted cache: %v", err)
	}
	changed := *list[0]
	changed.Title = "Revised"
	changed.SensitiveCategories = []string{"health"}
	if err := s.PutItem(&changed); err != nil {
		t.Fatal(err)
	}
	got := s.Items(KindDoc)[0]
	if got.Title != changed.Title || !slices.Contains(got.SensitiveCategories, "finance") || !slices.Contains(got.SensitiveCategories, "health") {
		t.Fatalf("stale metadata: %+v", got)
	}
	if full, ok := s.Item(KindDoc, item.ID); !ok || full.Content != item.Content {
		t.Fatal("list write changed body")
	}
}

func TestProjectReplayAndConcurrentCatalogRefresh(t *testing.T) {
	s := metaCacheTestStore(t)
	p := &Project{Slug: "sample", Name: "Sample"}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	stamp := p.Updated
	if err := s.PutProject(p); err != nil || !stamp.Equal(p.Updated) {
		t.Fatalf("duplicate changed stamp: %v", err)
	}
	s.indexMu.Lock()
	var group sync.WaitGroup
	const requests = 8
	for range requests {
		group.Go(func() {
			if _, err := s.WriteIndex(); err != nil {
				t.Error(err)
			}
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.indexRequested.Load() < requests && time.Now().Before(deadline) {
		<-time.After(time.Millisecond)
	}
	s.indexMu.Unlock()
	group.Wait()
	if s.indexWritten != requests {
		t.Fatal("missed catalog request")
	}
	p.Name = "Revised"
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.WriteIndex(); err != nil || !changed {
		t.Fatalf("later change lost: %v", err)
	}
}

func TestMomentReplaySkipsRenderedFiles(t *testing.T) {
	s := metaCacheTestStore(t)
	p := &MomentPost{ID: "entry", Text: "Original", At: time.Now().UTC()}
	save := func() {
		t.Helper()
		if err := s.PutMomentPost(p, []MomentComment{}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.WriteMomentIndex(); err != nil {
			t.Fatal(err)
		}
	}
	stat := func(path string) os.FileInfo {
		t.Helper()
		info, err := os.Stat(filepath.Join(s.Dir, "moments", path))
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	save()
	md, index := stat("posts/entry.md"), stat("index.jsonl")
	p.SeenAt = time.Now().UTC()
	save()
	if !os.SameFile(md, stat("posts/entry.md")) || !os.SameFile(index, stat("index.jsonl")) {
		t.Fatal("observation replaced rendered files")
	}
	p.Text = "Revision"
	save()
	if os.SameFile(md, stat("posts/entry.md")) || os.SameFile(index, stat("index.jsonl")) {
		t.Fatal("missed content change")
	}
}
