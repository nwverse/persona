package mentions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var scopes = [...]string{"im:message.group_msg:get_as_user", "im:message:readonly"}

// Grants supplies the owner's user token for one scope, refreshing a refused token when asked.
type Grants interface {
	OwnerToken(ctx context.Context, owner, scope, refused string) (token string, granted bool, err error)
}

// APIError is the platform error the host extracts from its client errors.
type APIError struct {
	code   int
	status int
}

// NewAPIError constructs a platform error.
func NewAPIError(code, status int) *APIError { return &APIError{code: code, status: status} }

func (e *APIError) Error() string {
	if e == nil {
		return "feishu mention wake: unknown error"
	}
	return "feishu mention wake: platform error"
}

// HTTPStatus reports the transport status for the 401 refresh branch.
func (e *APIError) HTTPStatus() int { return e.status }

// Target is the paired bot client and group policy for one attempt.
type Target struct {
	client  Client
	chats   ChatLister
	history HistoryReader
	owner   Owner
	blocked func(chatID string) bool
	topic   func(chatID string) bool
}

// NewTarget constructs the per-attempt target.
func NewTarget(client Client, chats ChatLister, history HistoryReader, owner Owner,
	blocked, topic func(chatID string) bool) Target {
	return Target{client: client, chats: chats, history: history, owner: owner, blocked: blocked, topic: topic}
}

// Request is the parsed feishu_bot_wake payload (the legacy wire fields stay until the
// protocol rename in W3/W4).
type Request struct {
	question     string
	sourceChatID string
	threadID     string
	quote        string
	context      string
	images       []Image

	appID            string
	chatID           string
	chatName         string
	ownerIsChatOwner bool
	localID          string
	atMS             int64
	invitation       string
	invited          bool
}

