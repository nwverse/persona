package mentions

import (
	"context"
	"strings"
	"time"
)

const (
	// ProbeMost bounds the groups probed during one chat resolution.
	ProbeMost    = 20
	readbackMost = 3
)

// Mention is one structured @ mention as read from a message.
type Mention struct {
	key     string
	id      string
	idType  string
	name    string
	openID  string
	unionID string
	userID  string
}

// NewMention constructs a mention, preserving every platform id type.
func NewMention(key, id, idType, name, openID, unionID, userID string) Mention {
	return Mention{
		key: key, id: id, idType: idType, name: name,
		openID: openID, unionID: unionID, userID: userID,
	}
}

// Key/Name/OpenID/UnionID/UserID expose the normalized mention identity to the host adapter.
func (m Mention) Key() string     { return m.key }
func (m Mention) Name() string    { return m.name }
func (m Mention) OpenID() string  { return m.openID }
func (m Mention) UnionID() string { return m.unionID }
func (m Mention) UserID() string  { return m.userID }

// Chat is a group visible to the bot, projected from the chat list.
type Chat struct {
	id      string
	name    string
	ownerID string
}

// NewChat constructs a chat summary.
func NewChat(id, name, ownerID string) Chat {
	return Chat{id: id, name: name, ownerID: ownerID}
}

// ID/Name/OwnerID expose the chat summary to the host adapter.
func (c Chat) ID() string      { return c.id }
func (c Chat) Name() string    { return c.name }
func (c Chat) OwnerID() string { return c.ownerID }

// Message is one group message or readback item.
type Message struct {
	id             string
	chatID         string
	threadID       string
	upperMessageID string
	msgType        string
	at             time.Time
	deleted        bool
	senderType     string
	senderID       string
	content        string
	mentions       []Mention
}

// NewMessage constructs a message.
func NewMessage(id, chatID, threadID, upperMessageID, msgType string, at time.Time,
	deleted bool, senderType, senderID, content string, mentions []Mention) Message {
	return Message{
		id: id, chatID: chatID, threadID: threadID, upperMessageID: upperMessageID, msgType: msgType, at: at,
		deleted: deleted, senderType: senderType, senderID: senderID, content: content, mentions: mentions,
	}
}

// Mentions exposes the message's structured mentions.
func (m Message) Mentions() []Mention { return m.mentions }

// Client is the subset of the bot client the matcher needs.
type Client interface {
	AppID() string
	Message(ctx context.Context, messageID string) ([]Message, error)
}

// ChatLister lists the groups the bot is in.
type ChatLister interface {
	BotChats(ctx context.Context) ([]Chat, error)
}

// HistoryReader reads one bounded window as the paired owner's grant.
type HistoryReader interface {
	GroupMessagesAsUser(ctx context.Context, token, chatID string, start, end time.Time) ([]Message, error)
}

// Match correlates history items with the requested question and bot identity.
type Match struct {
	api       Client
	owner     string
	app       string
	bot       string
	name      string
	question  string
	at        time.Time
	read      ReadCommand
	readbacks map[string][]Message
}

// NewMatch builds a matcher for one attempt.
func NewMatch(api Client, owner, question string, at time.Time, bot, name string, read ReadCommand) *Match {
	return &Match{
		api: api, owner: owner, app: api.AppID(), bot: bot, name: name,
		question: NormalizeQuestion(question, read), at: at, read: read,
		readbacks: make(map[string][]Message),
	}
}

func (m *Match) candidate(item Message, chat string) bool {
	return (item.chatID == "" || item.chatID == chat) && !item.deleted && item.upperMessageID == "" &&
		openMessageID.MatchString(item.id) && item.at.Sub(m.at).Abs() <= Window &&
		item.senderType == "user" && item.senderID == m.owner
}

// normalizeMentions resolves app-id and display-name mentions to the bot's open id, matching the
// tenant read's own mention list.
func (m *Match) normalizeMentions(item Message) []Mention {
	mentions := append([]Mention(nil), item.mentions...)
	for i := range mentions {
		mention := mentions[i]
		if mention.idType == "" && strings.HasPrefix(mention.id, "ou_") {
			mentions[i].openID = mention.id
		}
		switch {
		case mention.id == m.bot && (mention.idType == "" || mention.idType == "open_id"),
			m.app != "" && mention.id == m.app && (mention.idType == "" || mention.idType == "app_id"),
			mention.id == "" && m.name != "" && mention.name == m.name && strings.HasPrefix(mention.key, "@_user_"):
			mentions[i].openID = m.bot
		}
	}
	return mentions
}

func mentionsBot(mentions []Mention, botOpenID string) bool {
	if botOpenID == "" {
		return false
	}
	for _, mention := range mentions {
		if mention.openID == botOpenID {
			return true
		}
	}
	return false
}

func (m *Match) mentionedAnchor(item Message, mentionText func(string, string, []Mention, string) string) Anchor {
	mentions := m.normalizeMentions(item)
	if !mentionsBot(mentions, m.bot) ||
		NormalizeQuestion(mentionText(item.msgType, item.content, mentions, m.bot), m.read) != m.question {
		return Anchor{}
	}
	return Anchor{id: item.id, thread: item.threadID, at: item.at}
}

