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
		{"the Inbox reply box", "user_direct", SurfaceInboxReply, "", "typed", owner},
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
	if HandedDraftSent("", "typed", "typed") != "" || HandedDraftSent("Draft.", "Draft.", "Draft, audited.") != "Draft, audited." ||
		HandedDraftSent("Draft.", "Draft, edited.", "x") != "Draft." {
		t.Fatal("HandedDraftSent")
	}
	var r connectorwire.SentAsUser
	StampSentAuthorship(&r, "user", "card", "", "final", proto.ToneCardRef{ID: "warm-brief", Version: 2}, "", "draft")
	if r.Authored != proto.SentAuthoredModelEdited || r.ToneCard != "warm-brief" || r.ToneCardVersion != 2 {
		t.Fatalf("the owner's account: %+v", r)
	}
	bot := connectorwire.SentAsUser{Connector: "larkcli", Target: json.RawMessage(`{"identity":"bot"}`)}
	StampSentAuthorship(&bot, "bot", "standing_authorization", "", "auto", proto.ToneCardRef{ID: "warm-brief", Version: 2})
	if bot.Authored != proto.SentAuthoredModel || bot.ToneCard != "" || bot.ToneCardVersion != 0 {
		t.Fatalf("a bot's send keeps who wrote it but no tone card: %+v", bot)
	}
	StampSentAuthorship(&r, "user", "card", "", "final", proto.ToneCardRef{ID: " not kept", Version: 2})
	if r.Authored != proto.SentAuthoredModel || r.ToneCard != "" || r.ToneCardVersion != 0 {
		t.Fatalf("an id the ledger cannot keep is dropped, with its version: %+v", r)
	}
	StampSentAuthorship(nil, "user", "card", "", "", proto.ToneCardRef{})

	d := InboxDraftSent(assistantwire.InboxDraftSuggestion, "See you at 3.", "See you at 4.", proto.ToneCardRef{ID: "warm-brief", Version: 4}, &assistantwire.SessionRef{MachineID: "mac-1", SessionID: "s-1"})
	if d.Authored != proto.SentAuthoredModelEdited || d.ToneCard != "warm-brief" || d.ToneCardVersion != 4 || d.MachineID != "mac-1" || d.SessionID != "s-1" {
		t.Fatalf("an edited draft: %+v", d)
	}
	if d := InboxDraftSent(assistantwire.InboxDraftTaskCard, "Same.", "Same.", proto.ToneCardRef{}, nil); d.Authored != proto.SentAuthoredModel || d.Surface != assistantwire.InboxDraftTaskCard || d.ToneCard != "" || d.MachineID != "" {
		t.Fatalf("a draft sent as it was: %+v", d)
	}
	if EditedDraft("Draft.", "Draft.\n") != "" || EditedDraft("Draft.", "Changed.") != "Draft." || EditedDraft("", "Typed.") != "" {
		t.Fatal("EditedDraft")
	}
}