// UnmarshalJSON decodes the legacy wire fields into the private request shape.
func (r *Request) UnmarshalJSON(data []byte) error {
	var raw struct {
		Question     string `json:"question"`
		SourceChatID string `json:"larkx_chat_id"`
		ThreadID     string `json:"thread_id,omitempty"`
		Quote        string `json:"quote,omitempty"`
		Context      string `json:"context,omitempty"`
		Images       []struct {
			Mime string `json:"mime"`
			Data string `json:"data"`
		} `json:"images,omitempty"`
		AppID            string `json:"app_id"`
		ChatID           string `json:"open_chat_id"`
		ChatName         string `json:"chat_name"`
		OwnerIsChatOwner bool   `json:"owner_is_chat_owner"`
		LocalID          string `json:"larkx_message_id"`
		AtMS             int64  `json:"create_time_ms"`
		Invitation       string `json:"invite_status"`
		Invited          bool   `json:"invited"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	images := make([]Image, 0, len(raw.Images))
	for _, image := range raw.Images {
		images = append(images, Image{mime: image.Mime, data: image.Data})
	}
	*r = Request{
		question: raw.Question, sourceChatID: raw.SourceChatID, threadID: raw.ThreadID,
		quote: raw.Quote, context: raw.Context, images: images, appID: raw.AppID,
		chatID: raw.ChatID, chatName: raw.ChatName, ownerIsChatOwner: raw.OwnerIsChatOwner,
		localID: raw.LocalID, atMS: raw.AtMS, invitation: raw.Invitation, invited: raw.Invited,
	}
	return nil
}

// Read-only accessors used by the host handoff.
func (r Request) Question() string     { return r.question }
func (r Request) SourceChatID() string { return r.sourceChatID }
func (r Request) ThreadID() string     { return r.threadID }
func (r Request) Quote() string        { return r.quote }
func (r Request) Context() string      { return r.context }
func (r Request) Images() []Image      { return r.images }

// Image is one allowed inline image of a wake request.
type Image struct {
	mime string
	data string
}

// Mime/Data expose the image to the host adapter.
func (i Image) Mime() string { return i.mime }
func (i Image) Data() string { return i.data }

// Event is an official message event observed from the bot connection, or the synthesized
// group message event handed to the host.
type Event struct {
	senderType  string
	senderID    string
	chatID      string
	chatType    string
	messageType string
	messageID   string
	threadID    string
	content     string
	mentions    []Mention
	createTime  string
	at          time.Time
}

// NewEvent constructs an event.
func NewEvent(senderType, senderID, chatID, chatType, messageType, messageID, threadID,
	content, createTime string, at time.Time, mentions []Mention) Event {
	return Event{
		senderType: senderType, senderID: senderID, chatID: chatID, chatType: chatType,
		messageType: messageType, messageID: messageID, threadID: threadID, content: content,
		mentions: mentions, createTime: createTime, at: at,
	}
}

// Read-only accessors used by the host adapter.
func (e Event) SenderType() string  { return e.senderType }
func (e Event) SenderID() string    { return e.senderID }
func (e Event) ChatID() string      { return e.chatID }
func (e Event) ChatType() string    { return e.chatType }
func (e Event) MessageType() string { return e.messageType }
func (e Event) MessageID() string   { return e.messageID }
func (e Event) CreateTime() string  { return e.createTime }

// Mentions exposes the event's structured mentions.
func (e Event) Mentions() []Mention { return e.mentions }

// Host supplies the manager operations needed to validate, observe and hand off a wake.
type Host interface {
	Clock() time.Time
	Wait(ctx context.Context, delay time.Duration) bool
	Logf(format string, args ...any)
	BotInfo(api Client) (openID, name string)
	Grants() Grants
	Notice(ctx context.Context, api Client, ownerID, ownerChatID, chatID, status, uuid string)
	Accept(ctx context.Context, api Client, ownerID string, pairedAt time.Time, event Event, request Request, now time.Time) error
	MaxRequestBytes() int
	ReadCommand(text string) (string, bool)
	MentionText(msgType, content string, mentions []Mention, bot string) string
	Clip(text string, n int) string
}

// Service owns the ledger and runs the mention-wake algorithm against a host.
type Service struct {
	ledger *Ledger
	host   Host
}

// NewService creates the mention service.
func NewService(host Host) *Service {
	return &Service{ledger: NewLedger(), host: host}
}

// Reader reuses the owner's grants across candidates, including a refreshed token.
type Reader struct {
	history HistoryReader
	grants  Grants
	owner   string
	tokens  [len(scopes)]string
	checked [len(scopes)]bool
	failed  bool
}

func newReader(history HistoryReader, grants Grants, owner string) *Reader {
	return &Reader{history: history, grants: grants, owner: owner}
}

func (r *Reader) token(ctx context.Context, i int) string {
	if r.grants != nil && !r.checked[i] {
		r.checked[i] = true
		token, granted, err := r.grants.OwnerToken(ctx, r.owner, scopes[i], "")
		r.failed = r.failed || err != nil
		if err == nil && granted {
			r.tokens[i] = token
		}
	}
	return r.tokens[i]
}

func (r *Reader) hasGrant(ctx context.Context) bool {
	for i := range scopes {
		if r.token(ctx, i) != "" {
			return true
		}
	}
	return false
}

func errorCode(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.code
	}
	return 0
}

func wakeUnauthorized(err error) bool {
	var status interface{ HTTPStatus() int }
	return errors.As(err, &status) && status.HTTPStatus() == http.StatusUnauthorized
}

func tokenGone(code int) bool { return code == 99991663 || code == 99991664 || code == 99991661 }

func (r *Reader) messages(ctx context.Context, chat string, at time.Time) ([]Message, bool) {
	start, end := at.Add(-Window), at.Add(Window)
	for i, scope := range scopes {
		token := r.token(ctx, i)
		if token == "" {
			continue
		}
		items, err := r.history.GroupMessagesAsUser(ctx, token, chat, start, end)
		code := errorCode(err)
		if tokenGone(code) || code == 99991668 || code == 99991677 || wakeUnauthorized(err) {
			fresh, granted, refreshErr := r.grants.OwnerToken(ctx, r.owner, scope, token)
			r.tokens[i] = ""
			if refreshErr != nil || !granted || fresh == "" {
				continue
			}
			r.tokens[i] = fresh
			items, err = r.history.GroupMessagesAsUser(ctx, fresh, chat, start, end)
		}
		if err == nil {
			return items, true
		}
	}
	return nil, false
}

func (s *Service) waitRetry(ctx context.Context, delay time.Duration) bool {
	if delay == 0 || ctx.Err() != nil {
		return ctx.Err() == nil
	}
	return s.host.Wait(ctx, delay)
}

// Identity serves feishu_bot_identity: validate the group hint and remember the chat list snapshot.
func (s *Service) Identity(target Target, raw json.RawMessage) (map[string]string, error) {
	var in struct {
		ChatID string `json:"open_chat_id"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		s.host.Logf("bots: mention wake identity rejected: invalid request")
		return nil, err
	}
	api, owner := target.client, target.owner
	if api == nil || owner.id == "" || owner.chatID == "" {
		s.host.Logf("bots: mention wake identity rejected: paired bot unavailable")
		return map[string]string{}, nil
	}
	if in.ChatID != "" && (!openChatID.MatchString(in.ChatID) || target.blocked(in.ChatID)) {
		s.host.Logf("bots: mention wake identity rejected: invalid or blocked group")
		return map[string]string{}, nil
	}
	app := api.AppID()
	if in.ChatID == "" && target.chats != nil {
		started := s.host.Clock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if list, err := target.chats.BotChats(ctx); err == nil && ctx.Err() == nil {
			s.ledger.RememberChats(app, owner, list, started)
		}
	}
	return map[string]string{"app_id": app}, nil
}

