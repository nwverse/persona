// Package botmention is the extension manager's Core-side adapter for the portable Feishu
// mention-wake service (server/extensions/lark/mentions). It keeps connector authorization, the
// invitation notice and the assistant handoff sink in Core, while the recognition algorithm and
// its ledger live in the portable package wired through botport.
//
//persona:layer application
package botmention

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// deps are the Manager operations the Core handoff needs. The root package assembles them from
// its existing settings, audit and assistant operations.
type deps struct {
	Clock        func() time.Time
	Logf         func(format string, args ...any)
	BotInfo      func(api botport.Client) (openID, name string)
	Grants       func() botport.OwnerTokenGrants
	Audit        func(ctx context.Context, id, action, actor string, detail map[string]any)
	UserLang     func() i18n.Lang
	TakeSource   func(api botport.Client, ownerID string, pairedAt time.Time, chat, message string) bool
	BeginHandoff func(api botport.Client, ev botcard.MessageEvent, inThread bool) bool
	ToAssistant  func(method string, params any, since time.Time) error
	MaxBytes     func() int
	// ExtensionName returns the trusted display name of the installed extension that owns a wake
	// connector; the wake request can never supply it. Empty when unknown.
	ExtensionName func(extensionID string, lang i18n.Lang) string
	// MentionsFrom resolves the trusted extension ids for the target channel's current holder. An extension-held
	// channel reads its installed manifest; the built-in holder reads the composition root's parsed declaration.
	MentionsFrom func(ctx context.Context, targetChannelID string) []string
}

// Target is the paired bot client and group policy for one attempt.
type Target struct {
	client      botport.Client
	ownerID     string
	ownerChatID string
	pairedAt    time.Time
	blocked     func(chatID string) bool
	topic       func(chatID string) bool
	sourceName  string
}

// NewTarget constructs the target from the manager's settings.
func NewTarget(client botport.Client, ownerID, ownerChatID string, pairedAt time.Time,
	blocked, topic func(chatID string) bool) Target {
	return Target{
		client: client, ownerID: ownerID, ownerChatID: ownerChatID, pairedAt: pairedAt,
		blocked: blocked, topic: topic,
	}
}

func (t Target) Client() botport.MentionClient { return t.client }
func (t Target) OwnerID() string               { return t.ownerID }
func (t Target) OwnerChatID() string           { return t.ownerChatID }
func (t Target) PairedAt() time.Time           { return t.pairedAt }
func (t Target) Blocked(chatID string) bool    { return t.blocked(chatID) }
func (t Target) Topic(chatID string) bool      { return t.topic(chatID) }
func (t Target) SourceName() string            { return t.sourceName }

// WithSourceName returns a copy carrying the host-resolved extension name for the wake payload.
func (t Target) WithSourceName(name string) Target {
	t.sourceName = name
	return t
}

// ResolveSourceName returns the installed extension's manifest display name, falling back to
// the extension id when the host reports no name (unknown or blank manifest name).
func ResolveSourceName(name func(extensionID string, lang i18n.Lang) string, lang i18n.Lang, extensionID string) string {
	if name != nil {
		if resolved := strings.TrimSpace(name(extensionID, lang)); resolved != "" {
			return resolved
		}
	}
	return extensionID
}

type host struct{ deps deps }

func (h *host) Clock() time.Time { return h.deps.Clock() }

