package kb

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestEntryIndexInvalidationAndPageIsolation(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	for _, kind := range []string{KindPerson, KindProject} {
		t.Run(kind, func(t *testing.T) {
			put := func(id, name string, sensitive bool) {
				tags := Tagging{Tags: []string{"common", id}}
				if sensitive {
					tags.SensitiveCategories = []string{"finance"}
				}
				var err error
				if kind == KindPerson {
					err = s.PutPerson(&Person{ID: id, Name: name, Tagging: tags})
				} else {
					err = s.PutProject(&Project{Slug: id, Name: name, OneLine: name, Tagging: tags})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			put("a", "first", false)
			put("b", "second", true)
			rows, err := e.indexedEntries(t.Context(), kind)
			if err != nil || len(rows) != 2 {
				t.Fatalf("list %v %v", rows, err)
			}
			next, _ := e.indexedEntries(t.Context(), kind)
			if next[0] != rows[0] || next[1] != rows[1] {
				t.Fatal("unchanged entries rebuilt")
			}
			read := func(hide bool, want int) {
				page, tags, total, err := e.ListPage(t.Context(), kind, "common", false, nil, time.Time{}, time.Time{}, 0, 1, func(sensitive bool, _ string) bool { return hide && sensitive })
				if err != nil || total != want || len(page) != min(want, 1) || hide && slices.Contains(tags, "b") {
					t.Fatalf("page %+v tags %v total %d err %v", page, tags, total, err)
				}
				if len(page) > 0 {
					page[0].Tags[0] = "mutated"
					if f := page[0].Freshness; f != nil {
						clear(f.Fields)
					}
				}
			}
			read(true, 1)
			read(false, 2)
			for _, en := range e.List(kind, "") {
				if en.Tags[0] != "common" || kind == KindProject && len(en.Freshness.Fields) == 0 {
					t.Fatal("page mutated index")
				}
			}
			put("a", "edited", true)
			read(true, 0)
			if err := os.RemoveAll(s.path(kind, "a")); err != nil {
				t.Fatal(err)
			}
			put("renamed", "new", false)
			read(true, 1)
			if all := e.List(kind, "renamed"); len(all) != 1 || all[0].Name != "new" {
				t.Fatal(all)
			}
			if err := os.RemoveAll(s.path(kind, "renamed")); err != nil {
				t.Fatal(err)
			}
			read(true, 0)
		})
	}
}

func TestProjectIndexTracksEvidenceWithoutBodyReads(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	item := metaCacheTestItem(KindDoc, "guide")
	if err := s.PutChat(&Chat{ID: "thread", Name: "Thread"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(item); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		if err := s.PutProject(&Project{Slug: fmt.Sprint("book", i), Items: []string{KindDoc + "/guide"}, Chats: []string{"thread"}}); err != nil {
			t.Fatal(err)
		}
	}
	before := s.itemFullReads.Load()
	reads := s.itemMeta.reads.Load()
	for range 2 {
		if got := len(e.List(KindProject, "")); got != 40 {
			t.Fatal(got)
		}
	}
	if s.itemFullReads.Load() != before || s.itemMeta.reads.Load()-reads > 1 {
		t.Fatal("repeated document reads")
	}
	if err := s.AppendLog("book0", time.Now(), "user", "updated"); err != nil {
		t.Fatal(err)
	}
	first, _ := projectViews(t, e, "book0")
	if err := s.PutSummary(KindChat, "thread", "changed"); err != nil {
		t.Fatal(err)
	}
	second, _ := projectViews(t, e, "book0")
	if len(first.Freshness.Evidence) == len(second.Freshness.Evidence) {
		t.Fatal("stale chat evidence")
	}
}

func TestEntryIndexConcurrentReaders(t *testing.T) {
	e := testEngine(t, nil)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 10 {
				if i == 0 {
					if err := e.Store.PutPerson(&Person{ID: "writer", Name: fmt.Sprint(j)}); err != nil {
						t.Error(err)
					}
					if err := e.Store.PutProject(&Project{Slug: "writer", OneLine: fmt.Sprint(j)}); err != nil {
						t.Error(err)
					}
				} else {
					for _, kind := range []string{KindPerson, KindProject} {
						if _, _, _, err := e.ListPage(context.Background(), kind, "", false, nil, time.Time{}, time.Time{}, 0, 10, nil); err != nil {
							t.Error(err)
						}
					}
				}
			}
		})
	}
	wg.Wait()
}

