package outboundvoice

import (
	"encoding/json"
	"strings"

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
// (SurfaceComposer, SurfaceInboxReply), else the model; model_edited when draft, the model's text the owner saw, is
// given and differs from sent (DraftEdited).
func AuthoredBy(kind, surface, draft, sent string) proto.SentAuthored {
	if kind == "user_direct" && (surface == SurfaceComposer || surface == SurfaceInboxReply) {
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

// StampSentAuthorship sets row's authorship for an audited outward write (AuthoredBy) and the tone card the composing
// path used. Like the voice pipeline's fields (StampSentVoiceMeta), the tone card is never kept for a bot's send, and
// an id the ledger cannot keep is dropped rather than failing the send's record.
func StampSentAuthorship(row *connectorwire.SentAsUser, identity, kind, surface, draft, sent string, card proto.ToneCardID) {
	if row == nil {
		return
	}
	row.Authored = AuthoredBy(kind, surface, draft, sent)
	row.ToneCard = ""
	if card.Valid() && !IsBotIdentity(identity, row) {
		row.ToneCard = card
	}
}

// InboxDraftSent is what a reply that sends a confirmed Inbox suggestion tells the hub for its ledger row
// (assistantwire.InboxDraftSent): draft is the suggestion's text, sent what goes out, author the conversation that
// wrote it (nil: not known).
func InboxDraftSent(draft, sent string, card proto.ToneCardID, author *assistantwire.SessionRef) *assistantwire.InboxDraftSent {
	d := &assistantwire.InboxDraftSent{Authored: AuthoredBy("", "", draft, sent)}
	if author != nil {
		d.MachineID, d.SessionID = wireids.MachineID(author.MachineID), wireids.SessionID(author.SessionID)
	}
	if card.Valid() {
		d.ToneCard = card
	}
	return d
}
