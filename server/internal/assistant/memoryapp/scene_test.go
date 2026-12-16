package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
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
	if !s.Includes(Entry{Tags: []string{"SCOPE:PROJECT: Two "}}) || !s.Includes(Entry{Tags: []string{"scope:project:"}}) {
		t.Fatal("legacy project normalization")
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

func TestSceneRecallOverflowsStayReachable(t *testing.T) {
	no := false
	scene := Scene{MemoryEntriesParams: wire.MemoryEntriesParams{Domain: "work", Space: "team", Projects: []string{"demo"}, Query: "roadmap"}}
	req := scene.Request(true)
	if req.Space != "team" || req.Domain != "work" || req.Query != "roadmap" || len(req.Projects) != 1 || len(req.Layers) != 5 {
		t.Fatal(req)
	}
	pool := []Entry{
		{ID: "legacy", Text: "roadmap changed", Tags: []string{"project:demo"}},
		{ID: "other", Text: "roadmap elsewhere", Tags: []string{"scope:project:other"}},
		{ID: "hidden", Text: "roadmap personal", Domain: "health"},
		{ID: "core", Text: strings.Repeat("a", 3900), Standing: true},
	}
	live := Entry{ID: "stance", Text: "check assumptions", Layer: "stance", Domain: "work", Topic: "roadmap", SpeakerVerified: &no}
	var visible []Entry
	for _, e := range Combine([]Entry{live}, pool) {
		if scene.Includes(e) {
			visible = append(visible, e)
		}
	}
	text, items := scene.Dynamic(visible, "English", 2560, memrecall.NewTurnDedup(), strings.ToLower, func(Entry) string { return "" }, nil)
	if len(items) != 2 || strings.Contains(text, "elsewhere") || strings.Contains(text, "personal") || !strings.Contains(text, "Verify with the user") || !strings.Contains(text, "roadmap changed") {
		t.Fatal(text)
	}
	for _, lang := range []string{"English", "日本語", ""} {
		block, kept := Standing(scene.Entries(visible, lang), lang, 4096)
		if len(block) > 4096 || len(kept) == 0 {
			t.Fatal(len(block))
		}
	}
}

func TestStandingPinRechecksScopeAndSpeaker(t *testing.T) {
	no := false
	original := Entry{ID: "rule", Domain: "work", Text: "first", SpeakerVerified: &no}
	var pins Pins
	pins.Open("machine", "session", "").Remember([]Entry{original}, []proto.AssistantEntry{original.Assistant("")})
	changed := Entry{ID: "rule", Domain: "work", Text: "next"}
	got := pins.Open("machine", "session", "").Select([]Entry{changed})
	if len(got) != 1 || got[0].Text != "first" || got[0].Guarded("en") == got[0].Text {
		t.Fatal(got)
	}
	changed.Domain = "health"
	if got := pins.Open("machine", "session", "").Select([]Entry{changed}); len(got) != 0 {
		t.Fatal(got)
	}
	pins.Reset("machine", "session")
	if got := pins.Open("machine", "session", "").Select([]Entry{changed}); len(got) != 1 || got[0].Text != "next" {
		t.Fatal(got)
	}
}

func TestStandingRejectsTaskOnly(t *testing.T) {
	w := qaWhere("limited", []proto.AssistantEntryPlace{qaPlace(proto.AssistantEntryPlaceTask, "a")}, nil)
	place := CurrentPlace(SystemPersona, "team", "", "a")
	if located(w, place, false, nil, true) || !Located(w, place, false, nil) {
		t.Fatal("task-only context")
	}
}

func TestStandingSkipsOversizedRowsWhole(t *testing.T) {
	entries := []proto.AssistantEntry{{ID: "small", Text: "kept"}, {ID: "large", Text: strings.Repeat("a", 4096)}}
	block, kept := Standing(entries, "", 4096)
	if len(block) > 4096 || len(kept) != 1 || kept[0].ID != "small" {
		t.Fatal(len(block), len(kept))
	}
}

func TestMemoryRecoveryRetryKeepsSameVersion(t *testing.T) {
	var p Pins
	first := p.Open("host", "chat", "")
	recovered := p.Open("host", "chat", "revision")
	if first == recovered || recovered != p.Open("host", "chat", "revision") || recovered != p.Open("host", "chat", "") || recovered == p.Open("host", "chat", "next") {
		t.Fatal("unexpected checkpoint transition")
	}
}