// A draft POST /draft handed the composer is the model's when the owner sends it as it was or edited and kept at least
// half of it, and the owner's when they wrote their own instead; the item keeps the last few, once each (#28305).
func TestHandedDrafts(t *testing.T) {
	drafts := HandDraft(nil, "  Thanks, I will send the report by Friday.  ")
	drafts = HandDraft(drafts, "Sounds good, see you on Monday.")
	drafts = HandDraft(drafts, "Thanks, I will send the report by Friday.") // again: now the latest, kept once
	drafts = HandDraft(HandDraft(drafts, "One."), "Two.")
	if len(drafts) != HandedDraftsMost || drafts[0] != "Thanks, I will send the report by Friday." || drafts[2] != "Two." || len(HandDraft(drafts, " ")) != HandedDraftsMost {
		t.Fatalf("kept %q", drafts)
	}
	for _, c := range []struct {
		sent, want string
		ok         bool
	}{
		{"Thanks, I will send the report by Friday.\n", "Thanks, I will send the report by Friday.", true},
		{"Thanks! I'll send the report by Friday morning.", "Thanks, I will send the report by Friday.", true},
		{"Can we talk about this tomorrow instead?", "", false},
		{"Two.", "Two.", true},
		{"", "", false},
	} {
		if got := MadeFrom(ReplyBoxDrafts("", nil, drafts), c.sent); got.Text != c.want || (got.Surface == assistantwire.InboxDraftOnDemand) != c.ok {
			t.Errorf("%q: got %+v, want %q %v", c.sent, got, c.want, c.ok)
		}
	}
	if got := MadeFrom(nil, "anything"); got != (ModelDraft{}) {
		t.Errorf("a draft found with none handed: %+v", got)
	}
	// On a surface the owner types on, a handed draft makes the send the model's; without one it is the owner's.
	if AuthoredBy("user_direct", SurfaceInboxReply, "", "Typed.") != proto.SentAuthoredOwner ||
		AuthoredBy("user_direct", SurfaceInboxReply, "Draft.", "Draft.") != proto.SentAuthoredModel ||
		AuthoredBy("user_direct", SurfaceInboxReply, "Draft.", "Draft, edited.") != proto.SentAuthoredModelEdited {
		t.Fatal("AuthoredBy with a handed draft")
	}
	box := ReplyBoxDrafts("", nil, drafts)
	if d := ReplyDraft(true, "From the card.", nil, "From the card, edited."); d.Sent() == nil || d.Sent().Surface != assistantwire.InboxDraftTaskCard ||
		d.Sent().Authored != proto.SentAuthoredModelEdited || d.Text() != "From the card." ||
		ReplyDraft(true, " ", box, "Two.") != nil || ReplyDraft(false, "", box, "Something else entirely.") != nil {
		t.Fatal("ReplyDraft: a card's")
	}
	if d := ReplyDraft(false, "", box, "Two."); d.Sent() == nil || d.Sent().Surface != assistantwire.InboxDraftOnDemand || d.Sent().Authored != proto.SentAuthoredModel {
		t.Fatalf("ReplyDraft: a handed one: %+v", d.Sent())
	}
	var none *SentDraft
	if none.Sent() != nil || none.Text() != "" {
		t.Fatal("a nil SentDraft is none")
	}
	var r connectorwire.SentAsUser
	if StampSentAuthorship(&r, "user", "user_direct", SurfaceInboxReply, "Draft.", proto.ToneCardRef{}, "", "Draft."); r.Authored != proto.SentAuthoredModel {
		t.Fatalf("the first draft given counts: %+v", r)
	}
}

// The item's reply suggestion is a draft the reply box was handed, as POST /draft's are (#28305): a plain reply that
// sends one as it was, or edited keeping half of it, is the model's (the suggestion's by the conversation that wrote
// it); a draft sent as it was is that one, before a newer draft it only resembles; anything else is the owner's.
func TestReplyBoxDrafts(t *testing.T) {
	author := &assistantwire.SessionRef{MachineID: "mac", SessionID: "inbox-1"}
	suggestion := "Thanks for the report, I will send the updated invoice tomorrow morning."
	box := ReplyBoxDrafts(suggestion, author, []string{"Thanks for the report, I will send the updated invoice tomorrow.", "Sounds good, see you at the Monday meeting."})
	if len(box) != 3 || box[0].Surface != assistantwire.InboxDraftSuggestion || box[2].Surface != assistantwire.InboxDraftOnDemand ||
		len(ReplyBoxDrafts(" ", author, nil)) != 0 {
		t.Fatalf("box %+v", box)
	}
	for _, c := range []struct {
		sent     string
		surface  assistantwire.InboxDraftSurface
		authored proto.SentAuthored
	}{
		{suggestion, assistantwire.InboxDraftSuggestion, proto.SentAuthoredModel},
		{"Sounds good, see you at the Monday meeting.\n", assistantwire.InboxDraftOnDemand, proto.SentAuthoredModel},
		{"Sounds good! See you at Monday's meeting.", assistantwire.InboxDraftOnDemand, proto.SentAuthoredModelEdited},
		{"I'll look at it after lunch.", "", ""},
	} {
		d := ReplyDraft(false, "", box, c.sent)
		if got := d.Sent(); c.surface == "" && got != nil || c.surface != "" && (got == nil || got.Surface != c.surface || got.Authored != c.authored) {
			t.Errorf("%q: %+v", c.sent, got)
		}
	}
	// An edited suggestion with no draft beside it is the suggestion's, by its author.
	d := ReplyDraft(false, "", box[:1], "Thanks for the report! I'll send the updated invoice tomorrow.")
	if got := d.Sent(); got == nil || got.Surface != assistantwire.InboxDraftSuggestion || got.Authored != proto.SentAuthoredModelEdited ||
		got.SessionID != "inbox-1" || d.Text() != suggestion {
		t.Fatalf("an edited suggestion: %+v", got)
	}
}
