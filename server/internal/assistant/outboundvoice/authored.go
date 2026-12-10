package outboundvoice

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Who wrote a message Persona sent from the owner's own account (sent_as_user.authored and tone_card, #28305;
// docs/extensions/connectors.md "Sent as the user").

// The surfaces of a direct send (let_through kind "user_direct") where the owner types the text themselves: the
// conversation page's composer (extmgr's messaging outbound) and the Inbox reply box. The other direct surfaces
// (inbox_suggestion, handoff_card, task_draft) send a model's draft the owner confirmed.
const (
	SurfaceComposer   = "composer"
	SurfaceInboxReply = "inbox_reply"
)

// AuthoredBy says who wrote an outward write's text: the owner for a direct send from a surface they type on
// (SurfaceComposer, SurfaceInboxReply) with no model draft behind it, else the model; model_edited when draft, the
// model's text the owner saw, is given and differs from sent (DraftEdited). A draft given on a surface the owner types
// on is one the composer was handed (HandedDraft): its send is the model's.
func AuthoredBy(kind, surface, draft, sent string) proto.SentAuthored {
	if kind == "user_direct" && (surface == SurfaceComposer || surface == SurfaceInboxReply) && strings.TrimSpace(draft) == "" {
		return proto.SentAuthoredOwner
	}
	if DraftEdited(draft, sent) {
		return proto.SentAuthoredModelEdited
	}
	return proto.SentAuthoredModel
}

// DraftEdited says whether the owner changed draft, a model's text, before sent went out: line endings and the space
// around it aside. An empty draft (none known) is not an edit.
func DraftEdited(draft, sent string) bool {
	d := strings.TrimSpace(normalizeLineEndings(draft))
	return d != "" && d != strings.TrimSpace(normalizeLineEndings(sent))
}

// EditedDraft is draft when the owner changed it before sending sent (DraftEdited), else "": an audited send's
// EditedFrom, compared again with the text as it went out.
func EditedDraft(draft, sent string) string {
	if DraftEdited(draft, sent) {
		return draft
	}
	return ""
}

// LedgerAuthored is who wrote row's text: the row's own word when it has one (a value from a newer peer included,
// which is not the model's to this side), else, for a row written before the column existed, what its let_through
// says (AuthoredBy of its kind, surface and edited_from).
func LedgerAuthored(row connectorwire.SentAsUser) proto.SentAuthored {
	if row.Authored != "" {
		return row.Authored
	}
	var through struct {
		Kind       string `json:"kind"`
		Surface    string `json:"surface"`
		EditedFrom string `json:"edited_from"`
	}
	_ = json.Unmarshal(row.LetThrough, &through)
	return AuthoredBy(through.Kind, through.Surface, through.EditedFrom, row.Text)
}

// StampSentAuthorship sets row's authorship for an audited outward write (AuthoredBy, against the first of drafts
// given: the model's text the owner saw) and the tone card the composing path used, with its version. Like the voice
// pipeline's fields (StampSentVoiceMeta), the tone card is never kept for a bot's send, and a card or version the
// ledger cannot keep is dropped (proto.ToneCardRef.Kept) rather than failing the send's record.
func StampSentAuthorship(row *connectorwire.SentAsUser, identity, kind, surface, sent string, card proto.ToneCardRef, drafts ...string) {
	if row == nil {
		return
	}
	draft := ""
	for _, d := range drafts {
		if draft == "" {
			draft = d
		}
	}
	row.Authored = AuthoredBy(kind, surface, draft, sent)
	row.ToneCard, row.ToneCardVersion = "", 0
	if kept := card.Kept(); kept.ID != "" && !IsBotIdentity(identity, row) {
		row.ToneCard, row.ToneCardVersion = kept.ID, kept.Version
	}
}