func TestRankedPagesReuseAndRefresh(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	put := func(id string, score int) {
		t.Helper()
		if err := s.PutPerson(&Person{ID: id, Name: id, LastSeen: time.Unix(100, 0).UTC(), Tagging: Tagging{Tags: []string{"all", id}, Relevance: score}}); err != nil {
			t.Fatal(err)
		}
	}
	put("c", 10)
	put("a", 10)
	put("b", 20)
	idx := &s.peopleList
	var previous []*Entry
	check := func() {
		t.Helper()
		// Rebuild independently in directory order, including equal rank ties.
		var want []Entry
		for _, id := range s.IDs(KindPerson) {
			p, ok := s.Person(id)
			if !ok {
				t.Fatal(id)
			}
			want = append(want, Entry{Kind: KindPerson, ID: p.ID, Name: p.Name, Relevance: p.Relevance, Updated: p.LastSeen, Tags: p.Tags, Importance: p.Importance})
		}
		Rank(want)
		var first *entrySelection
		var stream *searchWatch
		for i := range want {
			page, tags, total, err := e.ListPage(t.Context(), KindPerson, "all", false, nil, time.Time{}, time.Time{}, i, 1, nil)
			if err != nil || total != len(want) || len(page) != 1 || !reflect.DeepEqual(page[0], want[i]) || len(tags) == 0 || tags[0] != "all" {
				t.Fatalf("offset %d: got %+v tags %v total %d err %v, want %+v", i, page, tags, total, err, want[i])
			}
			page[0].Tags[0], tags[0] = "changed", "changed"
			// Each stable sort builds a new backing array. Hold the old one
			// live so a second sort cannot reuse its address.
			if i == 0 {
				if previous != nil && &previous[0] == &idx.ranked[0] {
					t.Fatal("mutation retained stale ranking")
				}
				previous, first, stream = idx.ranked, idx.selection.Load(), idx.watch
			}
			if &previous[0] != &idx.ranked[0] || first == nil || first != idx.selection.Load() || stream != idx.watch {
				t.Fatal("unchanged page rebuilt the snapshot")
			}
		}
	}
	check()
	if probe := newSearchWatch(s.Dir); probe != nil {
		probe.close()
		if idx.watch == nil {
			t.Fatal("local directory was not watched")
		}
	}
	put("d", 30)
	check()
	put("a", 50)
	check()
	version := s.MutationVersion()
	if err := os.WriteFile(s.entityPath(KindPerson, "c"), []byte(`{"id":"c","name":"external","tags":["all"],"relevance":80}`), 0600); err != nil {
		t.Fatal(err)
	}
	check()
	if err := os.RemoveAll(s.path(KindPerson, "a")); err != nil {
		t.Fatal(err)
	}
	check()
	if version != s.MutationVersion() {
		t.Fatal("external edits advanced the store version")
	}
	for _, tc := range []struct {
		tag             string
		since, observed time.Time
		total           int
	}{
		{"d", time.Time{}, time.Time{}, 1},
		{"all", time.Unix(101, 0), time.Time{}, 0},
		{"all", time.Time{}, time.Unix(100, 0), 2},
		{"all", time.Time{}, time.Time{}, 3},
	} {
		_, _, total, err := e.ListPage(t.Context(), KindPerson, tc.tag, false, nil, tc.since, tc.observed, 0, 1, nil)
		if err != nil || total != tc.total {
			t.Fatalf("filter %+v: total %d err %v", tc, total, err)
		}
	}
	s.SetEntryIndexCacheBytes(1)
	if idx.watch != nil || idx.selection != nil || idx.ranked != nil {
		t.Fatal("evicted rows pinned by page cache")
	}
}

func TestRankedPagesConcurrentVisibility(t *testing.T) {
	e := testEngine(t, nil)
	for _, id := range []string{"visible", "restricted"} {
		p := &Person{ID: id, Tagging: Tagging{Tags: []string{id}}}
		if id == "restricted" {
			p.SensitiveCategories = []string{"finance"}
		}
		if err := e.Store.PutPerson(p); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			allow := i%2 == 0
			hide := func(sensitive bool, _ string) bool { return sensitive && !allow }
			for range 20 {
				page, tags, total, err := e.ListPage(t.Context(), KindPerson, "", false, nil, time.Time{}, time.Time{}, 0, 2, hide)
				if err != nil || total != len(page) || len(page) == 0 || slices.Contains(tags, "restricted") != allow || !allow && (total != 1 || page[0].ID != "visible") || allow && total != 2 {
					t.Errorf("allow %v: page %+v tags %v total %d err %v", allow, page, tags, total, err)
					return
				}
				page[0].Tags[0] = "changed"
			}
		})
	}
	wg.Wait()
}

func BenchmarkRankedPeoplePage(b *testing.B) {
	s, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	e := &Engine{Store: s}
	for i := range 512 {
		if err := s.PutPerson(&Person{ID: fmt.Sprintf("person-%04d", i), Tagging: Tagging{Relevance: i % 100, Tags: []string{"all"}}}); err != nil {
			b.Fatal(err)
		}
	}
	read := func(b *testing.B, offset int) {
		page, _, total, err := e.ListPage(b.Context(), KindPerson, "all", false, nil, time.Time{}, time.Time{}, offset, 16, nil)
		if err != nil || total != 512 || len(page) != 16 {
			b.Fatalf("total %d page %d err %v", total, len(page), err)
		}
	}
	read(b, 0)
	// Leave room for all rows but no watch in the validation case.
	s.metaMu.Lock()
	s.peopleList.dropWatch()
	rowBytes := s.peopleList.bytes
	s.metaMu.Unlock()
	for _, mode := range []string{"validated", "cached"} {
		b.Run(mode, func(b *testing.B) {
			if mode == "validated" {
				s.SetEntryIndexCacheBytes(rowBytes)
			} else {
				s.SetEntryIndexCacheBytes(0)
			}
			read(b, 0)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "validated" {
					s.peopleList.selection.Store(nil)
				}
				read(b, 16*(i%32))
			}
		})
	}
}