// Observe records an official mention event even when its group has no native route. The caller
// has already decided whether the message uses a native route.
func (s *Service) Observe(target Target, ev Event, bot string, native bool, now time.Time) bool {
	if len(ev.mentions) == 0 || !openMessageID.MatchString(ev.messageID) || ev.at.IsZero() {
		return false
	}
	if !mentionsBot(ev.mentions, bot) {
		return false
	}
	question := s.host.MentionText(ev.messageType, ev.content, ev.mentions, bot)
	if NormalizeQuestion(question, s.host.ReadCommand) == "" {
		return false
	}
	key := NewKey(target.client.AppID(), target.owner, ev.chatID, question, s.host.ReadCommand)
	return s.ledger.Observe(key, Anchor{id: ev.messageID, thread: ev.threadID, at: ev.at, native: native}, now)
}

// Claim serves feishu_bot_wake: validate, correlate, resolve the group and hand the source over.
func (s *Service) Claim(target Target, raw json.RawMessage) error {
	var envelope struct {
		Wake Request `json:"wake"`
	}
	if len(raw) > s.host.MaxRequestBytes() || json.Unmarshal(raw, &envelope) != nil {
		s.host.Logf("bots: mention wake rejected: invalid request")
		return errors.New("feishu mention wake: invalid request")
	}
	w := envelope.Wake
	now := s.host.Clock()
	at := time.UnixMilli(w.atMS)
	if (w.chatID != "" && !openChatID.MatchString(w.chatID)) || !localID.MatchString(w.localID) ||
		!localID.MatchString(w.sourceChatID) || NormalizeQuestion(w.question, s.host.ReadCommand) == "" || len(w.question) > 20000 ||
		at.Before(now.Add(-TTL)) || at.After(now.Add(Window)) ||
		w.invited != (w.invitation == "joined") {
		s.host.Logf("bots: mention wake rejected: invalid message")
		return errors.New("feishu mention wake: invalid message")
	}
	switch w.invitation {
	case "already_in_chat", "joined", "pending_approval", "restricted":
	default:
		s.host.Logf("bots: mention wake rejected: invalid invitation status")
		return errors.New("feishu mention wake: invalid invitation status")
	}
	api, owner := target.client, target.owner
	if api == nil || w.appID != api.AppID() ||
		owner.id == "" || owner.chatID == "" {
		s.host.Logf("bots: mention wake rejected: paired bot unavailable")
		return errors.New("feishu mention wake: paired bot unavailable")
	}
	if target.blocked(w.chatID) {
		s.host.Logf("bots: mention wake rejected: group blocked")
		return errors.New("feishu mention wake: paired bot unavailable")
	}
	key := NewKey(api.AppID(), owner, w.chatID, w.question, s.host.ReadCommand)
	if !s.ledger.Start(key, w.localID, now) {
		s.host.Logf("bots: mention wake dropped: duplicate local message")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if w.invitation == "pending_approval" || w.invitation == "restricted" {
		s.host.Notice(ctx, api, owner.id, owner.chatID, w.chatID, w.invitation, Digest(key, w.localID))
		return nil
	}
	if target.topic(w.chatID) {
		s.host.Logf("bots: mention wake dropped: group uses the native topic route")
		return nil
	}

	var anchor Anchor
	if !w.invited {
		waitCtx, stop := context.WithTimeout(ctx, Wait)
		var ambiguous bool
		w.chatID, anchor, ambiguous = s.ledger.Wait(waitCtx, key, at, s.host.Clock)
		stop()
		if ambiguous {
			s.host.Logf("bots: mention wake dropped: ambiguous official events")
			return nil
		}
		if anchor.id != "" {
			s.host.Logf("bots: mention wake matched official event")
		}
	}
	if w.chatID == "" {
		w.chatID, anchor = s.resolveChat(ctx, target, w, at)
		if w.chatID == "" {
			s.host.Logf("bots: mention wake dropped: could not resolve open_chat_id")
			return nil
		}
	}
	if target.blocked(w.chatID) || target.topic(w.chatID) {
		s.host.Logf("bots: mention wake dropped: resolved group blocked or uses the native topic route")
		return nil
	}
	if anchor.native {
		s.host.Logf("bots: mention wake dropped: official event uses a native route")
		return nil
	}
	if anchor.id == "" && key.chat != "" {
		var found bool
		anchor, found = s.findMessage(ctx, target, w, at)
		if anchor.id == "" && found {
			// The owner grant worked, but the request was absent, recalled, or ambiguous.
			s.host.Logf("bots: mention wake dropped: no unambiguous owner history message")
			return nil
		}
	}
	key = NewKey(api.AppID(), owner, w.chatID, w.question, s.host.ReadCommand)
	if anchor.id == "" {
		s.host.Logf("bots: mention wake using synthetic source")
		anchor = Anchor{id: SyntheticID(key, w.localID), at: at}
	}
	if !s.ledger.Claim(key, w.localID, anchor, s.host.Clock()) {
		s.host.Logf("bots: mention wake dropped: duplicate source")
		return nil
	}
	event := Event{
		senderType:  "user",
		senderID:    owner.id,
		chatID:      w.chatID,
		chatType:    "group",
		messageType: "text",
		messageID:   anchor.id,
		createTime:  strconv.FormatInt(anchor.at.UnixMilli(), 10),
		at:          anchor.at,
	}
	// Keep the thread in the additive wake payload. An older assistant sees a group event
	// without a thread or top-level admission, so it cannot start an ordinary topic run.
	w.threadID = anchor.thread
	w.question = s.host.Clip(w.question, 5000)
	w.quote = s.host.Clip(w.quote, 4000)
	w.context = s.host.Clip(w.context, 12000)
	w.images = filterImages(w.images)
	return s.host.Accept(ctx, api, owner.id, owner.pairedAt, event, w, now)
}

func filterImages(images []Image) []Image {
	kept := make([]Image, 0, min(4, len(images)))
	for _, image := range images {
		if !strings.HasPrefix(image.mime, "image/") || image.data == "" || len(image.data) > 4<<20 {
			continue
		}
		kept = append(kept, Image{mime: image.mime, data: image.data})
		if len(kept) == 4 {
			break
		}
	}
	return kept
}

// findMessage keeps selecting the nearest message within the window for a known chat.
func (s *Service) findMessage(ctx context.Context, t Target, w Request, at time.Time) (Anchor, bool) {
	r := newReader(t.history, s.host.Grants(), t.owner.id)
	if r.history == nil || !r.hasGrant(ctx) {
		return Anchor{}, false
	}
	bot, name := s.host.BotInfo(t.client)
	match := NewMatch(t.client, t.owner.id, w.question, at, bot, name, s.host.ReadCommand)
	if match.bot == "" {
		return Anchor{}, false
	}
	var available bool
	for attempt, delay := range delays(w.invited) {
		if !s.waitRetry(ctx, delay) {
			break
		}
		var scan Scan
		scan.read(ctx, r, match, w.chatID, true, s.host.MentionText)
		LogScan(s.host, attempt, 1, 0, 0, 0, scan)
		if scan.anchor.id == "" && !scan.anchor.at.IsZero() {
			s.host.Logf("bots: mention wake dropped: ambiguous owner history messages")
			return Anchor{}, true
		}
		if scan.anchor.id != "" {
			return scan.anchor, true
		}
		if scan.hadFailure {
			s.host.Logf("bots: mention wake owner history lookup incomplete")
		}
		available = available || scan.available
	}
	return Anchor{}, available || ctx.Err() != nil
}

func (s *Service) resolveChat(ctx context.Context, t Target, w Request, at time.Time) (string, Anchor) {
	if t.chats == nil {
		s.host.Logf("bots: mention wake chat list unavailable")
		return "", Anchor{}
	}
	var before map[string]bool
	if w.invited {
		before = s.ledger.PriorChats(t.client.AppID(), t.owner, s.host.Clock())
	}
	r := newReader(t.history, s.host.Grants(), t.owner.id)
	var match Match
	hasGrant := r.hasGrant(ctx)
	if hasGrant && r.history != nil {
		bot, name := s.host.BotInfo(t.client)
		match = *NewMatch(t.client, t.owner.id, w.question, at, bot, name, s.host.ReadCommand)
	}
	var chats Chats
	for attempt, delay := range delays(w.invited) {
		if !s.waitRetry(ctx, delay) {
			break
		}
		list, err := t.chats.BotChats(ctx)
		if err != nil {
			s.host.Logf("bots: mention wake chat list failed")
			LogScan(s.host, attempt, 0, 0, 0, 0, Scan{})
			continue
		}
		chats = classifyChats(list, before, t, strings.TrimSpace(w.chatName))
		var scan Scan
		if match.bot != "" {
			scan = chats.scan(ctx, r, &match, s.host.MentionText)
		}
		LogScan(s.host, attempt, chats.total, len(chats.newlyJoined), len(chats.named), len(chats.owned), scan)
		switch {
		case scan.ambiguous:
			s.host.Logf("bots: mention wake dropped: ambiguous owner history messages")
			return "", Anchor{}
		case scan.anchor.id != "":
			s.host.Logf("bots: mention wake resolved by owner history")
			return scan.chat, scan.anchor
		case scan.hadFailure:
			s.host.Logf("bots: mention wake owner history lookup incomplete")
		case match.bot != "":
			s.host.Logf("bots: mention wake owner history contained no matching message")
		}
	}
	if ctx.Err() == nil && (w.invited || !hasGrant && !r.failed) {
		return chatFallback(s.host, chats, t, w), Anchor{}
	}
	return "", Anchor{}
}
