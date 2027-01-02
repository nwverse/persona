package assistant

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/access"
	"github.com/nwverse/persona/server/internal/assistant/inboxvisibility"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// inboxAccess is the item visibility boundary over the Inbox's ledger and source directory.
func (s *Service) inboxAccess() *access.Access {
	// Access holds no state of its own; making it per call also covers a Service built as a literal before the
	// module's assembly, whose ledger and source desk inboxReady has initialized.
	return access.New(s.inbox.Book, s.inbox.sources, accessHost{s}, errInboxUnavailable)
}

// inboxVisibility is the separate boundary on model tool calls.
func (s *Service) inboxVisibility() *inboxvisibility.Component {
	return inboxvisibility.New(inboxVisibilityHost{s, s})
}

// ownerstyle is the owner's style and tone component, made on first use for a Service a test builds as a literal too.
// The inbox's target and visibility rules come from inbox/access.
func (s *Service) ownerstyle() *ownerstyle.Component {
	if c := s.ownerstyleComponent.Load(); c != nil {
		return c
	}
	s.ownerstyleComponent.CompareAndSwap(nil, assembly.NewOwnerStyle(s, s, assembly.OwnerStylePorts{
		ConversationVisibilityExcluded: func(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, ids map[string]bool, cfg *assistantwire.InboxVisibilityConfig) bool {
			return s.inboxAccess().ConversationExcluded(ctx, target, chats, ids, cfg)
		},
		InboxConfigFresh: s.inboxConfigFresh,
		Knowledge:        func() *knowledge.Component { return s.knowledge },
		Models:           s.models,
		RepositoryConfig: func() string { return s.repositoryConfig },
		VisibilityProviderAllowed: func(cfg *assistantwire.InboxVisibilityConfig, src string) bool {
			return s.inboxAccess().ProviderAllowed(cfg, src)
		},
		ToneResolver: s.tonecards().Resolve,
	}))
	return s.ownerstyleComponent.Load()
}

type inboxVisibilityHost struct {
	platform.Base
	s *Service
}

var _ inboxvisibility.Host = inboxVisibilityHost{}

func (h inboxVisibilityHost) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h inboxVisibilityHost) IsInboxModelCall(ctx context.Context, machine, session, originHint string) bool {
	return h.s.inboxAccess().IsModelCall(ctx, machine, session, originHint)
}
func (h inboxVisibilityHost) ToolPreflight(name string) bool {
	preflight, ok := h.s.ext.(interface{ InboxVisibilityPreflight(string) bool })
	return ok && preflight.InboxVisibilityPreflight(name)
}
func (h inboxVisibilityHost) ToolSource(name string) (source string, visibilityArgs, ok bool) {
	resolve, ok := h.s.ext.(interface{ InboxVisibilitySource(string) (string, bool) })
	if !ok {
		return "", false, false
	}
	source, ok = resolve.InboxVisibilitySource(name)
	return source, ok && h.s.inbox.sources.LimitsToolArgs(source), ok
}

// accessHost supplies the assistant facts the item visibility boundary reads. It holds no policy decisions.
type accessHost struct{ s *Service }

var _ access.Host = accessHost{}

func (h accessHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h accessHost) Ready(ctx context.Context) error { return h.s.inboxReady(ctx) }
func (h accessHost) ExtensionProvider(src string) bool {
	provider, ok := h.s.ext.(interface{ InboxVisibilityProvider(string) bool })
	return ok && provider.InboxVisibilityProvider(src)
}
func (h accessHost) ExtensionDisplayName(id string, lang i18n.Lang) string {
	named, ok := h.s.ext.(interface {
		ExtensionDisplayName(string, i18n.Lang) string
	})
	if !ok {
		return ""
	}
	return named.ExtensionDisplayName(id, lang)
}
func (h accessHost) SessionSpaceBlocked(ctx context.Context, hintMachine, sid string) bool {
	return h.s.sessionSpacePolicyBlocked(ctx, hintMachine, sid)
}
func (h accessHost) JustMeNow(machine, session string) bool {
	return h.s.meetingHooks().JustMeNow(machine, session)
}
func (h accessHost) CanonicalMachine(machine string) string { return h.s.canonical(machine) }
func (h accessHost) SettingsMachines(ctx context.Context) (machine, mainRoute string) {
	cfg := h.s.settings(ctx)
	return cfg.MachineID, cfg.mainRouteMachine()
}
func (h accessHost) ConversationMachine(ctx context.Context, sid, machine string) string {
	return h.s.conversationMachine(ctx, sid, machine)
}
func (h accessHost) DeviceIDs(ctx context.Context) []string {
	devices := h.s.devices(ctx)
	ids := make([]string, len(devices))
	for i, d := range devices {
		ids[i] = d.ID
	}
	return ids
}
func (h accessHost) NotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	return h.s.readNotedSpaces(ctx, ids)
}
func (h accessHost) Session(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.s.session(ctx, machine, sid)
}
func (h accessHost) TrackBlocksTaskTransfer(ctx context.Context, space string) bool {
	return h.s.trackPolicy(ctx, space).BlocksTaskTransfer()
}
func (h accessHost) TrackConfirmsOrRedacts(ctx context.Context, space string) bool {
	pol := h.s.trackPolicy(ctx, space)
	return pol.ConfirmsOutbound() || pol.Redacts()
}
func (h accessHost) Todo(ctx context.Context, id string) (book.Todo, bool, error) {
	return h.s.todo(ctx, id)
}
func (h accessHost) LastAgent(t book.Todo) book.TodoAgent { return book.LastAgent(t) }
func (h accessHost) TodoPolicyBlocked(ctx context.Context, hintMachine string, t book.Todo) bool {
	return h.s.todoPolicyBlocked(ctx, hintMachine, t)
}

func (h accessHost) OriginInbox(ctx context.Context, machine, session string) (bool, bool) {
	return h.s.origins().Inbox(ctx, machine, session)
}
func (h accessHost) OriginOf(ctx context.Context, session string) (origins.Origin, bool) {
	return h.s.origins().Of(ctx, session)
}
func (h accessHost) GuestOf(ctx context.Context, machine, session string) (bool, error) {
	_, guest, err := h.s.guestOf(ctx, machine, session)
	return guest, err
}
func (h accessHost) SameMachine(a, b string) bool { return h.s.sameMachine(a, b) }
func (h accessHost) ToolAccess(name string) (known, readOnly bool) {
	if h.s.ext == nil {
		return false, false
	}
	return h.s.ext.ToolAccess(name)
}
func (h accessHost) ConnectorTool(name string) bool {
	return h.s.ext != nil && h.s.ext.ConnectorTool(name)
}
func (h accessHost) Up(w http.ResponseWriter, r *http.Request) bool { return h.s.inboxUp(w, r) }
func (h accessHost) VisibilityTool(name string) (source, kind string, generic, known bool) {
	source, kind, generic, _, known = h.s.inboxVisibility().Tool(name)
	return source, kind, generic, known
}
