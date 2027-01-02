package extmgr

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
	"github.com/nwverse/persona/server/internal/extmgr/botmention"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Reading a group with /read (#11803, docs/extensions/bots.md "Reading a group with /read").
// With read_group on, the owner's "@bot /read <task>" is kept as a BotAISource (Kind botSourceRead)
// that opens bounded replies under that message only (feishu.post and feishu.text, at most botReadReplies).

const (
	// botSourceRead is BotAISource.Kind of a message taken as the owner's "/read".
	botSourceRead = "read"
	// botReadReplies is how many replies the bot may write under a /read message.
	botReadReplies = botguard.ReadRepliesMax
)

var errBotReadReplyBudgetUnavailable = &rpc.Error{
	Code:    assistantwire.CodeFeishuReplyBudgetUnavailable,
	Message: "feishu: reply budget could not be saved; retry later",
}

// useReadSourceReply reserves or reuses a keyed reply-budget slot under a /read source before transport.
func (h *Manager) useReadSourceReply(chatID, messageID, key string, inThread bool) error {
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock().UTC()
	src := b.set.aiSource(messageID, now)
	if b.set.Owner == nil || src == nil || src.Kind != botSourceRead || b.set.groupChatBlocked(src.ChatID) ||
		(chatID != "" && chatID != src.ChatID) || assistantwire.FeishuMentionWakeSynthetic(messageID) {
		return errBotSourceReply
	}
	nextSlots, nextReplies, reused, ok := botguard.ReserveReadReply(src.ReadReplies, src.Replies, src.repliesMax(), key, inThread, now)
	if !ok {
		return errBotSourceReply
	}
	if reused {
		return nil
	}
	if h.store == nil {
		return errBotReadReplyBudgetUnavailable
	}
	beforeReplies, beforeSlots := src.Replies, src.ReadReplies
	src.Replies, src.ReadReplies = nextReplies, nextSlots
	if err := h.saveBotSettingsLocked(); err != nil {
		src.Replies, src.ReadReplies = beforeReplies, beforeSlots
		return errBotReadReplyBudgetUnavailable
	}
	return nil
}

// repliesMax is how many replies the bot may write under the source.
func (s BotAISource) repliesMax() int {
	if s.Kind == botSourceRead {
		if assistantwire.FeishuMentionWakeSynthetic(s.MessageID) {
			return 1
		}
		return botReadReplies
	}
	return botSourceReplies
}

// botReadGroup takes the owner's "@bot /read …" from a group chat when read_group is on.
func (h *Manager) botReadGroup(api botport.Client, set FeishuBotSettings, ev botcard.MessageEvent, raw json.RawMessage, since time.Time, pass func()) bool {
	msg := ev.Message
	if !set.Features.ReadGroup || !botguard.MatchReadCommand(ev, func() string { return h.botOpenID(api) }) {
		return false
	}
	if h.observeBotMention(api, set, ev) {
		return true
	}
	h.takeAISource(msg.ChatID, msg.MessageID, botSourceRead)
	h.audit(context.Background(), channel.Feishu, auditBotReadTaken, botChatActor(set.Owner.OpenID), map[string]any{"chat_id": msg.ChatID})
	h.handToAssistant(api, ev, raw, "", assistantwire.FeishuFromRead, since, pass, msg.ThreadID != "")
	return true
}

// readSourceReply says whether a feishu.post / feishu.text replies to a message the hub took as the owner's "/read",
// and so may go into that message's group: found is false when replyTo is no such message (the usual rules decide).
// For one that is, the call must name no chat but the source's; the chat to send into is returned. A reply whose
// original is gone is lost, never sent into the group as a message of its own (the caller sends with no_detour).
func readSourceReply(set FeishuBotSettings, chatID, replyTo string, now time.Time) (chat string, found bool, err error) {
	src := set.aiSource(replyTo, now)
	if src == nil || set.Owner == nil || src.Kind != botSourceRead {
		return "", false, nil
	}
	if set.groupChatBlocked(src.ChatID) || chatID != "" && chatID != src.ChatID {
		return "", true, errBotSourceReply
	}
	return src.ChatID, true, nil
}
func (h *Manager) botWakeChannelCall(ctx context.Context, extensionID string, own []channel.Item, id, method string, params json.RawMessage) (any, bool, error) {
	active := func() bool {
		hp := h.extensions.runtimeAt(extensionID)
		return hp != nil && hp.proc != nil && hp.proc.OwnsInvocation(ctx)
	}
	// Resolve the paired client only after the method name, connector authorization and process
	// ownership pass, so ordinary channel RPCs do not take bots.mu or read settings under admission.
	target := func() botport.MentionTarget {
		api, set := h.botAPI()
		if api == nil || h.isMember() {
			return nil
		}
		return mentionTarget(api, set)
	}
	return h.botMention().Call(ctx, target, extensionID, own, id, method, params, active)
}
func (h *Manager) botMention() *botmention.Service {
	h.bots.mentionsMu.Lock()
	defer h.bots.mentionsMu.Unlock()
	if h.bots.botMentions == nil {
		h.bots.botMentions = botmention.NewService(botmention.NewDeps(
			h.bots.clock, h.logf,
			func(api botport.Client) (string, string) {
				id := h.botOpenID(api) // botOpenID takes h.bots.mu itself; resolve before locking
				h.bots.mu.Lock()
				defer h.bots.mu.Unlock()
				if h.bots.link.Client() == api {
					return id, h.bots.link.Info().Name
				}
				return "", ""
			},
			func() botport.OwnerTokenGrants { g, _ := h.larkSync().(ownerGrants); return g },
			h.audit, h.userLang, h.takeBotWakeSource, h.beginBotHandoff, h.toAssistantSince,
			func() int { return channelMessageMost }, h.ExtensionDisplayName, h.channelMentionsFrom,
		))
	}
	return h.bots.botMentions
}
func (h *Manager) channelMentionsFrom(ctx context.Context, id string) []string {
	var reg *extension.Registry
	if h.extensions != nil {
		reg = h.extensions.reg
	}
	return h.successorRule().ChannelMentionsFrom(ctx, h.store, id, reg, botport.BuiltinAcceptsMentionsFrom)
}
func mentionTarget(api botport.Client, set FeishuBotSettings) botmention.Target {
	return botmention.NewTarget(api, set.Owner.OpenID, set.Owner.ChatID, set.Owner.At, set.groupChatBlocked, set.topicChat)
}
func (h *Manager) observeBotMention(api botport.Client, set FeishuBotSettings, ev botcard.MessageEvent) bool {
	service := h.botMention().Mentions()
	if service == nil {
		return false
	}
	h.bots.mu.Lock()
	bot := h.bots.link.Info().OpenID
	h.bots.mu.Unlock()
	return service.Observe(mentionTarget(api, set), ev, bot, set.Features.ReadGroup, h.bots.clock())
}
func (h *Manager) takeBotWakeSource(api botport.Client, ownerID string, pairedAt time.Time, chat, message string) bool {
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.link.Client() != api || !b.set.Enabled || b.set.Owner == nil || b.set.Owner.OpenID != ownerID ||
		!b.set.Owner.At.Equal(pairedAt) || b.set.groupChatBlocked(chat) || b.set.topicChat(chat) {
		return false
	}
	if b.set.aiSource(message, b.clock()) != nil {
		return false
	}
	before := b.set.AISources
	b.takeAISourceLocked(chat, message, botSourceRead)
	if err := h.saveBotSettingsLocked(); err != nil {
		b.set.AISources = before
		return false
	}
	return true
}
