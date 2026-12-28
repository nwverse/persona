package knowledge

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestPrivateSummaryConsumer(t *testing.T) {
	c := newComponent(t, newFakeHub(), nil, Options{Dir: t.TempDir()})
	e := kbEng(t, c)
	e.Store.RecordSourceEvents = func() bool { return true }
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer"}}
	c.BindExtensions(p)
	create := true
	if _, err := e.ApplyUserWithRetain(kb.KindTopic, "atlas", kb.UserUpdate{Update: kb.Update{Name: "Research", Note: "Topic facts"}, Create: &create, OpID: "topic-edit"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{kb.KindDoc, kb.KindMeeting, kb.KindEvent} {
		if err := e.Store.PutItem(&kb.Item{Kind: kind, ID: "atlas", Content: "Reviewed specification"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	const id = "55555555-5555-4555-8555-555555555555"
	if _, err := e.PutExtensionRecording(kb.RecordingWrite{ID: id, StartedAt: now.Add(-time.Hour), Title: "Research", Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "Release review"}}, "notes", now); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "restricted", Content: "My personal phone is +1 (202) 555-0142."}); err != nil {
		t.Fatal(err)
	}
	events, err := e.Store.SourceEventReceipts(0, 8)
	if err != nil || len(events) != 6 {
		t.Fatal(events, err)
	}
	for i, source := range []kbwire.SourceID{"topic:atlas", "doc:atlas", "meeting:atlas", "event:atlas", "recording:" + id, "doc:restricted"} {
		ev := events[i]
		ref := ev.SourceRefs[0]
		if ref.SourceID != source {
			t.Fatal(ref)
		}
		resolve := func() *kbwire.RetainMaterial {
			t.Helper()
			m, err := c.retainMaterial(t.Context(), e, p.consumer, ref, nil, ev.Position)
			if err != nil {
				t.Fatal(err)
			}
			return m
		}
		p.allow = func([]string) bool { return false }
		if resolve() != nil {
			t.Fatal("grant bypass", source)
		}
		p.allow = nil
		m := resolve()
		if i == 5 {
			if m != nil {
				t.Fatal("private content escaped")
			}
			continue
		}
		if m == nil || m.SharedWithWorkers || m.Project != "" || m.Content == "" || m.Ref.SourceID != source {
			t.Fatal(source, m)
		}
		pending := pendingRetainMaterial(*m)
		pending.SharedWithWorkers = true
		if bad, err := c.retainMaterial(t.Context(), e, p.consumer, ref, pending, ev.Position); err != nil || bad != nil {
			t.Fatal("shared retry accepted", bad, err)
		}
	}
}
