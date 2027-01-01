package access

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the item visibility boundary asks of the assistant around it: fresh configuration, the extension
// manager's provider declaration, and the session/device/to-do facts behind a private space. Every method is a read;
// the decisions and their fail-closed order stay here.
type Host interface {
	FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	Ready(ctx context.Context) error
	ExtensionProvider(source string) bool
	ExtensionDisplayName(id string, lang i18n.Lang) string

	SessionSpaceBlocked(ctx context.Context, hintMachine, sid string) bool
	JustMeNow(machine, session string) bool
	CanonicalMachine(machine string) string
	SettingsMachines(ctx context.Context) (machine, mainRoute string)
	ConversationMachine(ctx context.Context, sid, machine string) string
	DeviceIDs(ctx context.Context) []string
	NotedSpaces(ctx context.Context, ids []string) (map[string]string, error)
	Session(ctx context.Context, machine, sid string) (proto.Session, bool)
	TrackBlocksTaskTransfer(ctx context.Context, space string) bool
	TrackConfirmsOrRedacts(ctx context.Context, space string) bool

	Todo(ctx context.Context, id string) (book.Todo, bool, error)
	LastAgent(t book.Todo) book.TodoAgent
	TodoPolicyBlocked(ctx context.Context, hintMachine string, t book.Todo) bool

	OriginInbox(ctx context.Context, machine, session string) (inbox, known bool)
	OriginOf(ctx context.Context, session string) (origins.Origin, bool)
	GuestOf(ctx context.Context, machine, session string) (guest bool, err error)
	SameMachine(a, b string) bool
	ToolAccess(name string) (known, readOnly bool)
	ConnectorTool(name string) bool
	VisibilityTool(name string) (source, kind string, generic, known bool)
	Up(w http.ResponseWriter, r *http.Request) bool
}

// Access authorizes item content before a model reads it and answers the owner-style privacy checks.
type Access struct {
	book        *ledger.Book
	desk        *source.Desk
	host        Host
	unavailable error
}

// New binds the boundary to the ledger, the source directory and the assistant's facts.
func New(book *ledger.Book, desk *source.Desk, host Host, unavailable error) *Access {
	return &Access{book: book, desk: desk, host: host, unavailable: unavailable}
}

// RequiresChosenSender says whether an automatic reply to source must wait for the user to choose its sender.
func (a *Access) RequiresChosenSender(src string) bool { return a.desk.RequiresChosenSender(src) }

// BatchAllowed runs before pre-admission grouping can call its model, group tool, fallback or append. The fresh
// configuration is returned so candidate events from the same batch can be filtered with the same snapshot.
func (a *Access) BatchAllowed(ctx context.Context, src string, t connector.InboxThing) (assistantwire.InboxConfig, bool) {
	cfg, err := a.host.FreshConfig(ctx)
	if err != nil {
		return assistantwire.InboxConfig{}, false
	}
	if source.ThingItem(src, t).IsVisibilityExcluded(cfg.Visibility) {
		a.Quarantine(ctx, cfg.Visibility)
		return cfg, false
	}
	return cfg, true
}

// ProviderAllowed requires positive provider support before any selected source's content reaches a model. The two
// Lark providers implement the boundary; every other source must declare it through the extension manager. This also
// protects transient dry-run items, which have no stored quarantine marker.
func (a *Access) ProviderAllowed(cfg *assistantwire.InboxVisibilityConfig, src string) bool {
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 || !cfg.AppliesTo(src) {
		return true
	}
	if src == "lark" {
		return true
	}
	return a.host.ExtensionProvider(src)
}

// Providers resolves the provider facts for every named source under cfg.
func (a *Access) Providers(cfg *assistantwire.InboxVisibilityConfig) map[string]bool {
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 {
		return nil
	}
	return inboxcontext.ResolveProviders(cfg, a.book.NamedSources(), a.ProviderAllowed)
}

// Gate is the routes' visibility gate over the same fresh configuration and ledger.
func (a *Access) Gate() inboxcontext.VisGate {
	loadCfg := func(ctx context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		cfg, err := a.host.FreshConfig(ctx)
		return cfg.Visibility, err
	}
	return inboxcontext.NewVisGate(a.host.Up, loadCfg, a.Providers,
		func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (bool, error) {
			return a.book.GateItemVisible(ctx, id, visCfg, allowed)
		}, a.unavailable, ledger.ErrNoItem)
}

