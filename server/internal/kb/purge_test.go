package kb

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/memorypurge"
)

func TestPurgeMixedSourceArtifactRecomputed(t *testing.T) {
	m := &topicModel{replies: []string{`{"summary":"Retained source only","one_line":"Retained source only"}`}}
	e := testEngine(t, m)
	s := e.Store
	for _, c := range []Chat{
		{ID: "erase-a", Source: "erase", Name: "A"},
		{ID: "keep-b", Source: "keep", Name: "B"},
	} {
		if err := s.PutChat(&c); err != nil {
			t.Fatal(err)
		}
	}
	p := &Project{Slug: "mixed", Name: "Mixed project", Status: "active", Chats: []string{"erase-a", "keep-b"},
		OneLine: "Deleted material and retained material", SummaryOrigin: OriginAgent}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSummary(KindProject, p.Slug, "Deleted material and retained material"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog(p.Slug, time.Now(), "A", "Deleted material"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog(p.Slug, time.Now(), "B", "Retained material"); err != nil {
		t.Fatal(err)
	}
	putTopic(t, e, &Topic{Slug: "topic", Name: "Topic"}, topicFile{Points: []TopicPoint{
		{ID: "p1", Kind: "fact", Text: "Deleted material and retained material", Sources: []TopicSource{{Kind: KindChat, ID: "erase-a"}, {Kind: KindChat, ID: "keep-b"}}},
		{ID: "p2", Kind: "fact", Text: "Only retained", Sources: []TopicSource{{Kind: KindChat, ID: "keep-b"}}},
	}})
	if err := s.putTopicMark(KindChat, "keep-b", topicMark{Summary: "previous"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PurgeSourceWithIndex("erase", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.VerifyForgottenSource(t.Context(), "erase", nil); err != nil {
		t.Fatal(err)
	}
	p, ok := s.Project("mixed")
	if !ok || !p.Dirty || p.OneLine != "" || s.Summary(KindProject, "mixed") != "" || strings.Contains(strings.Join(s.timeline("mixed"), "\n"), "Deleted material") {
		t.Fatalf("project still has stale derived text: %+v", p)
	}
	f := topicFileOf(t, e, "topic")
	if len(f.Points) != 1 || f.Points[0].ID != "p2" || s.topicMark(KindChat, "keep-b").Summary != "" {
		t.Fatalf("mixed point was reused or live source not scheduled: %+v", f)
	}
	if err := e.refreshProject(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if len(m.asked) != 1 || strings.Contains(m.asked[0], "Deleted material") || !strings.Contains(m.asked[0], "Retained material") ||
		!strings.Contains(s.Summary(KindProject, "mixed"), "Retained source only") {
		t.Fatalf("recomputed summary %q; model inputs %v", s.Summary(KindProject, "mixed"), m.asked)
	}
}

func TestPurgeLateCompressionCannotWriteRecreatedChat(t *testing.T) {
	m := &topicModel{replies: []string{`{"summary":"Stale generation","one_line":"Stale generation"}`}}
	e := testEngine(t, m)
	src := &fakeSource{}
	at := time.Now().Add(-time.Hour)
	sc := SourceChat{ID: "old", Name: "Chat", Kind: "group"}
	if _, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: "one", At: at, Text: "Old content"}}); err != nil {
		t.Fatal(err)
	}
	id := ChatID(src.Name(), sc.ID)
	c, ok := e.Store.Chat(id)
	if !ok {
		t.Fatal("missing chat")
	}
	m.during = func() {
		if _, err := e.PurgeSourceWithIndex(src.Name(), nil, nil); err != nil {
			t.Error(err)
			return
		}
		if _, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: "two", At: at.Add(time.Minute), Text: "New content"}}); err != nil {
			t.Error(err)
		}
	}
	if err := e.Compress(t.Context(), c); !errors.Is(err, memorypurge.ErrRevoked) {
		t.Fatalf("late compression returned %v", err)
	}
	if sum := e.Store.Summary(KindChat, id); strings.Contains(sum, "Stale generation") {
		t.Fatalf("stale model output was written: %s", sum)
	}
}
