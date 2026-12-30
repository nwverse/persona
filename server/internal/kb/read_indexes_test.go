package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

func catalogRow(slug, name string, aliases ...string) recallProject {
	return recallProject{slug, name, aliases}
}

func sameKind(a, b string) bool { return a == b }

func TestReadCountsPerActiveMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var windows []time.Time
		var emitted []readTotals
		c := &readCounts{emit: func(start time.Time, totals readTotals) {
			windows = append(windows, start)
			emitted = append(emitted, totals)
		}}
		first := time.Now().Truncate(time.Minute)
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				for event := range readEvents {
					for n := 0; n <= event; n++ {
						c.add(event)
					}
				}
			})
		}
		wg.Wait()
		c.flush(first) // elapsed timer fired before the wall-clock boundary
		if len(emitted) != 0 {
			t.Fatal("early timer split an active minute")
		}
		c.add(projectRequest)
		<-time.After(time.Minute + time.Second)
		synctest.Wait()
		c.add(chatRequest)
		c.flush(first) // delayed timer from the previous minute
		<-time.After(3 * time.Minute)
		synctest.Wait()
		if !slices.Equal(windows, []time.Time{first, first.Add(time.Minute)}) ||
			!slices.Equal(emitted, []readTotals{{33, 64, 96, 128, 160, 192}, {chatRequest: 1}}) {
			t.Fatalf("windows %v, counts %v", windows, emitted)
		}
	})
}

// Use an old directory timestamp even under the virtual clock.
func settleListing(t testing.TB, path string) {
	t.Helper()
	old := time.Unix(1, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestReadIndexesConcurrentColdHits(t *testing.T) {
	s := testEngine(t, nil).Store
	if err := s.PutProject(&Project{Slug: "sample", Name: "  Sample\n Project ", Aliases: []string{"Alpha", "Alpha"}, Goal: strings.Repeat("long", 4096)}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutChat(&Chat{ID: "c", Source: "sample", Name: "Team", Kind: "group", People: []string{"person"}}); err != nil {
		t.Fatal(err)
	}
	settleListing(t, filepath.Join(s.Dir, KindProject))
	settleListing(t, filepath.Join(s.Dir, KindChat))
	synctest.Test(t, func(t *testing.T) {
		c := &readCounts{emit: func(time.Time, readTotals) {}}
		s.reads.counts = c
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				rows := RecallProjects(s, catalogRow)
				if !reflect.DeepEqual(rows, []recallProject{{"sample", "Sample Project", []string{"Alpha", "Alpha"}}}) {
					t.Errorf("projects %v", rows)
					return
				}
				rows[0].aliases[0], rows[0].name = "changed", "changed"
				chat, ambiguous := s.ChatByName("sample", "Team", "group", sameKind)
				if ambiguous || chat == nil || chat.People[0] != "person" {
					t.Errorf("chat %v, ambiguous %t", chat, ambiguous)
					return
				}
				chat.People[0] = "changed"
				ids := s.IDs(KindChat)
				if !slices.Equal(ids, []string{"c"}) {
					t.Errorf("ids %v", ids)
					return
				}
				ids[0] = "changed"
			})
		}
		wg.Wait()
		if want := (readTotals{32, 1, 32, 1, 34, 2}); c.totals != want {
			t.Fatalf("cold hits %v, want %v", c.totals, want)
		}
		<-time.After(readIndexTTL)
		RecallProjects(s, catalogRow)
		s.ChatByName("sample", "Team", "group", sameKind)
		if want := (readTotals{33, 2, 33, 2, 36, 4}); c.totals != want {
			t.Fatalf("expired %v, want %v", c.totals, want)
		}
	})
}

