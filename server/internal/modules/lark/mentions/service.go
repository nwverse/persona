// Package mentions adapts the portable Feishu group-mention wake algorithm in
// server/extensions/lark/mentions to the built-in Lark module: the botcard client and item
// shapes, the owner grant holder and the extension manager's handoff sink.
//
// It holds no extension or connector id; authorization and native-route policy stay with the
// extension manager through the Host interface. The composition root (internal/modules/all)
// wires this package to botport.MentionsHost and botport.Mentions.
//
//persona:layer application
package mentions

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/mentions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Client matches botport.MentionClient structurally so this module never imports botport.
type Client = interface {
	AppID() string
	Message(ctx context.Context, messageID string) ([]botcard.Item, error)
}

// Target matches botport.MentionTarget structurally.
type Target = interface {
	Client() Client
	OwnerID() string
	OwnerChatID() string
	PairedAt() time.Time
	Blocked(chatID string) bool
	Topic(chatID string) bool
	SourceName() string
}

// Grants matches botport.OwnerTokenGrants structurally.
type Grants = interface {
	OwnerToken(ctx context.Context, owner, scope, refused string) (token string, granted bool, err error)
}

// Host matches botport.MentionsHost structurally.
type Host interface {
	Clock() time.Time
	Wait(ctx context.Context, delay time.Duration) bool
	Logf(format string, args ...any)
	BotInfo(api Client) (openID, name string)
	OwnerGrants() Grants
	NativeRoute(ev botcard.MessageEvent, botOpenID string, reads bool) bool
	Notice(ctx context.Context, api Client, ownerID, ownerChatID, chatID, status, uuid string)
	Accept(api Client, ownerID string, pairedAt time.Time, ev botcard.MessageEvent,
		message assistantwire.FeishuMessage, now time.Time) error
	MaxRequestBytes() int
}

// Service implements the mention wake flow over the portable algorithm.
type Service struct {
	host Host
	svc  *mentions.Service
}

// NewService constructs the built-in mention service for the manager host.
func NewService(host Host) *Service {
	s := &Service{host: host}
	s.svc = mentions.NewService(&portableHost{host: host})
	return s
}

// Target serves feishu_bot_identity.
func (s *Service) Target(target Target, raw json.RawMessage) (map[string]string, error) {
	return s.svc.Identity(toTarget(target), raw)
}

// Claim serves feishu_bot_wake.
func (s *Service) Claim(target Target, raw json.RawMessage) error {
	return s.svc.Claim(toTarget(target), raw)
}

// Observe records an official mention event after the manager's native-route decision.
func (s *Service) Observe(target Target, ev botcard.MessageEvent, botOpenID string, reads bool, now time.Time) bool {
	if len(ev.Message.Mentions) == 0 {
		return false
	}
	native := target.Topic(ev.Message.ChatID) || s.host.NativeRoute(ev, botOpenID, reads)
	return s.svc.Observe(toTarget(target), convertEvent(ev), botOpenID, native, now)
}

// toTarget converts the port target and exposes the optional chat-list and history capabilities
// only when the concrete client implements them, matching the former type assertions.
func toTarget(target Target) mentions.Target {
	if target == nil {
		return mentions.Target{}
	}
	api := target.Client()
	var client mentions.Client
	var chats mentions.ChatLister
	var history mentions.HistoryReader
	if api != nil && !nilClient(api) {
		client = &botClient{Client: api, sourceName: target.SourceName()}
		if lister, ok := api.(botChatLister); ok {
			chats = &chatLister{inner: lister}
		}
		if reader, ok := api.(botHistoryReader); ok {
			history = &historyReader{inner: reader}
		}
	}
	owner := mentions.NewOwner(target.OwnerID(), target.OwnerChatID(), target.PairedAt())
	return mentions.NewTarget(client, chats, history, owner, target.Blocked, target.Topic)
}

// nilClient reports a typed-nil concrete client wrapped in the interface, so the portable
// package's api == nil guard still sees no client.
func nilClient(api Client) bool {
	v := reflect.ValueOf(api)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

type botClient struct {
	Client     Client
	sourceName string
}

func (c *botClient) AppID() string { return c.Client.AppID() }

func (c *botClient) Message(ctx context.Context, messageID string) ([]mentions.Message, error) {
	items, err := c.Client.Message(ctx, messageID)
	if err != nil {
		return nil, err
	}
	return convertItems(items), nil
}

type botChatLister interface {
	BotChats(ctx context.Context) ([]botcard.BotChatSummary, error)
}

type botHistoryReader interface {
	GroupMessagesAsUser(ctx context.Context, token, chatID string, start, end time.Time) ([]botcard.Item, error)
}

type chatLister struct {
	inner botChatLister
}

func (l *chatLister) BotChats(ctx context.Context) ([]mentions.Chat, error) {
	chats, err := l.inner.BotChats(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]mentions.Chat, 0, len(chats))
	for _, chat := range chats {
		out = append(out, mentions.NewChat(chat.ChatID(), chat.Name(), chat.OwnerID()))
	}
	return out, nil
}

type historyReader struct {
	inner botHistoryReader
}

func (r *historyReader) GroupMessagesAsUser(ctx context.Context, token, chatID string, start, end time.Time) ([]mentions.Message, error) {
	items, err := r.inner.GroupMessagesAsUser(ctx, token, chatID, start, end)
	if err != nil {
		return nil, mentions.NewAPIError(botcard.ErrorCode(err), httpStatus(err))
	}
	return convertItems(items), nil
}

type portableHost struct {
	host Host
}

