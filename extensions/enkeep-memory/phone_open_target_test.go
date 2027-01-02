package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona/sdk/go/wire"
)

var actionOpenJSON = regexp.MustCompile(`"open":"(?:[^"\\]|\\.)*"`)

// withoutActionTargets removes only serialized Action.open values. Navigation
// targets intentionally contain entry IDs; every other part of a view is still
// checked for leaked provenance refs.
func withoutActionTargets(raw string) string {
	return actionOpenJSON.ReplaceAllString(raw, `"open":""`)
}

func TestEvidenceOpenTargetBySource(t *testing.T) {
	tests := []struct {
		name string
		ref  string
		want string
	}{
		{"connected chat", "chats/chat-1", "persona://open/kb/chats/chat-1"},
		{"persona conversation", "chats/persona-conv-1", "persona://open/persona/conv-1"},
		{"document", "docs/doc-1", "persona://open/kb/docs/doc-1"},
		{"meeting", "meetings/meeting-1", "persona://open/kb/meetings/meeting-1"},
		{"event", "events/event-1", "persona://open/kb/events/event-1"},
		{"recording", "recordings/recording-1", "persona://open/kb/recordings/recording-1"},
		{"slash in entry id is one segment", "docs/folder/guide", "persona://open/kb/docs/folder%2Fguide"},
		{"space in entry id", "docs/field note 1", "persona://open/kb/docs/field%20note%201"},
		{"non-ascii entry id", "docs/花园笔记", "persona://open/kb/docs/%E8%8A%B1%E5%9B%AD%E7%AC%94%E8%AE%B0"},
		{"percent in entry id", "docs/plan%20draft%100", "persona://open/kb/docs/plan%2520draft%25100"},
		{"colon in entry id", "chats/room:alpha:1", "persona://open/kb/chats/room:alpha:1"},
		{"reserved persona new conversation", "chats/persona-new", ""},
		{"slash in persona conversation id", "chats/persona-a/b", ""},
		{"agent session unchanged", "agents/machine-a/session-1", "persona://session/machine-a/session-1"},
		{"todo unchanged", "todos/todo-1", "persona://task/todo-1"},
		{"empty ref", "", ""},
		{"empty chat id", "chats/", ""},
		{"empty persona conversation id", "chats/persona-", ""},
		{"unknown memory source", "memory/note.md", ""},
		{"unknown question source", "asks/2026-12-22", ""},
		{"unknown prefix", "other/id", ""},
		{"empty path segment", "docs/a//b", ""},
		{"parent path segment", "docs/a/../b", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := evidenceOpenTarget(tc.ref)
			if got != tc.want {
				t.Fatalf("evidenceOpenTarget(%q) = %q, want %q", tc.ref, got, tc.want)
			}
			if got != "" && strings.HasPrefix(got, "persona://open/") {
				if err := wire.CheckExtensionOpen(got); err != nil {
					t.Fatalf("generated target %q is invalid: %v", got, err)
				}
				if !wire.RequiresPageNavigation19(&wire.Action{Open: got}) {
					t.Fatalf("generated target %q is not recognized as a UI 19 link", got)
				}
			}
		})
	}
}

func TestEvidenceOpenLabelMatchesDestination(t *testing.T) {
	tests := []struct {
		target string
		want   string
	}{
		{"persona://session/machine-a/session-1", "Open session"},
		{"persona://open/persona/conv-1", "Open session"},
		{"persona://task/todo-1", "Open to-do"},
		{"persona://open/kb/docs/doc-1", "Open document"},
		{"persona://open/kb/meetings/meeting-1", "Open meeting"},
		{"persona://open/kb/recordings/recording-1", "Open recording"},
		{"persona://open/kb/events/event-1", "Open event"},
		{"persona://open/kb/chats/chat-1", "Open session"},
	}
	for _, tc := range tests {
		if got := evidenceOpenLabel(tr{en: true}, tc.target); got != tc.want {
			t.Errorf("label for %q = %q, want %q", tc.target, got, tc.want)
		}
	}
}

func TestEvidenceFallbackAndPageLinksBeforeUI19(t *testing.T) {
	ev := []entry.Evidence{
		{Source: entry.SrcChat, Ref: "asks/2026-12-22", Day: "2026-12-22", Speaker: "Synthetic Speaker", Who: "person:synthetic", Role: "user", Quote: "synthetic fallback quote"},
		{Source: entry.SrcChat, Ref: "docs/doc-1", Day: "2026-12-23", Speaker: "Synthetic Speaker", Who: "person:synthetic", Role: "user", Quote: "synthetic linked quote"},
	}
	v := &wire.View{Sections: evidenceSections(tr{en: true}, nil, ev, "", "Evidence")}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("evidence view fails before stripping: %v", err)
	}
	assertEvidenceText := func(want string) {
		t.Helper()
		var all strings.Builder
		for _, it := range viewItems(v) {
			all.WriteString(it.Text)
			all.WriteString(it.Title)
		}
		if !strings.Contains(all.String(), want) {
			t.Fatalf("evidence text lost %q; view text = %q", want, all.String())
		}
	}
	assertEvidenceText("synthetic fallback quote")
	assertEvidenceText("synthetic linked quote")
	assertEvidenceText("2026-12-22")
	assertEvidenceText("2026-12-23")
	assertEvidenceText("Synthetic Speaker")

	var destinations []string
	for _, it := range viewItems(v) {
		if it.Action != nil && it.Action.Open != "" {
			destinations = append(destinations, it.Action.Open)
		}
	}
	if len(destinations) != 1 || destinations[0] != "persona://open/kb/docs/doc-1" {
		t.Fatalf("open destinations = %v, want only the document link", destinations)
	}

	// The hub removes UI 19 navigation below that version. The extension does not
	// gate it a second time; stripping must leave the citation itself intact.
	wire.StripPageLinksBefore19(v)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("evidence view fails after stripping: %v", err)
	}
	assertEvidenceText("synthetic fallback quote")
	assertEvidenceText("synthetic linked quote")
	assertEvidenceText("2026-12-22")
	assertEvidenceText("2026-12-23")
	assertEvidenceText("Synthetic Speaker")
	for _, it := range viewItems(v) {
		if it.Action != nil && strings.HasPrefix(it.Action.Open, "persona://open/") {
			t.Fatalf("UI 19 link survived stripping: %q", it.Action.Open)
		}
	}
}
