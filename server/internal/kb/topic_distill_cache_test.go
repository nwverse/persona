package kb

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const distillTestSummary = "Scope for the release"

func distillTestEngine(t testing.TB) *Engine {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{Store: s}
}

func seedDistillChat(t testing.TB, s *Store, c *Chat, summary string, mark *topicMark) {
	t.Helper()
	if err := s.PutChat(c); err != nil {
		t.Fatal(err)
	}
	if summary != "" {
		if err := writeFile(s.path(KindChat, c.ID, "summary.md"), []byte(summary)); err != nil {
			t.Fatal(err)
		}
	}
	if mark != nil {
		if err := writeJSON(s.path(KindChat, c.ID, topicMarkFile), mark); err != nil {
			t.Fatal(err)
		}
	}
}

func seedDistillProject(t testing.TB, s *Store, p *Project, lines int, mtime time.Time) int64 {
	t.Helper()
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if lines == 0 {
		return 0
	}
	log := logHeader(s.Zone()) + strings.Repeat("- 2025-01-01 10:00 · Notes · Release update\n", lines)
	path := s.path(KindProject, p.Slug, "log.md")
	if err := writeFile(path, []byte(log)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return int64(len(log))
}

func requireDistillSources(t *testing.T, e *Engine, now time.Time, want ...distillSource) {
	t.Helper()
	if got := e.dueForDistill(now); !slices.Equal(got, want) {
		t.Fatalf("dueForDistill = %+v, want %+v", got, want)
	}
}

func TestDueForDistillMatchesLegacyOrder(t *testing.T) {
	e := distillTestEngine(t)
	s := e.Store
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-24 * time.Hour)
	changed := topicMark{At: old, Summary: summaryHash("Previous scope")}
	unchanged := topicMark{At: old, Summary: summaryHash(distillTestSummary)}
	for _, x := range []struct {
		id, kind, importance, summary string
		relevance                     int
		mark                          *topicMark
	}{
		{"chat-bot", "bot", "P1", distillTestSummary, 55, nil},
		{"chat-changed", "group", "P2", distillTestSummary, 55, &changed},
		{"chat-empty", "group", "P1", " \t\n", 55, &changed},
		{"chat-first", "group", "P1", distillTestSummary, 80, nil},
		{"chat-missing-summary", "group", "P1", "", 55, &changed},
		{"chat-low-importance", "group", "P3", distillTestSummary, 55, nil},
		{"chat-recent", "group", "P1", distillTestSummary, 55, &topicMark{At: now.Add(-distillChatEvery + time.Second)}},
		{"chat-unchanged", "group", "P1", " \t" + distillTestSummary + "\n", 55, &unchanged},
	} {
		seedDistillChat(t, s, &Chat{ID: x.id, Name: x.id, Kind: x.kind,
			Tagging: Tagging{Importance: x.importance, Relevance: x.relevance}}, x.summary, x.mark)
	}
	for _, x := range []struct {
		slug, status string
		lines        int
		mtime        time.Time
		mark         *topicMark
	}{
		{"project-batch", "active", 1 + distillBatch, now, &topicMark{Lines: 1, At: old}},
		{"project-first", "active", 1, now, nil},
		{"project-ignored", "ignored", 3, old, nil},
		{"project-merged", "merged", 3, old, nil},
		{"project-missing-log", "active", 0, now, nil},
		{"project-quiet", "active", 2, now.Add(-distillQuiet), &topicMark{Lines: 1, At: old}},
		{"project-recent", "active", 2, now, &topicMark{Lines: 1, At: old}},
		{"project-shorter", "active", 1, old, &topicMark{Lines: 2, At: old}},
		{"project-unchanged", "active", 2, old, &topicMark{Lines: 2, At: old}},
	} {
		size := seedDistillProject(t, s, &Project{Slug: x.slug, Name: x.slug, Status: x.status,
			Tagging: Tagging{Relevance: 55}}, x.lines, x.mtime)
		if x.mark != nil {
			if x.slug == "project-unchanged" {
				x.mark.Size = size
			}
			if err := writeJSON(s.path(KindProject, x.slug, topicMarkFile), x.mark); err != nil {
				t.Fatal(err)
			}
		}
	}

	want := []distillSource{
		{KindChat, "chat-first", 80},
		{KindProject, "project-batch", 55},
		{KindProject, "project-first", 55},
		{KindProject, "project-quiet", 55},
		{KindChat, "chat-changed", 55},
	}
	requireDistillSources(t, e, now, want...)
	requireDistillSources(t, e, now, want...)
	requireDistillSources(t, e, now.Add(time.Second), append(want, distillSource{KindChat, "chat-recent", 55})...)
}

func TestDueForDistillReusesUnchangedFiles(t *testing.T) {
	e := distillTestEngine(t)
	s := e.Store
	now := time.Now().UTC()
	old := now.Add(-24 * time.Hour)
	seedDistillChat(t, s, &Chat{ID: "stable", Kind: "group"}, distillTestSummary,
		&topicMark{At: old, Summary: summaryHash(distillTestSummary)})
	seedDistillChat(t, s, &Chat{ID: "cooling", Kind: "group"}, distillTestSummary, &topicMark{At: now})
	size := seedDistillProject(t, s, &Project{Slug: "stable", Name: "Stable"}, 1, old)
	if err := writeJSON(s.path(KindProject, "stable", topicMarkFile), topicMark{At: old, Lines: 1, Size: size}); err != nil {
		t.Fatal(err)
	}

	requireDistillSources(t, e, now)
	if marks, summaries := s.topicMarks.reads, s.distillHashes.reads; marks != 3 || summaries != 1 {
		t.Fatalf("cold reads = %d marks, %d summaries, want 3 marks, 1 summary", marks, summaries)
	}
	requireDistillSources(t, e, now)
	if marks, summaries := s.topicMarks.reads, s.distillHashes.reads; marks != 3 || summaries != 1 {
		t.Fatalf("warm scan opened files again: %d mark and %d summary reads total", marks, summaries)
	}
}

