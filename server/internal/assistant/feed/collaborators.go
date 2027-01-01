package feed

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

type collaborators struct {
	visibility       ExtensionVisibility
	logicalHistoryOf func() *logicalhistory.Component
	scheduleOf       func() *schedule.Component
	memory           *Memory
	plans            *records.Plans
	managerIDOf      func() string
	cardDoneAt       CardDoneAt
}

// testHooks are package-internal test overrides; nil in production.
type testHooks struct {
	assistantRow    func(c proto.Session) (bool, bool)
	logicalRowSpace func(ctx context.Context, row proto.Session) (string, bool, bool)
	archivedFeed    func(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem
	keptFeed        func(conversation string, w Window) ([]assistantwire.FeedItem, map[string]bool)
	routineSessions func(ctx context.Context) (map[string]string, bool)
}

// Option configures direct subpackage collaborators and runtime readers on a Component.
type Option func(*Component)

// WithCollaborators wires independent subpackage collaborators and runtime readers onto Component at
// construction time without routing them through Host:
//   - visibility: read-only extension visibility guard (nil fails closed for space, conversation, and to-do checks).
//   - logicalHistoryOf: *logicalhistory.Component for offline logical-row detection, space resolution,
//     and historical-branch feed filtering (nil fails closed on visibility/space checks).
//   - scheduleOf: *schedule.Component for routine-to-conversation lookup (nil fails closed).
//   - memory and plans: the storeless feed.Memory and *records.Plans backing in-memory feed window reads.
//   - managerIDOf: dynamic reader of the assistant manager's id (empty string when unset).
//   - cardDoneAt: read-only inbox completion lookup for projecting send/filing timestamps onto message cards.
func WithCollaborators(
	visibility ExtensionVisibility,
	logicalHistoryOf func() *logicalhistory.Component,
	scheduleOf func() *schedule.Component,
	memory *Memory,
	plans *records.Plans,
	managerIDOf func() string,
	cardDoneAt CardDoneAt,
) Option {
	return func(c *Component) {
		c.deps = collaborators{
			visibility:       visibility,
			logicalHistoryOf: logicalHistoryOf,
			scheduleOf:       scheduleOf,
			memory:           memory,
			plans:            plans,
			managerIDOf:      managerIDOf,
			cardDoneAt:       cardDoneAt,
		}
	}
}

func (s *Component) logicalHistory() *logicalhistory.Component {
	if s.deps.logicalHistoryOf == nil {
		return nil
	}
	return s.deps.logicalHistoryOf()
}

func (s *Component) schedule() *schedule.Component {
	if s.deps.scheduleOf == nil {
		return nil
	}
	return s.deps.scheduleOf()
}

func (s *Component) managerID() string {
	if s.deps.managerIDOf == nil {
		return ""
	}
	return s.deps.managerIDOf()
}

// isAssistantRow reports whether c is one of this manager's assistant conversations (or a meeting room).
func (s *Component) isAssistantRow(c proto.Session) bool {
	return !c.IsAgentIntroduced() && (c.Assistant || c.PaneID == "" && c.Cwd != "" && (identity.IsAssistantDirOf(c.Cwd, s.managerID()) || sessionauth.IsMeetingRoomCwd(c.Cwd) || c.Origin == sessionauth.OriginMeeting))
}

// assistantRow reports whether c is one of this manager's assistant conversations and whether it is an
// offline logical placeholder with no physical directory or space. When logicalHistory is unwired, it
// fails closed by treating rows as non-assistant / offline so an extension cannot pass the early allow
// shortcut in HiddenFromExtension.
func (s *Component) assistantRow(c proto.Session) (assistant, offline bool) {
	if s.hooks.assistantRow != nil {
		return s.hooks.assistantRow(c)
	}
	if !s.isAssistantRow(c) {
		return false, false
	}
	lh := s.logicalHistory()
	if lh == nil {
		return false, true
	}
	return true, lh.IsLogicalOfflineRow(c)
}

// logicalRowSpace resolves the space of an offline logical placeholder row. When logicalHistory is unwired,
// it fails closed (known=false, offline=true) so callers never assume an empty Cwd/Space belongs to the
// default space.
func (s *Component) logicalRowSpace(ctx context.Context, row proto.Session) (space string, known, offline bool) {
	if s.hooks.logicalRowSpace != nil {
		return s.hooks.logicalRowSpace(ctx, row)
	}
	lh := s.logicalHistory()
	if lh == nil {
		return "", false, true
	}
	if !lh.IsLogicalOfflineRow(row) {
		return "", false, false
	}
	sp, ok := lh.LogicalRowSpace(ctx, row)
	return sp, ok, true
}

// archivedFeed drops cards attributed to committed historical branches of conversation.
func (s *Component) archivedFeed(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem {
	if s.hooks.archivedFeed != nil {
		return s.hooks.archivedFeed(ctx, conversation, items)
	}
	lh := s.logicalHistory()
	if lh == nil {
		return items
	}
	return lh.FilterArchivedFeed(ctx, conversation, items)
}

// keptFeed reads the storeless in-memory feed window directly from memory and plans.
func (s *Component) keptFeed(conversation string, w Window) ([]assistantwire.FeedItem, map[string]bool) {
	if s.hooks.keptFeed != nil {
		return s.hooks.keptFeed(conversation, w)
	}
	if s.deps.memory == nil || s.deps.plans == nil {
		return nil, nil
	}
	return s.deps.memory.Window(s.deps.plans, conversation, w)
}

// cardDoneAt projects the Inbox's send or filing timestamps onto message cards.
func (s *Component) cardDoneAt(ctx context.Context, ids []string, sentOnly bool) map[string]time.Time {
	if s.deps.cardDoneAt == nil {
		return map[string]time.Time{}
	}
	return s.deps.cardDoneAt(ctx, ids, sentOnly)
}

// routineSessions reads each routine's conversation ID from the wired schedule collaborator.
// When schedule is unwired or unavailable it returns ok=false (fail closed).
func (s *Component) routineSessions(ctx context.Context) (map[string]string, bool) {
	if s.hooks.routineSessions != nil {
		return s.hooks.routineSessions(ctx)
	}
	scComp := s.schedule()
	if scComp == nil {
		return map[string]string{}, false
	}
	sc, err := scComp.LockedSchedule(ctx)
	if err != nil {
		return map[string]string{}, false
	}
	sessions := make(map[string]string, len(sc.Tasks))
	for _, t := range sc.Tasks {
		sessions[t.ID] = t.SessionID
	}
	sc.Mu.Unlock()
	return sessions, true
}

// extensionHides checks whether the extension reading in ctx is barred from seeing space.
// Fails closed (true) when visibility is nil.
func (s *Component) extensionHides(ctx context.Context, space string) bool {
	if s.deps.visibility == nil {
		return true
	}
	return s.deps.visibility.ExtensionHides(ctx, space)
}

// extensionHidesConversation checks whether the extension reading in ctx is barred from seeing c.
// Fails closed (true) when visibility is nil.
func (s *Component) extensionHidesConversation(ctx context.Context, c proto.Session) bool {
	if s.deps.visibility == nil {
		return true
	}
	return s.deps.visibility.ExtensionHidesConversation(ctx, c)
}

// todosHidden checks which of ids are hidden from the extension reading in ctx.
// Fails closed (empty map => unjudged => hidden) when visibility is nil.
func (s *Component) todosHidden(ctx context.Context, ids []string) map[string]bool {
	if s.deps.visibility == nil {
		return map[string]bool{}
	}
	return s.deps.visibility.TodosHidden(ctx, ids)
}