// ItemUp applies the gate to one item route.
func (a *Access) ItemUp(w http.ResponseWriter, r *http.Request) bool { return a.Gate().ItemUp(w, r) }

// ResolveRuleVis resolves the extension-rule visibility snapshot from the hub configuration.
func (a *Access) ResolveRuleVis(ctx context.Context, hasExt bool) (inboxcontext.RuleVisSnapshot, bool) {
	return inboxcontext.ResolveRuleVis(ctx, hasExt, func(c context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		cfg, err := a.host.FreshConfig(c)
		return cfg.Visibility, err
	}, a.Providers)
}

// ExtensionName labels an extension source for people, or "" when the manager cannot name it.
func (a *Access) ExtensionName(id string, l i18n.Lang) string {
	if id != "" {
		return inboxcontext.ExtensionLabel(a.host.ExtensionDisplayName(id, l))
	}
	return ""
}

// ItemAllowed authorizes one item immediately before any model prompt is built from its content. The display cache
// is not an authorization input. Existing items are quarantined in the same pass; callers handling a not-yet-admitted
// item persist the excluded verdict themselves. A configuration error never permits a model read.
func (a *Access) ItemAllowed(ctx context.Context, it *record.InboxItem) (bool, error) {
	cfg, err := a.host.FreshConfig(ctx)
	if err != nil || it == nil {
		return it == nil && err == nil, err
	}
	src, allowed := a.book.ModelVisibilityFacts(it, cfg.Visibility)
	return a.modelMayRead(ctx, cfg.Visibility, src, allowed), nil
}

// RefAllowed authorizes the object a Ref names immediately before a model prompt is built from its content. The
// current object wins inside the ledger; a removed one is judged by the original, keeping the old removed-item
// exception. A configuration error never permits a model read.
func (a *Access) RefAllowed(ctx context.Context, r ledger.Ref) (bool, error) {
	cfg, err := a.host.FreshConfig(ctx)
	if err != nil {
		return false, err
	}
	src, allowed := a.book.ModelVisibilityFor(r, cfg.Visibility)
	return a.modelMayRead(ctx, cfg.Visibility, src, allowed), nil
}

// IDAllowed is ItemAllowed for who holds only a copy of the item under id: one that left the inbox goes to no model.
func (a *Access) IDAllowed(ctx context.Context, id string) (bool, error) {
	cfg, err := a.host.FreshConfig(ctx)
	if err != nil {
		return false, err
	}
	src, allowed := a.book.StoredVisibilityFacts(id, cfg.Visibility)
	return a.modelMayRead(ctx, cfg.Visibility, src, allowed), nil
}

func (a *Access) modelMayRead(ctx context.Context, cfg *assistantwire.InboxVisibilityConfig, src string, allowed bool) bool {
	if a.ProviderAllowed(cfg, src) && allowed {
		return true
	}
	a.Quarantine(ctx, cfg)
	return false
}

// Quarantine makes the source boundary retroactive without deleting content or sent-attempt audit. The persistent
// marker also closes old suggestions and direct confirmation calls, including if a source later redelivers the same
// stored item. A matched item's unfinished handling returns to the owner in the same pass.
func (a *Access) Quarantine(ctx context.Context, cfg *assistantwire.InboxVisibilityConfig) {
	writes := a.book.QuarantineVisibility(cfg, time.Now())
	a.book.SaveWrites(ctx, writes, "the chat visibility quarantine")
}

// ReplyPreview returns a bounded single-line preview for replyTo in target from open, non-excluded inbox items
// matching channel's family, enforcing visCfg fail-closed and breaking ties deterministically by UpdatedAt
// descending, then ID ascending.
func (a *Access) ReplyPreview(channel, target, replyTo string, visCfg *assistantwire.InboxVisibilityConfig) string {
	return a.book.ReplyPreview(outboundvoice.ChannelFamily, channel, target, replyTo, visCfg)
}

