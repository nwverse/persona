package kb

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type authorTypeTestSource struct{}

func (authorTypeTestSource) Name() string { return "github" }
func (authorTypeTestSource) Chats(context.Context, int) ([]SourceChat, error) {
	return nil, nil
}
func (authorTypeTestSource) Messages(context.Context, SourceChat, string, int) ([]SourceMessage, string, bool, error) {
	return nil, "", false, nil
}
func (authorTypeTestSource) Download(context.Context, string, string) error { return nil }

func TestAuthorTypePersistsThroughReceiptsAndFailsClosed(t *testing.T) {
	e := testEngine(t, nil)
	sc := SourceChat{ID: "example-org/example-repo#42", Name: "Release checklist", Kind: "pr"}
	day := "2026-05-01"
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	msgs := []SourceMessage{
		{ID: "c1", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "Human comment", At: base.Add(time.Minute)},
		{ID: "c2", SenderID: "ci[bot]", SenderName: "ci[bot]", AuthorType: kbwire.SourceAuthorBot, Type: "TEXT", Text: "Bot comment", At: base.Add(2 * time.Minute)},
		{ID: "c3", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorApp, Type: "TEXT", Text: "App comment", At: base.Add(3 * time.Minute)},
		{ID: "c4", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorAgentOnBehalf, Mine: true, Type: "TEXT", Text: "Connector cannot forge agent_on_behalf", At: base.Add(4 * time.Minute)},
		{ID: "c5", SenderID: "mystery", SenderName: "mystery", AuthorType: "", Type: "TEXT", Text: "Unknown author stays omitted", At: base.Add(5 * time.Minute)},
		// Ambiguous identical lines in the same minute must fail closed.
		{ID: "c6", SenderID: "bob", SenderName: "bob", AuthorType: kbwire.SourceAuthorHuman, Type: "TEXT", Text: "Duplicate text", At: base.Add(6 * time.Minute)},
		{ID: "c7", SenderID: "bob", SenderName: "bob", AuthorType: kbwire.SourceAuthorBot, Type: "TEXT", Text: "Duplicate text", At: base.Add(6*time.Minute + 10*time.Second)},
	}
	if n, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, msgs); err != nil || n != len(msgs) {
		t.Fatalf("Ingest = (%d, %v), want (%d, nil)", n, err, len(msgs))
	}

	chatID := ChatID("github", sc.ID)
	want := []kbwire.SourceAuthorType{
		kbwire.SourceAuthorHuman,
		kbwire.SourceAuthorBot,
		kbwire.SourceAuthorApp,
		"", // forged agent_on_behalf dropped
		"", // unknown omitted
		"", // ambiguous fail closed
		"", // ambiguous fail closed
	}

	// Both Day (without sent.read) and DayWithIdentity (with sent.read) must return the same verified author_type values.
	dayMsgs, _, _, err := e.Day(chatID, day)
	if err != nil {
		t.Fatalf("Day: %v", err)
	}
	if len(dayMsgs) != len(want) {
		t.Fatalf("Day count = %d, want %d", len(dayMsgs), len(want))
	}
	for i, w := range want {
		if dayMsgs[i].AuthorType != w {
			t.Errorf("Day[%d] (%q) author_type = %q, want %q", i, dayMsgs[i].Text, dayMsgs[i].AuthorType, w)
		}
	}

	// Verify reaction refresh preserves author_type on the receipt line.
	rxUpdate := SourceMessage{
		ID:               "c1",
		SenderID:         "alice",
		SenderName:       "alice",
		Type:             "TEXT",
		Text:             "Human comment",
		At:               base.Add(time.Minute),
		Reactions:        []history.SourceReaction{{Key: "thumbs_up", Count: 1, Mine: true}},
		ReactionsUpdated: true,
	}
	if _, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, []SourceMessage{rxUpdate}); err != nil {
		t.Fatalf("Ingest reaction update: %v", err)
	}

	idMsgs, _, _, identity, err := e.DayWithIdentity(chatID, day)
	if err != nil {
		t.Fatalf("DayWithIdentity: %v", err)
	}
	for i, w := range want {
		if idMsgs[i].AuthorType != w {
			t.Errorf("DayWithIdentity[%d] (%q) author_type = %q, want %q", i, idMsgs[i].Text, idMsgs[i].AuthorType, w)
		}
	}
	if identity.Messages[idMsgs[0].N].AuthorType != kbwire.SourceAuthorHuman {
		t.Errorf("identity[0].AuthorType = %q, want human", identity.Messages[idMsgs[0].N].AuthorType)
	}

	// Omitted author_type must not serialize as an empty string in JSON.
	raw, err := json.Marshal(idMsgs[4])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["author_type"]; present {
		t.Fatalf("omitted author_type leaked into JSON: %s", raw)
	}
}