func (h *portableHost) Clock() time.Time { return h.host.Clock() }
func (h *portableHost) Wait(ctx context.Context, d time.Duration) bool {
	return h.host.Wait(ctx, d)
}
func (h *portableHost) Logf(format string, args ...any) { h.host.Logf(format, args...) }

func (h *portableHost) BotInfo(api mentions.Client) (string, string) {
	return h.host.BotInfo(api.(*botClient).Client)
}

func (h *portableHost) Grants() mentions.Grants {
	if grants := h.host.OwnerGrants(); grants != nil {
		return &grantsAdapter{inner: grants}
	}
	return nil
}

func (h *portableHost) Notice(ctx context.Context, api mentions.Client, ownerID, ownerChatID, chatID, status, uuid string) {
	h.host.Notice(ctx, api.(*botClient).Client, ownerID, ownerChatID, chatID, status, uuid)
}

func (h *portableHost) Accept(ctx context.Context, api mentions.Client, ownerID string, pairedAt time.Time,
	event mentions.Event, request mentions.Request, now time.Time) error {
	ev := convertEventToCard(event)
	raw, _ := json.Marshal(ev)
	// The source name is host-supplied (the installed extension's manifest), carried on the
	// per-attempt target; it is never read from the request payload.
	sourceName := ""
	if client, ok := api.(*botClient); ok {
		sourceName = client.sourceName
	}
	wake := &assistantwire.FeishuMentionWake{
		Question:     request.Question(),
		SourceChatID: assistantwire.FeishuChatID(request.SourceChatID()),
		SourceName:   sourceName,
		ThreadID:     assistantwire.FeishuThreadID(request.ThreadID()),
		Quote:        request.Quote(),
		Context:      request.Context(),
		Images:       convertImages(request.Images()),
	}
	message := assistantwire.FeishuMessage{
		Event: raw, From: assistantwire.FeishuFromMentionWake, Wake: wake,
	}
	return h.host.Accept(api.(*botClient).Client, ownerID, pairedAt, ev, message, now)
}

func (h *portableHost) MaxRequestBytes() int { return h.host.MaxRequestBytes() }
func (h *portableHost) ReadCommand(text string) (string, bool) {
	return botcard.ReadCommand(text)
}
func (h *portableHost) MentionText(msgType, content string, ms []mentions.Mention, bot string) string {
	mentions := make([]botcard.Mention, len(ms))
	for i, m := range ms {
		mentions[i] = botcard.Mention{
			Key:  m.Key(),
			Name: m.Name(),
			ID: botcard.UserID{
				OpenID: m.OpenID(), UnionID: m.UnionID(), UserID: m.UserID(),
			},
		}
	}
	return botcard.BotMentionText(msgType, content, mentions, bot)
}
func (h *portableHost) Clip(text string, n int) string { return textfmt.Clip(text, n) }

type grantsAdapter struct {
	inner Grants
}

func (g *grantsAdapter) OwnerToken(ctx context.Context, owner, scope, refused string) (string, bool, error) {
	return g.inner.OwnerToken(ctx, owner, scope, refused)
}

func httpStatus(err error) int {
	var status interface{ HTTPStatus() int }
	if errors.As(err, &status) {
		return status.HTTPStatus()
	}
	return 0
}

func convertItems(items []botcard.Item) []mentions.Message {
	out := make([]mentions.Message, 0, len(items))
	for _, item := range items {
		lists := item.MentionList()
		ms := make([]mentions.Mention, len(item.Mentions))
		for i, raw := range item.Mentions {
			openID, unionID, userID := "", "", ""
			if i < len(lists) {
				openID, unionID, userID = lists[i].ID.OpenID, lists[i].ID.UnionID, lists[i].ID.UserID
			}
			ms[i] = mentions.NewMention(raw.Key, raw.ID, raw.IDType, raw.Name, openID, unionID, userID)
		}
		out = append(out, mentions.NewMessage(
			item.MessageID, item.ChatID, item.ThreadID, item.UpperMessageID, item.MsgType, item.At(),
			item.Deleted, item.Sender.SenderType, item.Sender.ID, item.Body.Content, ms,
		))
	}
	return out
}

func convertEvent(ev botcard.MessageEvent) mentions.Event {
	ms := make([]mentions.Mention, len(ev.Message.Mentions))
	for i, m := range ev.Message.Mentions {
		ms[i] = mentions.NewMention(m.Key, "", "", m.Name, m.ID.OpenID, m.ID.UnionID, m.ID.UserID)
	}
	return mentions.NewEvent(
		ev.Sender.SenderType, ev.Sender.SenderID.OpenID, ev.Message.ChatID, ev.Message.ChatType,
		ev.Message.MessageType, ev.Message.MessageID, ev.Message.ThreadID, ev.Message.Content,
		ev.Message.CreateTime, botcard.MsTime(ev.Message.CreateTime), ms,
	)
}

func convertEventToCard(event mentions.Event) botcard.MessageEvent {
	var ev botcard.MessageEvent
	ev.Sender.SenderType = event.SenderType()
	ev.Sender.SenderID.OpenID = event.SenderID()
	ev.Message.ChatID = event.ChatID()
	ev.Message.ChatType = event.ChatType()
	ev.Message.MessageType = event.MessageType()
	ev.Message.MessageID = event.MessageID()
	ev.Message.CreateTime = event.CreateTime()
	return ev
}

func convertImages(images []mentions.Image) []proto.Image {
	out := make([]proto.Image, 0, len(images))
	for _, image := range images {
		out = append(out, proto.Image{Mime: image.Mime(), Data: image.Data()})
	}
	return out
}