// TargetLocked captures the conversation coordinates for an inbox item while the caller holds the ledger lock (it
// takes the directory's lock, never disk or DB).
func TargetLocked(desk *source.Desk, it *record.InboxItem) ownerstyle.Target {
	if it == nil {
		return ownerstyle.Target{}
	}
	var todoID, larkFeed, larkSender, mailAcct, mailFrom, connThread string
	var larkGroup, larkTopic bool
	var connTags []connector.Tag
	if it.Agent != nil {
		todoID = strings.TrimSpace(it.Agent.TodoID)
	}
	if it.Lark != nil {
		larkFeed, larkSender, larkGroup, larkTopic = it.Lark.FeedID, it.Lark.SenderID, it.Lark.IsGroup, it.Lark.IsTopic
	}
	if it.Mail != nil {
		mailAcct, mailFrom = it.Mail.AccountID, it.Mail.From.Email
	}
	if it.Connector != nil {
		connThread, connTags = it.Connector.Thread, it.Connector.Tags
	}
	src, conv, contactID, account, isDirect, isBot, isGroup, _, isMail := inboxreconcile.ResolveOwnerStyleTargetFields(
		it.Source, it.Kind, it.AccountName,
		it.Lark != nil, larkFeed, larkSender, larkGroup, larkTopic,
		it.Mail != nil, mailAcct, mailFrom,
		it.Connector != nil, connThread, connTags,
		record.MigratedConnectorID, desk.MessageTarget, outboundvoice.LarkChatFeed, inboxcontext.UnambiguousConnectorSender,
	)
	out := ownerstyle.Target{Source: src, Conversation: conv, KbChat: desk.KBChat(it), ItemID: strings.TrimSpace(it.ID), TodoID: todoID, ContactID: contactID, Account: account, IsDirect: isDirect, IsBot: isBot}
	if isMail {
		out.Chat = assistantwire.ToneChatMail
	} else if it.Lark != nil && strings.TrimSpace(it.Lark.FeedID) != "" {
		out.Chat = ownerstyle.ChatShape(!it.Lark.IsGroup, it.Lark.IsGroup, it.Lark.IsTopic)
	} else if it.Connector != nil {
		out.Chat = ownerstyle.ChatShape(it.Kind == "dm", isGroup, false)
	}
	return out
}

type sessionRef struct {
	machine string
	session string
}

// ConversationExcluded reports whether any stored inbox item for the conversation (or any item in its bidirectional
// MergedInto/MergedFrom/VisibilityContentRefs connected component) is quarantined by VisibilityExcluded, excluded by
// visCfg, active in a "Just me" private turn, or linked to a session/Todo/agent in an isolated/redacting space. Fails
// closed if inbox, noted-space, or todo state cannot be read.
func (a *Access) ConversationExcluded(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool, visCfg *assistantwire.InboxVisibilityConfig) bool {
	if err := a.host.Ready(ctx); err != nil {
		return true // Fail closed on cold-start or DB read error so persisted quarantine markers are never bypassed.
	}
	todoIDs := map[string]bool{}
	if tid := strings.TrimSpace(target.TodoID); tid != "" {
		todoIDs[tid] = true
	}
	sessions := map[sessionRef]bool{}

	c := conversation(target, chats, targetIDs)
	if a.related(target.ItemID, &c, chats, visCfg, todoIDs, sessions) {
		return true
	}
	return a.componentBlocked(ctx, todoIDs, sessions, false)
}

func (a *Access) componentBlocked(ctx context.Context, todoIDs map[string]bool, sessions map[sessionRef]bool, requireKnown bool) bool {
	for ref := range sessions {
		if a.SessionBlocked(ctx, ref.machine, ref.session, requireKnown) {
			return true
		}
	}
	for todoID := range todoIDs {
		t, ok, err := a.host.Todo(ctx, todoID)
		if err != nil || (ok && a.TodoBlocked(ctx, t)) {
			return true
		}
	}
	return false
}

// related says whether the item id or one of conversation c (nil: none), or anything merged with them, excludes the
// conversation alone, and else notes the to-dos and the sessions they are linked to.
func (a *Access) related(id string, c *source.Conversation, chats []*kb.Chat, visCfg *assistantwire.InboxVisibilityConfig, todoIDs map[string]bool, sessions map[sessionRef]bool) bool {
	to, excluded := a.desk.RelatedTo(id, c, visCfg, func(from string) bool {
		return ownerstyle.VisibilityApplies(visCfg, from, chats) && visCfg.DirectChats
	})
	for _, id := range to.Todos() {
		todoIDs[id] = true
	}
	for _, ref := range to.Sessions() {
		sessions[sessionRef{machine: ref.MachineID, session: ref.SessionID}] = true
	}
	return excluded
}

