package memoryapp

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestEntrySessions(t *testing.T) {
	entries := []proto.AssistantEntry{
		{Source: proto.AssistantEntrySource{Session: ""}},
		{Source: proto.AssistantEntrySource{Session: "s1"}, Category: []string{"finance"}},
		{Source: proto.AssistantEntrySource{Session: "s2"}},
		{Source: proto.AssistantEntrySource{Session: "s1"}},
		{Source: proto.AssistantEntrySource{Session: "s2"}},
	}
	sessions, untagged := EntrySessions(entries)
	if !slices.Equal(sessions, []string{"s1", "s2"}) {
		t.Fatalf("sessions = %v, want [s1 s2]", sessions)
	}
	if !slices.Equal(untagged, []string{"s2", "s1"}) {
		t.Fatalf("untagged = %v, want [s2 s1]", untagged)
	}
}

func TestRenderInboxContext(t *testing.T) {
	if got := RenderInboxContext(nil, []string{"qa-mem"}); got != nil {
		t.Fatalf("empty entries rendered %+v", got)
	}
	got := RenderInboxContext([]proto.AssistantEntry{{Text: "line\none"}}, []string{"qa-mem", "qa-two"})
	if len(got) != 1 || got[0].Name != "qa-mem, qa-two" || got[0].Text != "- line one" {
		t.Fatalf("RenderInboxContext = %+v", got)
	}
}