func TestDueForDistillSeesExternalSummaryAndMarkChanges(t *testing.T) {
	e := distillTestEngine(t)
	s := e.Store
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-24 * time.Hour)
	c := &Chat{ID: "chat", Kind: "group"}
	seedDistillChat(t, s, c, "First summary", &topicMark{At: old, Summary: summaryHash("First summary")})
	path := s.path(KindChat, c.ID, "summary.md")
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	markPath := s.path(KindChat, c.ID, topicMarkFile)
	if err := os.Chtimes(markPath, old, old); err != nil {
		t.Fatal(err)
	}
	requireDistillSources(t, e, now)
	if err := os.WriteFile(path, []byte("Other summary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	requireDistillSources(t, e, now, distillSource{KindChat, c.ID, 0})

	other := &Store{Dir: s.Dir}
	if err := other.putTopicMark(KindChat, c.ID, topicMark{At: now, Summary: summaryHash("Other summary")}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(markPath, now, now); err != nil {
		t.Fatal(err)
	}
	requireDistillSources(t, e, now)
}

func TestTopicMarkCacheWritesThroughOnlyOnSuccess(t *testing.T) {
	s := distillTestEngine(t).Store
	key := distillSourceKey{KindChat, "chat"}
	now := time.Now()
	want := topicMark{At: now, Summary: summaryHash(distillTestSummary)}
	if err := s.putTopicMark(key.kind, key.id, topicMark{At: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.putTopicMark(key.kind, key.id, want); err != nil {
		t.Fatal(err)
	}
	entry, ok := s.topicMarks.entries[key]
	if !ok || !entry.value.At.Equal(want.At) || entry.value.Summary != want.Summary {
		t.Fatalf("write-through entry = %+v, present = %t", entry, ok)
	}
	reads := s.topicMarks.reads
	if got := s.topicMark(key.kind, key.id); got != entry.value || s.topicMarks.reads != reads {
		t.Fatalf("mark after successful write = %+v, want cache hit for %+v", got, entry.value)
	}

	path := s.path(key.kind, key.id, topicMarkFile)
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.putTopicMark(key.kind, key.id, topicMark{}); err == nil {
		t.Fatal("overwriting a directory with a mark succeeded")
	}
	if got := s.topicMarks.entries[key]; got != entry || s.topicMarks.reads != reads {
		t.Fatalf("failed write changed the cache from %+v to %+v", entry, got)
	}
}

func TestDueForDistillDropsDeletedSourceEntries(t *testing.T) {
	e := distillTestEngine(t)
	s := e.Store
	now := time.Now().UTC()
	chat := &Chat{ID: "chat", Name: "Chat", Kind: "group"}
	mark := topicMark{At: now.Add(-24 * time.Hour), Summary: summaryHash(distillTestSummary)}
	seedDistillChat(t, s, chat, distillTestSummary, &mark)
	requireDistillSources(t, e, now)
	key := distillSourceKey{KindChat, chat.ID}
	if len(s.topicMarks.entries) != 1 || len(s.distillHashes.entries) != 1 {
		t.Fatal("the source did not populate both caches")
	}
	if err := os.RemoveAll(s.path(key.kind, key.id)); err != nil {
		t.Fatal(err)
	}
	requireDistillSources(t, e, now)
	if len(s.topicMarks.entries) != 0 || len(s.distillHashes.entries) != 0 {
		t.Fatal("the deleted source still has cached values")
	}
	seedDistillChat(t, s, &Chat{ID: chat.ID, Name: chat.Name, Kind: chat.Kind}, distillTestSummary, nil)
	requireDistillSources(t, e, now, distillSource{key.kind, key.id, 0})
}

func BenchmarkDueForDistillUnchanged(b *testing.B) {
	e := distillTestEngine(b)
	s := e.Store
	now := time.Now().UTC()
	old := now.Add(-24 * time.Hour)
	for i := range 500 {
		id := fmt.Sprintf("chat-%03d", i)
		summary := strings.Repeat("A release update for "+id+".\n", 100)
		at := old
		if i%2 == 0 {
			at = now.Add(-time.Hour)
		}
		seedDistillChat(b, s, &Chat{ID: id, Name: id, Kind: "group"}, summary,
			&topicMark{At: at, Summary: summaryHash(strings.TrimSpace(summary))})
	}
	for i := range 50 {
		id := fmt.Sprintf("project-%03d", i)
		size := seedDistillProject(b, s, &Project{Slug: id, Name: id}, 8, old)
		if err := writeJSON(s.path(KindProject, id, topicMarkFile), topicMark{At: old, Lines: 8, Size: size}); err != nil {
			b.Fatal(err)
		}
	}
	if got := e.dueForDistill(now); len(got) != 0 {
		b.Fatalf("unexpected due sources: %+v", got)
	}
	b.ReportAllocs()
	for b.Loop() {
		e.dueForDistill(now)
	}
}
