package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// noteOwnerAgentInput records a message the owner sent an Agent from their own app (#22076, the rule and why:
// ownerwords/owner_input.go) for the weekly review, and keeps it in the queue of their words (owner_utterances_wire.go).
// clientMsgID is the send's, "" when it has none; it is kept beside the words so the queue's backfill names the
// message as its writer at arrival does.
func (s *Service) noteOwnerAgentInput(ref SessionRef, text, source, clientMsgID string, at time.Time) {
	text, ok := ownerwords.OwnerInput(text, source)
	if !ok || ref.MachineID == "" || ref.SessionID == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	at = at.UTC()
	detail := ownerwords.OwnerInputDetail(textfmt.Clip(text, weeklyReviewWordsMax), clientMsgID)
	s.workEventAt(ref.MachineID, ref.SessionID, ownerwords.OwnerInputEvent, at, detail)
	s.noteOwnerAgentUtterance(ref, text, clientMsgID, at)
}
