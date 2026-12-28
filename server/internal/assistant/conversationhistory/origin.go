package conversationhistory

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// StripUntrustedParams removes hub-only provenance keys from user-supplied send params so callers cannot forge
// automated or verified origins.
func StripUntrustedParams(params map[string]any) {
	delete(params, "source")
	delete(params, "message_source")
	delete(params, "origin")
	delete(params, "sender_kind")
}

// ClassifyOrigin derives the structured origin and sender_kind of a conversation item strictly from facts recorded
// by the hub when the message was accepted (Item.Origin, Item.SenderKind, Item.Source, verified message-source JSON
// envelopes, Item.From, Item.Injected, Item.NativeLoopID, Item.Botmux, and Role="assistant").
//
// It never guesses from message body prose and never defaults an uncertain user item to human_direct or human.
func ClassifyOrigin(it proto.Item) (assistantwire.AssistantMessageOrigin, assistantwire.AssistantMessageSenderKind) {
	if it.Origin != "" || it.SenderKind != "" {
		origin := assistantwire.AssistantMessageOrigin(it.Origin)
		kind := assistantwire.AssistantMessageSenderKind(it.SenderKind)
		if kind == "" {
			kind = senderKindForOrigin(origin)
		}
		return origin, kind
	}
	if it.Role == "assistant" {
		if it.RuntimePlaceholder {
			return "", assistantwire.AssistantMessageSenderSystem
		}
		return "", assistantwire.AssistantMessageSenderAgent
	}
	if it.Role != "user" {
		return "", ""
	}
	if src := prompts.StructuredItemSource(it); src != nil {
		if src.Origin != "" {
			origin := assistantwire.AssistantMessageOrigin(src.Origin)
			return origin, senderKindForOrigin(origin)
		}
		switch src.Kind {
		case proto.SourceConversation, proto.SourceSideConversation:
			return assistantwire.AssistantMessageOriginA2ARelay, assistantwire.AssistantMessageSenderAgent
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask:
			return assistantwire.AssistantMessageOriginCron, assistantwire.AssistantMessageSenderSystem
		case proto.SourceExtension:
			return assistantwire.AssistantMessageOriginAssistantEvent, assistantwire.AssistantMessageSenderSystem
		case proto.SourceSupervision, proto.SourceNotice, proto.SourceAutoContinue,
			proto.SourceReaction, proto.SourceWeeklyReview, proto.SourceOwnerWordsProgress:
			return assistantwire.AssistantMessageOriginSystemSnapshot, assistantwire.AssistantMessageSenderSystem
		default:
			return "", ""
		}
	}
	if it.From != "" {
		return assistantwire.AssistantMessageOriginA2ARelay, assistantwire.AssistantMessageSenderAgent
	}
	if it.Injected != nil {
		switch it.Injected.Kind {
		case proto.InjectedFollowup:
			return assistantwire.AssistantMessageOriginCron, assistantwire.AssistantMessageSenderSystem
		case proto.InjectedExtensionEvent:
			return assistantwire.AssistantMessageOriginAssistantEvent, assistantwire.AssistantMessageSenderSystem
		case proto.InjectedSystem, proto.InjectedTaskNotice:
			return assistantwire.AssistantMessageOriginSystemSnapshot, assistantwire.AssistantMessageSenderSystem
		default:
			return "", ""
		}
	}
	if it.NativeLoopID != "" {
		return assistantwire.AssistantMessageOriginCron, assistantwire.AssistantMessageSenderSystem
	}
	if it.Botmux != nil {
		switch it.Botmux.Kind {
		case proto.BotmuxMessage:
			switch it.Botmux.SenderType {
			case proto.BotmuxSenderUser:
				return assistantwire.AssistantMessageOriginChannelHuman, assistantwire.AssistantMessageSenderHuman
			case proto.BotmuxSenderBot:
				return assistantwire.AssistantMessageOriginChannelBot, assistantwire.AssistantMessageSenderBot
			default:
				return "", ""
			}
		case proto.BotmuxTrigger:
			return assistantwire.AssistantMessageOriginSystemSnapshot, assistantwire.AssistantMessageSenderSystem
		default:
			return "", ""
		}
	}
	return "", ""
}

func senderKindForOrigin(origin assistantwire.AssistantMessageOrigin) assistantwire.AssistantMessageSenderKind {
	switch origin {
	case assistantwire.AssistantMessageOriginHumanDirect, assistantwire.AssistantMessageOriginChannelHuman:
		return assistantwire.AssistantMessageSenderHuman
	case assistantwire.AssistantMessageOriginChannelBot:
		return assistantwire.AssistantMessageSenderBot
	case assistantwire.AssistantMessageOriginA2ARelay:
		return assistantwire.AssistantMessageSenderAgent
	case assistantwire.AssistantMessageOriginAssistantEvent,
		assistantwire.AssistantMessageOriginAlert,
		assistantwire.AssistantMessageOriginSystemSnapshot,
		assistantwire.AssistantMessageOriginCron:
		return assistantwire.AssistantMessageSenderSystem
	default:
		return ""
	}
}

func itemLineID(id string) string {
	line, _, _ := strings.Cut(id, "#")
	return line
}

// MessageWithOrigin projects an item to an AssistantMessage including structured non-owner user origins
// (a2a_relay, cron, alert, assistant_event, system_snapshot) while still keeping injected context blocks
// separated from text. Uncertain items leave origin and sender_kind empty.
func MessageWithOrigin(it proto.Item, sessionID string, humanSent func(session, id, text string, picture bool, line string) bool) (assistantwire.AssistantMessage, bool) {
	return projectMessage(it, sessionID, humanSent, true)
}

func applyUserText(msg *assistantwire.AssistantMessage, it proto.Item) bool {
	text := transcript.StripInjected(it.Text)
	if text == "" || SlashCommandRe.MatchString(text) {
		return false
	}
	msg.Role, msg.Text = "user", text
	if spoken, voice := prompts.ParseVoiceMessage(it.Text); voice {
		msg.Via, msg.Spoken = assistantwire.AssistantMessageViaVoice, spoken
	}
	return true
}
