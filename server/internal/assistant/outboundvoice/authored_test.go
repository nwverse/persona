package outboundvoice

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAuthoredBy(t *testing.T) {
	const (
		model  = proto.SentAuthoredModel
		edited = proto.SentAuthoredModelEdited
		owner  = proto.SentAuthoredOwner
	)
	for _, c := range []struct {
		name, kind, surface, draft, sent string
		want                             proto.SentAuthored
	}{
		{"the composer", "user_direct", SurfaceComposer, "", "typed", owner},
		{"the Inbox reply box", "user_direct", SurfaceInboxReply, "a draft it ignores", "typed", owner},
		{"a suggestion confirmed as it was", "user_direct", "inbox_suggestion", "See you at 3.", "See you at 3.\r\n", model},
		{"a suggestion the owner changed", "user_direct", "inbox_suggestion", "See you at 3.", "See you at 4.", edited},
		{"a message card", "user_direct", "task_draft", "", "From the card.", model},
		{"a card allowed as it was", "card", "", "", "Approved.", model},
		{"a card edited before it was allowed", "card", "", "Draft one.", "Draft two.", edited},
		{"a standing authorization", "standing_authorization", "", "", "Automatic.", model},
		{"a composer surface on another kind", "card", SurfaceComposer, "", "Approved.", model},
	} {
		if got := AuthoredBy(c.kind, c.surface, c.draft, c.sent); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if DraftEdited("  \n", "anything") || !DraftEdited("a", "b") || DraftEdited("a\r\nb", "a\nb ") {
		t.Fatal("DraftEdited")
	}
}

// A row written before authored existed is read by how it was let through; a row's own word wins, a newer peer's
// value included (it is not the model's to this side).
func TestLedgerAuthored(t *testing.T) {
	row := func(through string, text string, authored proto.SentAuthored) connectorwire.SentAsUser {
		return connectorwire.SentAsUser{LetThrough: json.RawMessage(through), Text: text, Authored: authored}
	}
	for _, c := range []struct {
		name string
		row  connectorwire.SentAsUser
		want proto.SentAuthored
	}{
		{"a composer row", row(`{"kind":"user_direct","surface":"composer","outcome":"sent"}`, "hi", ""), proto.SentAuthoredOwner},
		{"an Inbox reply row", row(`{"kind":"user_direct","surface":"inbox_reply"}`, "hi", ""), proto.SentAuthoredOwner},
		{"a suggestion row", row(`{"kind":"user_direct","surface":"inbox_suggestion"}`, "hi", ""), proto.SentAuthoredModel},
		{"an edited card row", row(`{"kind":"card","edited_from":"draft"}`, "final", ""), proto.SentAuthoredModelEdited},
		{"a gated rule row", row(`{"kind":"rule"}`, "hi", ""), proto.SentAuthoredModel},
		{"a row with no let_through", row(``, "hi", ""), proto.SentAuthoredModel},
		{"the row's own word", row(`{"kind":"user_direct","surface":"composer"}`, "hi", proto.SentAuthoredModel), proto.SentAuthoredModel},
		{"a newer peer's word", row(`{"kind":"rule"}`, "hi", "someone_new"), "someone_new"},
	} {
		if got := LedgerAuthored(c.row); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestStampSentAuthorshipAndInboxDraft(t *testing.T) {
	var r connectorwire.SentAsUser
	StampSentAuthorship(&r, "user", "card", "", "draft", "final", "warm-brief")
	if r.Authored != proto.SentAuthoredModelEdited || r.ToneCard != "warm-brief" {
		t.Fatalf("the owner's account: %+v", r)
	}
	bot := connectorwire.SentAsUser{Connector: "larkcli", Target: json.RawMessage(`{"identity":"bot"}`)}
	StampSentAuthorship(&bot, "bot", "standing_authorization", "", "", "auto", "warm-brief")
	if bot.Authored != proto.SentAuthoredModel || bot.ToneCard != "" {
		t.Fatalf("a bot's send keeps who wrote it but no tone card: %+v", bot)
	}
	StampSentAuthorship(&r, "user", "card", "", "", "final", " not kept")
	if r.Authored != proto.SentAuthoredModel || r.ToneCard != "" {
		t.Fatalf("an id the ledger cannot keep is dropped: %+v", r)
	}
	StampSentAuthorship(nil, "user", "card", "", "", "", "")

	d := InboxDraftSent("See you at 3.", "See you at 4.", "warm-brief", &assistantwire.SessionRef{MachineID: "mac-1", SessionID: "s-1"})
	if d.Authored != proto.SentAuthoredModelEdited || d.ToneCard != "warm-brief" || d.MachineID != "mac-1" || d.SessionID != "s-1" {
		t.Fatalf("an edited draft: %+v", d)
	}
	if d := InboxDraftSent("Same.", "Same.", "", nil); d.Authored != proto.SentAuthoredModel || d.ToneCard != "" || d.MachineID != "" {
		t.Fatalf("a draft sent as it was: %+v", d)
	}
	if EditedDraft("Draft.", "Draft.\n") != "" || EditedDraft("Draft.", "Changed.") != "Draft." || EditedDraft("", "Typed.") != "" {
		t.Fatal("EditedDraft")
	}
}