func TestReadIndexInvalidation(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	for _, status := range []string{"paused", "ignored", "merged", "done"} {
		if err := s.PutProject(&Project{Slug: status, Name: status, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	settleListing(t, filepath.Join(s.Dir, KindProject))
	if got := RecallProjects(s, catalogRow); len(got) != 2 || got[0].slug != "done" || got[1].slug != "paused" {
		t.Fatalf("visibility or order %v", got)
	}
	p, _ := s.Project("done")
	p.Aliases = []string{"New"}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if got := RecallProjects(s, catalogRow); !slices.Equal(got[0].aliases, p.Aliases) {
		t.Fatalf("stale project %v", got)
	}
	lookup := func(name string) *Chat {
		c, _ := s.ChatByName("sample", name, "dm", sameKind)
		return c
	}
	if lookup("Before") != nil {
		t.Fatal("unexpected initial chat")
	}
	c := &Chat{ID: "sample-c", Source: "sample", Name: "Before", Kind: "dm"}
	if err := s.PutChat(c); err != nil {
		t.Fatal(err)
	}
	settleListing(t, filepath.Join(s.Dir, KindChat))
	if lookup("Before") == nil {
		t.Fatal("stale negative lookup")
	}
	c.Name = "After"
	if err := s.PutChat(c); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.reads.dirs.Load(KindChat); ok {
		t.Fatal("edit retained directory snapshot")
	}
	if lookup("Before") != nil || lookup("After") == nil {
		t.Fatal("stale chat name")
	}
	if _, err := e.ForgetSource("sample"); err != nil {
		t.Fatal(err)
	}
	if lookup("After") != nil || len(s.IDs(KindChat)) != 0 {
		t.Fatal("forgotten chat returned")
	}
}

func TestDirectoryChangesAndRetry(t *testing.T) {
	s := testEngine(t, nil).Store
	dir := filepath.Join(s.Dir, KindPerson)
	check := func(want ...string) {
		t.Helper()
		got, err := s.entityIDs(KindPerson)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("got %v, %v, want %v", got, err, want)
		}
	}
	settleListing(t, dir)
	check()
	if err := os.Mkdir(filepath.Join(dir, "z"), 0700); err != nil {
		t.Fatal(err)
	}
	check("z")
	if err := os.WriteFile(filepath.Join(dir, "a.json"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	check("a", "z")
	if err := os.Remove(filepath.Join(dir, "a.json")); err != nil {
		t.Fatal(err)
	}
	check("z")
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.entityIDs(KindPerson); err == nil {
			t.Fatal("directory error hidden")
		}
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	check()
	if err := os.MkdirAll(filepath.Join(dir, "new"), 0700); err != nil {
		t.Fatal(err)
	}
	check("new")
}

func TestReadSnapshotStateMachine(t *testing.T) {
	dir := t.TempDir()
	settleListing(t, dir)
	rapid.Check(t, func(rt *rapid.T) {
		var cache readSnapshot[int]
		var version uint64
		var scans, want int
		valid := false
		for _, op := range rapid.SliceOfN(rapid.IntRange(0, 5), 1, 50).Draw(rt, "operations") {
			switch op {
			case 1:
				version++
				valid = false
			case 2:
				cache.expires = time.Time{}
				valid = false
			}
			before := scans
			got, err := cache.load(dir, func() uint64 { return version }, func() (int, bool, error) {
				scans++
				switch op {
				case 3:
					version++ // concurrent write
				case 4:
					return scans, true, os.ErrPermission
				case 5:
					return scans, false, nil // over budget
				}
				return scans, true, nil
			})
			if !valid {
				want = before + 1
				valid = op < 3
			}
			if got != want || scans != want || (err != nil) != (op == 4 && before != scans) {
				rt.Fatalf("op %d, result %d, scans %d, expected %d, err %v", op, got, scans, want, err)
			}
		}
	})
}

func TestReadIndexesConcurrentWrites(t *testing.T) {
	s := testEngine(t, nil).Store
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 32 {
				s.IDs(KindProject)
				RecallProjects(s, catalogRow)
				if c, _ := s.ChatByName("sample", "One", "dm", sameKind); c != nil && c.Name != "One" {
					t.Error("wrong chat")
				}
			}
		})
	}
	for i := range 16 {
		name := fmt.Sprintf("Version %d", i)
		if err := s.PutProject(&Project{Slug: "sample", Name: name}); err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			name = "One"
		}
		if err := s.PutChat(&Chat{ID: "c", Source: "sample", Name: name, Kind: "dm"}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	rows := RecallProjects(s, catalogRow)
	c, _ := s.ChatByName("sample", "Version 15", "dm", sameKind)
	if len(rows) != 1 || rows[0].name != "Version 15" || c == nil {
		t.Fatalf("stale final state %v, %v", rows, c)
	}
}
