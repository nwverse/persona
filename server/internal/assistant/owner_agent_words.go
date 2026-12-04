package assistant

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// What the owner sent their Agents from their own app (#22076). The weekly review reads it as the owner's words
// (modules_weekly_review_digest.go OwnerAgentWords), so only their own app's send counts: the Agent-message route is
// open to every full device and cannot prove who wrote what it delivers (#22055), and Persona's own sends to an Agent
// carry their source instead.
//
// The hub tells the manager before the message is delivered (session.user_spoke), so there is no transcript line to
// point at yet. The node's link from a send to the line it became lives a day at most and only while that computer is
// connected, and a review reads a whole week, so an event that only pointed at the line would read as empty most of
// the time. The event therefore keeps the words, clipped, in session_work_events beside the Agents' own turn lines and
// under the same 30-day pruning (db.PruneSessionWork).

// ownerAgentInputEvent is the kind of the work event that records one such message.
const ownerAgentInputEvent = "owner_input"

// noteOwnerAgentInput records a message the owner sent an Agent from their own app, for the weekly review. Anything
// else that reaches an Agent (another Agent through the Agent-message route, Persona's own notices and relays, an
// extension) is not the owner's words and is not recorded.
func (s *Service) noteOwnerAgentInput(ref SessionRef, text, source string, at time.Time) {
	if source != assistantwire.OwnerInputApp {
		return
	}
	text = strings.TrimSpace(text)
	// A command and a message carrying someone else's provenance are not the owner's words here either, the way the
	// chat search index leaves them out of what the owner wrote to Persona (chatsearch.IndexText, #22046).
	if text == "" || strings.HasPrefix(text, "/") || prompts.DeliveredSource(text) != nil || prompts.ParseInjected(text) != nil {
		return
	}
	if ref.MachineID == "" || ref.SessionID == "" {
		return
	}
	detail := map[string]any{"text": textfmt.Clip(text, weeklyReviewWordsMax)}
	if at.IsZero() {
		s.workEvent(ref.MachineID, ref.SessionID, ownerAgentInputEvent, detail)
		return
	}
	s.workEventAt(ref.MachineID, ref.SessionID, ownerAgentInputEvent, at.UTC(), detail)
}

// ownerAgentInputText is the owner's words an event of ownerAgentInputEvent holds; "" for anything else.
func ownerAgentInputText(detail map[string]any) string {
	text, _ := detail["text"].(string)
	return strings.TrimSpace(text)
}