func (h *host) Wait(ctx context.Context, delay time.Duration) bool {
	if delay == 0 || ctx.Err() != nil {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (h *host) Logf(format string, args ...any) { h.deps.Logf(format, args...) }

func (h *host) BotInfo(api botport.MentionClient) (string, string) {
	return h.deps.BotInfo(api.(botport.Client))
}

func (h *host) OwnerGrants() botport.OwnerTokenGrants { return h.deps.Grants() }

func (h *host) NativeRoute(ev botcard.MessageEvent, bot string, reads bool) bool {
	msg := ev.Message
	content := botcard.ParseContent(msg.MessageType, msg.Content, msg.Mentions)
	isBot := func(m botcard.Mention) bool { return m.ID.OpenID == bot }
	command := content.StripLeadingMentions(msg.Mentions, isBot)
	_, ai := botcard.AICommand(command)
	_, read := botcard.ReadCommand(command)
	topics := botguard.IsExecutableTopicsCommand(ev)
	return topics || ai || read && reads
}

func (h *host) Notice(ctx context.Context, api botport.MentionClient, ownerID, ownerChatID, chatID, status, uuid string) {
	client := api.(botport.Client)
	h.deps.Audit(ctx, channel.Feishu, "bot_mention_invite_"+status, "feishu:"+ownerID, map[string]any{"chat_id": chatID})
	text := i18n.T(h.deps.UserLang(), "hub-bots_chat.mention_invite_"+status, nil)
	_, err := client.Send(ctx, "chat_id", ownerChatID, botcard.TypeText, botcard.TextContent(text), uuid)
	h.deps.Logf("bots: mention wake invitation notice sent=%t status=%s", err == nil, status)
}

func (h *host) Accept(api botport.MentionClient, ownerID string, pairedAt time.Time, ev botcard.MessageEvent,
	message assistantwire.FeishuMessage, now time.Time) error {
	client := api.(botport.Client)
	if !h.deps.TakeSource(client, ownerID, pairedAt, ev.Message.ChatID, ev.Message.MessageID) {
		h.deps.Logf("bots: mention wake dropped: source unavailable")
		return nil
	}
	if !h.deps.BeginHandoff(client, ev, message.Wake.ThreadID != "") {
		h.deps.Logf("bots: mention wake dropped: handoff unavailable")
		return nil
	}
	if err := h.deps.ToAssistant(assistantwire.MethodFeishuMessage, message, now); err != nil {
		h.deps.Logf("bots: mention wake assistant handoff failed")
		return errors.New("feishu mention wake: assistant unavailable")
	}
	h.deps.Logf("bots: mention wake handed to assistant")
	return nil
}

func (h *host) MaxRequestBytes() int { return h.deps.MaxBytes() }

// Service owns the one lazy botport.Mentions instance for a Manager.
type Service struct {
	deps     deps
	once     sync.Once
	mentions botport.Mentions
}

// NewDeps assembles the Manager operations the handoff needs.
func NewDeps(clock func() time.Time,
	logf func(string, ...any), botInfo func(botport.Client) (string, string),
	grants func() botport.OwnerTokenGrants,
	audit func(context.Context, string, string, string, map[string]any),
	userLang func() i18n.Lang,
	takeSource func(botport.Client, string, time.Time, string, string) bool,
	beginHandoff func(botport.Client, botcard.MessageEvent, bool) bool,
	toAssistant func(string, any, time.Time) error, maxBytes func() int,
	extensionName func(string, i18n.Lang) string,
	mentionsFrom func(context.Context, string) []string) deps {
	return deps{
		Clock: clock, Logf: logf, BotInfo: botInfo, Grants: grants,
		Audit: audit, UserLang: userLang, TakeSource: takeSource, BeginHandoff: beginHandoff,
		ToAssistant: toAssistant, MaxBytes: maxBytes, ExtensionName: extensionName,
		MentionsFrom: mentionsFrom,
	}
}

// NewService builds the Core-side mention service holder.
func NewService(deps deps) *Service { return &Service{deps: deps} }

// Mentions returns the wired service, or nil when the Lark module is not provided.
func (s *Service) Mentions() botport.Mentions {
	s.once.Do(func() { s.mentions = botport.NewMentions(&host{deps: s.deps}) })
	return s.mentions
}

// Call keeps the Core connector authorization and dispatches the two legacy wire methods. The caller is extensionID;
// own is the channels its installed manifest contributes, and channelID the one it names as the source of the mention.
// The target channel's manifest trusts extensions, not channels (accepts_mentions_from), so the two ids may differ.
func (s *Service) Call(ctx context.Context, target func() botport.MentionTarget, extensionID string, own []channel.Item,
	channelID, method string, params json.RawMessage, active func() bool) (any, bool, error) {
	if method != "feishu_bot_identity" && method != "feishu_bot_wake" {
		return nil, false, nil
	}
	// The extension may only speak for a channel it contributes. The target channel's current holder must then trust
	// the extension in accepts_mentions_from, and its process must own the invocation. The list is resolved before the
	// paired client target is built; a missing resolver fails closed.
	if extensionID == "" || channelID == "" ||
		!slices.ContainsFunc(own, func(it channel.Item) bool { return it.ID == channelID }) {
		return nil, true, &rpc.Error{Code: extension.CodePermissionDenied, Message: "paired bot channel unavailable"}
	}
	if s.deps.MentionsFrom == nil || !slices.Contains(s.deps.MentionsFrom(ctx, channel.Feishu), extensionID) {
		return nil, true, &rpc.Error{Code: extension.CodePermissionDenied, Message: "paired bot channel unavailable"}
	}
	if !active() {
		return nil, true, &rpc.Error{Code: extension.CodePermissionDenied, Message: "paired bot channel unavailable"}
	}
	service := s.Mentions()
	if service == nil {
		return nil, true, errors.New("feishu mention wake: paired bot unavailable")
	}
	var t botport.MentionTarget
	if target != nil {
		t = target()
	}
	// Attach the host-resolved extension name only after authorization and target resolution,
	// so an unauthorized or missing target never triggers the manifest lookup.
	if named, ok := t.(Target); ok {
		var lang i18n.Lang
		if s.deps.UserLang != nil {
			lang = s.deps.UserLang()
		}
		t = named.WithSourceName(ResolveSourceName(s.deps.ExtensionName, lang, extensionID))
	}
	if method == "feishu_bot_identity" {
		result, err := service.Target(t, params)
		return result, true, err
	}
	return struct{}{}, true, service.Claim(t, params)
}