func (m *Match) anchor(ctx context.Context, item Message, chat string, mentionText func(string, string, []Mention, string) string) Anchor {
	if anchor := m.mentionedAnchor(item, mentionText); anchor.id != "" {
		return anchor
	}
	if len(item.mentions) == 0 || ctx.Err() != nil {
		return Anchor{}
	}
	// The tenant read can have the bot's open ID when the owner list does not. Read each candidate
	// at most once across all rounds and only accept the message that was requested.
	items, read := m.readbacks[item.id]
	if !read && len(m.readbacks) < readbackMost {
		fetched, err := m.api.Message(ctx, item.id)
		if err == nil {
			items = fetched
		}
		m.readbacks[item.id] = items
	}
	for _, readback := range items {
		if readback.chatID == "" {
			readback.chatID = chat
		}
		if readback.id == item.id && m.candidate(readback, chat) {
			if anchor := m.mentionedAnchor(readback, mentionText); anchor.id != "" {
				return anchor
			}
		}
	}
	return Anchor{}
}

// Scan records one history probe across the chats of a tier.
type Scan struct {
	chat       string
	anchor     Anchor
	items      int
	ownerItems int
	available  bool
	hadFailure bool
	ambiguous  bool
}

func (s *Scan) read(ctx context.Context, r *Reader, m *Match, chat string, nearest bool, mentionText func(string, string, []Mention, string) string) {
	items, available := r.messages(ctx, chat, m.at)
	s.available = s.available || available
	s.hadFailure = s.hadFailure || !available
	s.items += len(items)
	for _, item := range items {
		if !m.candidate(item, chat) {
			continue
		}
		s.ownerItems++
		found := m.anchor(ctx, item, chat, mentionText)
		if found.id == "" {
			continue
		}
		if nearest {
			s.anchor = nearerAnchor(s.anchor, found, m.at)
			continue
		}
		if s.chat != "" && (s.chat != chat || s.anchor.id != found.id) {
			s.ambiguous = true
			return
		}
		s.chat, s.anchor = chat, found
	}
}

// Chats are the candidate groups ordered by resolution priority.
type Chats struct {
	total                            int
	newlyJoined, named, owned, other []Chat
}

func classifyChats(list []Chat, before map[string]bool, t Target, name string) Chats {
	seen := make(map[string]bool, len(list))
	chats := make([]Chat, 0, len(list))
	for _, chat := range list {
		id := chat.id
		if !openChatID.MatchString(id) || t.blocked(id) || seen[id] {
			continue
		}
		seen[id] = true
		chats = append(chats, chat)
	}
	// The platform lists oldest first. Put recent memberships first within each priority.
	for i, j := 0, len(chats)-1; i < j; i, j = i+1, j-1 {
		chats[i], chats[j] = chats[j], chats[i]
	}
	tiers := Chats{total: len(chats)}
	for _, chat := range chats {
		switch {
		case before != nil && !before[chat.id]:
			tiers.newlyJoined = append(tiers.newlyJoined, chat)
		case name != "" && chat.name == name:
			tiers.named = append(tiers.named, chat)
		case chat.ownerID == t.owner.id:
			tiers.owned = append(tiers.owned, chat)
		default:
			tiers.other = append(tiers.other, chat)
		}
	}
	return tiers
}

func (c Chats) scan(ctx context.Context, r *Reader, m *Match, mentionText func(string, string, []Mention, string) string) Scan {
	var scan Scan
	var probed int
	for _, tier := range [][]Chat{c.newlyJoined, c.named, c.owned, c.other} {
		for _, chat := range tier {
			if probed == ProbeMost || ctx.Err() != nil || scan.ambiguous {
				return scan
			}
			probed++
			scan.read(ctx, r, m, chat.id, false, mentionText)
		}
	}
	return scan
}

// chatFallback resolves a unique newly joined or uniquely named group without owner history.
func chatFallback(host Host, chats Chats, t Target, w Request) string {
	var joined, named []Chat
	for _, chat := range chats.newlyJoined {
		if !t.topic(chat.id) {
			joined = append(joined, chat)
		}
	}
	for _, chat := range chats.named {
		if !t.topic(chat.id) &&
			(!w.ownerIsChatOwner || chat.ownerID == "" || chat.ownerID == t.owner.id) {
			named = append(named, chat)
		}
	}
	var id string
	switch {
	case len(joined) == 1:
		id = joined[0].id
	case len(joined) == 0 && len(named) == 1:
		id = named[0].id
	case len(named) > 1 || len(joined) > 1:
		host.Logf("bots: mention wake dropped: ambiguous group without owner history")
	}
	if id != "" {
		if w.invited {
			host.Logf("bots: mention wake resolved by unique post-join group without history match")
		} else {
			host.Logf("bots: mention wake resolved by chat name without owner history")
		}
	}
	return id
}

// delays are the waits between chat-list and history retries after an invitation.
func delays(invited bool) []time.Duration {
	if invited {
		return []time.Duration{0, 600 * time.Millisecond, 1500 * time.Millisecond, 3000 * time.Millisecond}
	}
	return []time.Duration{0}
}

// LogScan emits the bounded probe summary; the format is part of the operational log contract.
func LogScan(host Host, attempt, chats, newlyJoined, named, owned int, scan Scan) {
	host.Logf("bots: mention wake history scan attempt=%d chats=%d new=%d named=%d owned=%d items=%d owner_items=%d",
		attempt+1, chats, newlyJoined, named, owned, scan.items, scan.ownerItems)
}
