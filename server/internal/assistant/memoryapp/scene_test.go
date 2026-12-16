package memoryapp

import (
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
)

func TestMemorySceneIsolation(t *testing.T) {
	s := Scene{MemoryEntriesParams: wire.MemoryEntriesParams{Space: "team", Domain: "work", Projects: []string{"one", "two"}}}
	for _, d := range []string{"life", "health", "future"} {
		if s.Includes(Entry{Domain: d}) {
			t.Fatal(d)
		}
	}
	if s.Includes(Entry{Tags: []string{"track:life"}}) || !s.Includes(Entry{}) || !s.Includes(Entry{Domain: "general"}) {
		t.Fatal("legacy or general")
	}
	if s.Narrow("life", nil, "") || s.Narrow("work", nil, "three") || !s.Narrow("work", []string{"stance"}, "two") {
		t.Fatal("scope widening")
	}
	if s.Includes(Entry{Layer: "fact"}) || !s.Includes(Entry{Layer: "stance", Domain: "work"}) {
		t.Fatal("layers")
	}
}

func TestMemorySceneLimitedRequiresEvidence(t *testing.T) {
	p := CurrentPlace(SystemPersona, "team", "", "session")
	x := qaPlace(proto.AssistantEntryPlaceProject, "two")
	w := qaWhere("limited", []proto.AssistantEntryPlace{x}, nil)
	if !whereAllows(w, p, false) || Located(w, p, false, nil) || Located(w, p, true, nil) || !Located(w, p, false, []string{"one", "two"}) {
		t.Fatal("limited")
	}
	w.Excluded = []proto.AssistantEntryPlace{x}
	if Located(w, p, false, []string{"one", "two"}) {
		t.Fatal("excluded")
	}
}

func TestMemorySceneSpeakerAndLegacy(t *testing.T) {
	w := wire.MemoryEntry{ID: "a", Text: "example", Status: "active", Subjects: []string{"topic"}}
	e, ok, _ := FromWire(w)
	if !ok || e.Topic != "topic" || e.Guarded("") != w.Text {
		t.Fatal(e)
	}
	no := false
	w.SpeakerVerified = &no
	e, ok, _ = FromWire(w)
	if !ok || !strings.Contains(e.Guarded(""), "来源未标说话人") || !strings.Contains(e.Guarded("English"), "Verify with the user") || !strings.Contains(e.Guarded("日本語"), "発言者") {
		t.Fatal(e.Guarded(""))
	}
	w.UpdatedAt = "bad"
	if _, ok, _ := FromWire(w); ok {
		t.Fatal("invalid date")
	}
}
