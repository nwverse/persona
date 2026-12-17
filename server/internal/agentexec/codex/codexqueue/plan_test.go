package codexqueue_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexqueue"
)

type submission struct {
	id, text   string
	attachment bool
}

func (s submission) HasID() bool    { return s.id != "" }
func (s submission) Text() string   { return s.text }
func (s submission) TextOnly() bool { return !s.attachment }

func TestPlanQueuedNow(t *testing.T) {
	entries := []submission{
		{id: "q1", text: "first queued note"},
		{id: "q2", text: "second queued note"},
	}
	got, err := codexqueue.Plan("first queued note", entries)
	if err != nil {
		t.Fatalf("unique match: %v", err)
	}
	if got.id != "q1" {
		t.Fatalf("wanted q1, got %q", got.id)
	}

	// The screen prefix and surrounding whitespace Persona's parse leaves are normalized.
	got, err = codexqueue.Plan("  ↳ second queued note\n", entries)
	if err != nil || got.id != "q2" {
		t.Fatalf("normalized match: id=%q err=%v", got.id, err)
	}

	// A one-line truncated projection matches the longer stored text by prefix.
	long := strings.Repeat("abcdefghij ", 10)
	truncated := long[:40]
	got, err = codexqueue.Plan(truncated, []submission{{id: "qlong", text: long}})
	if err != nil || got.id != "qlong" {
		t.Fatalf("prefix match: id=%q err=%v", got.id, err)
	}

	if _, err := codexqueue.Plan("first queued note", []submission(nil)); err == nil || err.Code != "send_now_unsupported" {
		t.Fatalf("empty persistent queue must be unsupported, got %v", err)
	}
	if _, err := codexqueue.Plan("", entries); err == nil || err.Code != "nothing_queued" {
		t.Fatalf("empty wanted text must be nothing_queued, got %v", err)
	}
	if _, err := codexqueue.Plan("not in the queue", entries); err == nil || err.Code != "send_now_unrecognized" {
		t.Fatalf("no match must be unrecognized, got %v", err)
	}

	dup := []submission{
		{id: "a", text: "same text"},
		{id: "b", text: "same text"},
	}
	if _, err := codexqueue.Plan("same text", dup); err == nil || err.Code != "send_now_unrecognized" {
		t.Fatalf("ambiguous match must be unrecognized, got %v", err)
	}

	mixed := []submission{{id: "a", text: "caption", attachment: true}}
	if _, err := codexqueue.Plan("caption", mixed); err == nil || err.Code != "send_now_unsupported" {
		t.Fatalf("attachment must stay queued, got %v", err)
	}

	// Entries without an id are never selected (delete could not target them).
	noID := []submission{{id: "", text: "same text"}}
	if _, err := codexqueue.Plan("same text", noID); err == nil {
		t.Fatal("entry without id must not match")
	}
}

func TestTextMatches(t *testing.T) {
	cases := []struct {
		name string
		p, s string
		want bool
	}{
		{"equal", "hello", "hello", true},
		{"screen prefix", "↳ hello", "hello", true},
		{"whitespace", "  hello\n", "hello", true},
		{"different", "hello", "world", false},
		{"empty", "", "hello", false},
		{"short unrelated prefix rejected", "abc", "abcdefghijklmnop", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexqueue.TextMatches(tc.p, tc.s); got != tc.want {
				t.Fatalf("match(%q,%q)=%v want %v", tc.p, tc.s, got, tc.want)
			}
		})
	}
}

func TestInputItemWireOrder(t *testing.T) {
	text, err := json.Marshal(codexqueue.TextInput("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"text":"hello","text_elements":[],"type":"text"}`; string(text) != want {
		t.Fatalf("text item = %s, want %s", text, want)
	}
	image, err := json.Marshal(codexqueue.InputItem{Type: "localImage", Path: "/tmp/a.png"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"path":"/tmp/a.png","type":"localImage"}`; string(image) != want {
		t.Fatalf("image item = %s, want %s", image, want)
	}
}

func TestDesktopInputMerge(t *testing.T) {
	items := codexqueue.DesktopInput([]codexqueue.Message{
		{Text: "first"},
		{Text: "second", Paths: []string{"/tmp/a.png"}},
		{Paths: []string{"/tmp/b.png"}},
	})
	b, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"text":"first\n\nsecond","text_elements":[],"type":"text"},` +
		`{"path":"/tmp/a.png","type":"localImage"},{"path":"/tmp/b.png","type":"localImage"}]`
	if string(b) != want {
		t.Fatalf("desktop input = %s, want %s", b, want)
	}
}
