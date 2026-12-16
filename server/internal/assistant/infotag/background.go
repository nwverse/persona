package infotag

import (
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// background reports whether turns are all background turns: Persona's own automation started each, on its own
// schedule, and nobody put words of their own into any. Every message in such a turn that the model read as the
// user's is one Persona wrote: a supervision round or patrol, a scheduled task, Persona's own notice, a task's notice,
// or the system message of a supervision round or of lost tasks. A turn carrying the owner's words (or a picture, or
// their answer to a card), the continuation of an owner's turn a limit cut, a follow-up (an external watch wakes the
// conversation with one), another conversation's message, an Inbox item or any other notice with someone else's
// title, an extension's event, a meeting's batch or anything this cannot place is not one. It decides by each turn's
// own messages, not by who opened the conversation: the owner's channel and Lark chats are opened by something else
// too. Without turns there is nothing background: false.
func background(turns [][]proto.Item) bool {
	if len(turns) == 0 {
		return false
	}
	for _, turn := range turns {
		automated := false
		for _, it := range turn {
			if it.Role != "user" || it.ToolUseID != "" {
				continue
			}
			switch {
			case it.Kind == proto.KindImage:
				return false
			case it.Kind != proto.KindText || strings.TrimSpace(it.Text) == "":
				continue
			case !automatedInput(it):
				return false
			}
			automated = true
		}
		if !automated {
			return false
		}
	}
	return true
}

// automatedInput reports whether a message the model read as the user's is one Persona's own automation wrote (its
// provenance as prompts.ItemSource verifies it, else what Persona put in it, proto.Injected).
func automatedInput(it proto.Item) bool {
	if it.From != "" || it.Botmux != nil || externalEvent(it.Text) {
		return false
	}
	if src := prompts.ItemSource(it); src != nil {
		switch src.Kind {
		case proto.SourceSupervision, proto.SourcePatrol, proto.SourceScheduledTask:
			return true
		case proto.SourceNotice:
			// Persona's own notice; not a subscribed one, which may carry the owner's answer to a card, nor one titled
			// after someone else (the Inbox's, an external sender's).
			return !src.OwnerSubscribed && strings.TrimSpace(src.Title) == "Persona"
		}
		return false
	}
	in := it.Injected
	if in == nil && it.ClientMsgID == "" {
		in = prompts.ParseInjected(it.Text)
	}
	if in == nil {
		return false
	}
	switch in.Kind {
	case proto.InjectedTaskNotice:
		return true
	case proto.InjectedSystem:
		// Not ask_* (the owner's answers to a card) or inbox (someone's message).
		return in.State == "supervise" || in.State == "lost_tasks"
	}
	return false
}

// externalEvent reports whether text carries an event from outside Persona: an Inbox item or an external message
// (internal/assistant/autonomy's DetectExternalDataTurn reads the same marks).
func externalEvent(text string) bool {
	return strings.Contains(text, "<persona-untrusted-inbox-event>") || strings.Contains(text, "<persona_inbox_event>")
}