func conversation(target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) source.Conversation {
	at := make([][2]string, len(chats))
	for i, c := range chats {
		at[i] = [2]string{c.SourceID, knowledge.ChatConnector(c)}
	}
	return source.NewConversation(target.Source, target.ContactID, targetIDs, at)
}

// SessionBlocked reports whether session sid is in an active "Just me" private turn or belongs to an
// isolated/redacting track (failing closed on store errors).
func (a *Access) SessionBlocked(ctx context.Context, hintMachine, sid string, requireKnown ...bool) bool {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return false
	}
	hintMachine = strings.TrimSpace(hintMachine)
	if a.host.SessionSpaceBlocked(ctx, hintMachine, sid) {
		return true
	}
	machineID, mainRoute := a.host.SettingsMachines(ctx)
	seenMachine := map[string]bool{}
	checkJustMe := func(m string) bool {
		m = a.host.CanonicalMachine(strings.TrimSpace(m))
		if m == "" || seenMachine[m] {
			return false
		}
		seenMachine[m] = true
		return a.host.JustMeNow(m, sid)
	}
	if checkJustMe(hintMachine) || checkJustMe(machineID) || checkJustMe(mainRoute) || checkJustMe(a.host.ConversationMachine(ctx, sid, "")) {
		return true
	}
	for _, d := range a.host.DeviceIDs(ctx) {
		if checkJustMe(d) {
			return true
		}
	}
	noted, err := a.host.NotedSpaces(ctx, []string{sid})
	if err != nil {
		return true
	}
	if sp, known := noted[sid]; !known && len(requireKnown) > 0 && requireKnown[0] {
		session, ok := a.host.Session(ctx, hintMachine, sid)
		return !ok || a.host.TrackBlocksTaskTransfer(ctx, spacework.RunSpace(session))
	} else if sp != "" {
		if a.host.TrackConfirmsOrRedacts(ctx, sp) {
			return true
		}
	}
	return false
}

// TodoBlocked mirrors visual_evidence.go:askPolicyBlocked across the Todo's own spaces, origin, supervisor, and all
// bound agents (including Cwd-derived spaces, "Just me" turns, and noted conversation spaces; store errors fail
// closed).
func (a *Access) TodoBlocked(ctx context.Context, t book.Todo) bool {
	hintMachine := a.host.LastAgent(t).MachineID
	if a.host.TodoPolicyBlocked(ctx, hintMachine, t) {
		return true
	}
	if t.Origin != "" && a.SessionBlocked(ctx, hintMachine, t.Origin) {
		return true
	}
	if t.Supervision != nil && t.Supervision.Supervisor != "" && a.SessionBlocked(ctx, hintMachine, t.Supervision.Supervisor) {
		return true
	}
	for _, ag := range t.Agents {
		if ag.MachineID != "" && ag.SessionID != "" && a.host.JustMeNow(ag.MachineID, ag.SessionID) {
			return true
		}
		if ag.Cwd != "" {
			if sp := identity.SpaceAt(ag.Cwd); sp != "" && a.host.TrackConfirmsOrRedacts(ctx, sp) {
				return true
			}
		}
		if ag.SessionID != "" && a.SessionBlocked(ctx, ag.MachineID, ag.SessionID) {
			return true
		}
	}
	return false
}

// HasBotItem reports whether any InboxItem matching the target conversation or contact is classified as KindBot.
// Fails closed if the inbox store cannot be loaded.
func (a *Access) HasBotItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool {
	if err := a.host.Ready(ctx); err != nil {
		return true
	}
	return a.desk.HasBot(conversation(target, chats, targetIDs))
}

// ItemIDExcluded reports whether a specific inbox item (for example a conversationhistory.OriginInbox session's
// Ref) or any member of its merge component is visibility-excluded or linked to a blocked session/todo. Fails
// closed if the inbox store cannot be loaded.
func (a *Access) ItemIDExcluded(ctx context.Context, itemID string, visCfg *assistantwire.InboxVisibilityConfig, requireKnown ...bool) bool {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return false
	}
	if err := a.host.Ready(ctx); err != nil {
		return true
	}
	todoIDs, sessions := map[string]bool{}, map[sessionRef]bool{}
	excluded := a.related(itemID, nil, nil, visCfg, todoIDs, sessions)
	return excluded || a.componentBlocked(ctx, todoIDs, sessions, len(requireKnown) > 0 && requireKnown[0])
}