// InboxDraftSent is what a reply that sends a model's draft with the default sender tells the hub for its ledger row
// (assistantwire.InboxDraftSent): surface where the draft came from, draft its text, sent what goes out, author the
// conversation that wrote it (nil: not known).
func InboxDraftSent(surface assistantwire.InboxDraftSurface, draft, sent string, card proto.ToneCardRef, author *assistantwire.SessionRef) *assistantwire.InboxDraftSent {
	d := &assistantwire.InboxDraftSent{Authored: AuthoredBy("", "", draft, sent), Surface: surface}
	if author != nil {
		d.MachineID, d.SessionID = wireids.MachineID(author.MachineID), wireids.SessionID(author.SessionID)
	}
	kept := card.Kept()
	d.ToneCard, d.ToneCardVersion = kept.ID, kept.Version
	return d
}

// HandedDraftsMost is how many of the drafts POST /draft handed an Inbox item's composer the item keeps (HandDraft).
const HandedDraftsMost = 3

// HandDraft is drafts with text, a draft POST /draft handed the composer, kept as the latest: once, at most
// HandedDraftsMost of them, the oldest dropped (#28305).
func HandDraft(drafts []string, text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return drafts
	}
	out := make([]string, 0, len(drafts)+1)
	for _, d := range drafts {
		if d != text {
			out = append(out, d)
		}
	}
	out = append(out, text)
	return out[max(0, len(out)-HandedDraftsMost):]
}

// HandedDraft is the draft of drafts (latest first) that sent was made from (#28305): the same text, line endings and
// the space around it aside, or one the owner edited and kept at least half of (DraftKept). false: sent is the owner's
// own, even if a draft was handed the composer before.
func HandedDraft(drafts []string, sent string) (string, bool) {
	for i := len(drafts) - 1; i >= 0; i-- {
		if !DraftEdited(drafts[i], sent) && strings.TrimSpace(drafts[i]) != "" || DraftKept(drafts[i], sent) {
			return drafts[i], true
		}
	}
	return "", false
}

// DraftKept says whether sent keeps at least half of draft: the Dice coefficient of the two texts' pairs of
// characters, case and space aside, is 0.5 or more. Deterministic, and blind to meaning: an owner who rewrote a draft
// in their own words is not taken for the model.
func DraftKept(draft, sent string) bool {
	a, b := charPairs(draft), charPairs(sent)
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	common := 0
	for p, n := range a {
		common += min(n, b[p])
	}
	total := 0
	for _, n := range a {
		total += n
	}
	for _, n := range b {
		total += n
	}
	return 2*common*2 >= total
}

// charPairs counts the adjacent pairs of characters of s, lower-cased, without whitespace.
func charPairs(s string) map[[2]rune]int {
	var rs []rune
	for _, r := range strings.ToLower(s) {
		if !unicode.IsSpace(r) {
			rs = append(rs, r)
		}
	}
	out := map[[2]rune]int{}
	for i := 1; i < len(rs); i++ {
		out[[2]rune{rs[i-1], rs[i]}]++
	}
	return out
}

// HandedDraftSent is the draft an audited send's authorship (StampSentAuthorship) is told of for a send from the reply
// box: handed, the draft POST /draft handed the composer that sent (the request's text) was made from, when the owner
// changed it; audited, the text as the ledger keeps it, when they did not (the model's, as it was); "" for none.
func HandedDraftSent(handed, sent, audited string) string {
	switch {
	case handed == "":
		return ""
	case DraftEdited(handed, sent):
		return handed
	}
	return audited
}

// ReplyDraft is what a reply with the default sender tells the hub of the model's draft it sends (#28305): a message
// card's (fromCard: cardDraft, as it was or edited), else the one of handed, the drafts POST /draft handed the
// composer, that text was made from (HandedDraft); nil for the owner's own words.
func ReplyDraft(fromCard bool, cardDraft string, handed []string, text string) *assistantwire.InboxDraftSent {
	if fromCard && strings.TrimSpace(cardDraft) != "" {
		return InboxDraftSent(assistantwire.InboxDraftTaskCard, cardDraft, text, proto.ToneCardRef{}, nil)
	} else if d, ok := HandedDraft(handed, text); ok && !fromCard {
		return InboxDraftSent(assistantwire.InboxDraftOnDemand, d, text, proto.ToneCardRef{}, nil)
	}
	return nil
}
