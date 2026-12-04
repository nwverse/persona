package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// noteOwnerAgentInput records a message the owner sent an Agent from their own app (#22076; the rule and why:
// ownerwords.OwnerInput) for the weekly review, with the send's clientMsgID ("" without one), and queues it.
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
