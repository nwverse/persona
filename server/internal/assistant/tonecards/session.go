package tonecards

import (
	"cmp"
	"context"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Session is one Persona conversation as the manager knows it when it sends to it: the facts that decide whether its
// system layer carries a tone card (style_instructions, docs/assistant/tone-cards.md) and at which place it speaks.
// Every fact starts unknown, and an unknown fact never gives a card: NewSession(id) alone carries none. The setters
// return a copy.
type Session struct {
	id                                                string
	known, main, guest, background, scheduled, public bool
	origin, ref, ext                                  string
	item                                              assistantwire.TonePlace
}

// NewSession is conversation id ("" while it starts, or a warm spare) with every fact unknown.
func NewSession(id string) Session { return Session{id: id} }

// Known: the manager knows it as an assistant conversation (not an Agent's session) and could read its origin.
func (s Session) Known(v bool) Session { s.known = v; return s }

// Main: the main conversation or a direction (leader) chat.
func (s Session) Main(v bool) Session { s.main = v; return s }

// Guest: a guest's conversation, or the guest registry could not be read.
func (s Session) Guest(v bool) Session { s.guest = v; return s }

// Background: the background supervisor or one of its round forks.
func (s Session) Background(v bool) Session { s.background = v; return s }

// Scheduled: a scheduled task's own conversation (a briefing).
func (s Session) Scheduled(v bool) Session { s.scheduled = v; return s }

// Public: this turn answers a public mention on a channel, so it is sent as the owner.
func (s Session) Public(v bool) Session { s.public = v; return s }

// Item is the place the AI twin's Inbox item speaks at (ownerstyle.TonePlace of its target), for an inbox conversation.
func (s Session) Item(p assistantwire.TonePlace) Session { s.item = p; return s }

// Origin is who opened it (proto.Session.Origin), of what (its reference) and the extension whose token opened it.
func (s Session) Origin(origin, ref, ext string) Session {
	s.origin, s.ref, s.ext = origin, ref, ext
	return s
}

// The origins (proto.Session.Origin, assistant/origins.go and recording.go) whose conversations the owner reads. A
// channel's own conversation is not one: one a public mention started answers people as the owner, and nothing kept
// tells it from the owner's own chat on that channel once that turn is over, so it carries no card (fail closed).
var ownerOrigins = map[string]bool{"user": true, "aside": true, "weekly_review": true, "meeting_followup": true}

// place is where the conversation speaks, false for one that never carries a card. In order: anything unknown, a
// guest, the background supervisor (its rounds too) and a turn answering a public mention never (that turn's message
// carries its own card, so a conversation's system layer never flips for one mention); the main
// and direction chats; an extension's conversation as the owner; then by origin. A task's conversation is a briefing
// only when it runs a scheduled task (the owner-words worker and watch wakes are not); spawned, subagent and meeting
// conversations and every origin not named here never.
func (s Session) place() (assistantwire.TonePlace, bool) {
	owner := func(surface assistantwire.ToneSurface) (assistantwire.TonePlace, bool) {
		return assistantwire.TonePlace{Surface: surface, Audience: assistantwire.ToneAudienceOwner, Channel: "app",
			Conversation: assistantwire.ToneConversation(s.id)}, true
	}
	// Outward places know no chat shape, members, days or reach here: the derived setting is the most formal one.
	outward := func(surface assistantwire.ToneSurface, channel string) (assistantwire.TonePlace, bool) {
		return assistantwire.TonePlace{Surface: surface, Audience: assistantwire.ToneAudienceGroup, Channel: toneChannel(channel)}, true
	}
	switch {
	case !s.known || s.guest || s.background:
		return assistantwire.TonePlace{}, false
	case s.public: // the mention's own message carries its card (MentionBlock); the system layer is left as it is
		return assistantwire.TonePlace{}, false
	case s.main:
		return owner(assistantwire.ToneSurfaceMainChat)
	case s.origin == "lark_agent" || s.origin == "extension" || s.ext != "" && ownerOrigins[s.origin]:
		return outward(assistantwire.ToneSurfaceChannelReply, cmp.Or(s.ext, s.ref))
	case ownerOrigins[s.origin]:
		return owner(assistantwire.ToneSurfaceMainChat)
	case s.origin == "task" && s.scheduled:
		return owner(assistantwire.ToneSurfaceBriefing)
	case s.origin == "inbox" && s.item.Surface != "": // the AI twin writes as the owner, at its item's place
		return s.item, true
	case s.origin == "inbox": // its item is no longer known
		return outward(assistantwire.ToneSurfaceInboxDraft, "")
	}
	return assistantwire.TonePlace{}, false
}

// SessionBlock is the tone card block session's system layer carries (carries false: it never carries one, and the
// send leaves the key out) and, for a conversation the owner reads, the same block for its live context (owner; ""
// for the others). An owner-facing conversation also writes notification and card text, so push is resolved for the
// same place too: the same card is rendered once saying it covers both (Resolve); no push card leaves the
// conversation's block as it is; a different push card (also when the conversation has none) follows the
// conversation's block, rendered as covering only notification and card text, unless both together pass ToneBlockMost.
func (c *Component) SessionBlock(ctx context.Context, s Session) (block, owner string, carries bool) {
	place, ok := s.place()
	if !ok || c.Revision(ctx) == 0 { // nothing ever saved; once a set was, an empty one clears with ""
		return "", "", false
	}
	res := c.Resolve(ctx, place)
	if s.origin == "inbox" && res.Level != assistantwire.ToneLevelConversation && res.Level != assistantwire.ToneLevelContact {
		// The AI twin's owner samples and knowledge profile come before a card that is not the owner's override of this
		// conversation or person (ownerstyle's chain, in its first message): only that override rides the system layer.
		return "", "", true
	}
	if res.Speaker != assistantwire.ToneSpeakerPersonaToOwner {
		return res.Block, "", true
	}
	block = res.Block
	if push := c.pushBlock(ctx, place, res); push != "" && utf8.RuneCountInString(block+push)+2 <= assistantwire.ToneBlockMost {
		block = strings.TrimPrefix(block+"\n\n"+push, "\n\n")
	}
	return block, block, true
}

// pushBlock is the push card for place's conversation when it differs from the conversation's own card conv, rendered
// as covering only notification and card text; "" when there is none or it is the same card.
func (c *Component) pushBlock(ctx context.Context, place assistantwire.TonePlace, conv assistantwire.ToneResolution) string {
	place.Surface = assistantwire.ToneSurfacePush
	push := c.Resolve(ctx, place)
	if push.Card == nil || (conv.Card != nil && push.Card.ID == conv.Card.ID) {
		return ""
	}
	lang := place.Lang
	if !lang.Valid() {
		lang = c.host.Lang(ctx)
	}
	return prompts.RenderToneCard(prompts.ToneCard{Lang: string(lang), Assistant: push.AssistantName, Owner: c.host.Owner(ctx),
		Name: push.Card.Name, Rules: push.Card.Rules, Examples: examplesIn(*push.Card, lang), PushOnly: true})
}

// toneChannel is a channel id as a binding names it: Lark's family folded to lark, "" for one a binding cannot name.
func toneChannel(id string) assistantwire.ToneChannel {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "feishu" || strings.HasPrefix(id, "lark") {
		return "lark"
	}
	if id == "" || len(id) > 64 || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789._-") != "" {
		return ""
	}
	return assistantwire.ToneChannel(id)
}
