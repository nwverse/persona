package feed

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type collaborators struct {
	visibility       ExtensionVisibility
	logicalHistoryOf func() *logicalhistory.Component
	scheduleOf       func() *schedule.Component
	todoBookOf       func() *todobook.Book
	devicesOf        func() ports.Devices
	memory           *Memory
	plans            *records.Plans
	isAssistantRow   func(proto.Session) bool
	cardDoneAt       CardDoneAt
	machineAllowed   func(context.Context, string, string) bool
	interactionStore func() InteractionStore
	outgoingCard     func(proto.Interaction) proto.Interaction
}

// testHooks are package-internal test overrides; nil in production.
type testHooks struct {
	assistantRow     func(c proto.Session) (bool, bool)
	logicalRowSpace  func(ctx context.Context, row proto.Session) (string, bool, bool)
	archivedFeed     func(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem
	keptFeed         func(conversation string, w Window) ([]assistantwire.FeedItem, map[string]bool)
	routineSessions  func(ctx context.Context) (map[string]string, bool)
	sessionTodos     func(want map[[2]string]bool) map[[2]string][]string
	todo             func(id string) (kept, open bool)
	interactionStore func(machine string) (InteractionStore, string)
}

// Option configures direct subpackage collaborators and runtime readers on a Component.
type Option func(*Component)

// WithCollaborators wires independent subpackage collaborators and runtime readers onto Component at
// construction time without routing them through Host:
//   - visibility: read-only extension visibility guard (nil fails closed for space, conversation, and to-do checks).
//   - logicalHistoryOf: *logicalhistory.Component for offline logical-row detection, space resolution,
//     and historical-branch feed filtering (nil fails closed on visibility, space, and archived-feed checks).
//   - scheduleOf: *schedule.Component for routine-to-conversation lookup (nil fails closed).
//   - todoBookOf: *todobook.Book for session-to-todo and kept/open to-do lookups (nil fails closed).
//   - devicesOf: ports.Devices for canonical fleet machine ID lookup on interaction history reads.
//   - memory and plans: the storeless feed.Memory and *records.Plans backing in-memory feed window reads.
//   - isAssistantRow: root predicate deciding whether a session row is one of this manager's assistant
//     conversations or a meeting room (nil fails closed as false).
//   - cardDoneAt: read-only inbox completion lookup for projecting send/filing timestamps onto message cards.
//   - machineAllowed: space-machine authorization predicate for the early assistant-row shortcut (nil fails closed as false).
//   - interactionStoreOf: guarded InteractionStore reader (nil or returning nil disables history reads;
//     in production this is Service.fleetStore).
//   - outgoingCard: blocked-bot card redactor applied to pending / EndedByInOrca interaction history rows
//     (nil fails closed by returning no history store).
func WithCollaborators(
	visibility ExtensionVisibility,
	logicalHistoryOf func() *logicalhistory.Component,
	scheduleOf func() *schedule.Component,
	todoBookOf func() *todobook.Book,
	devicesOf func() ports.Devices,
	memory *Memory,
	plans *records.Plans,
	isAssistantRow func(proto.Session) bool,
	cardDoneAt CardDoneAt,
	machineAllowed func(context.Context, string, string) bool,
	interactionStoreOf func() InteractionStore,
	outgoingCard func(proto.Interaction) proto.Interaction,
) Option {
	return func(c *Component) {
		c.deps = collaborators{
			visibility:       visibility,
			logicalHistoryOf: logicalHistoryOf,
			scheduleOf:       scheduleOf,
			todoBookOf:       todoBookOf,
			devicesOf:        devicesOf,
			memory:           memory,
			plans:            plans,
			isAssistantRow:   isAssistantRow,
			cardDoneAt:       cardDoneAt,
			machineAllowed:   machineAllowed,
			interactionStore: interactionStoreOf,
			outgoingCard:     outgoingCard,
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

func (s *Component) todoBook() *todobook.Book {
	if s.deps.todoBookOf == nil {
		return nil
	}
	return s.deps.todoBookOf()
}

func (s *Component) devices() ports.Devices {
	if s.deps.devicesOf == nil {
		return nil
	}
	return s.deps.devicesOf()
}

// sessionTodos maps requested agent sessions to the to-dos linked to them in todobook.
// Fails closed (nil map, ok=false) when todobook is unwired or returns nil.
func (s *Component) sessionTodos(want map[[2]string]bool) (map[[2]string][]string, bool) {
	if s.hooks.sessionTodos != nil {
		return s.hooks.sessionTodos(want), true
	}
	b := s.todoBook()
	if b == nil {
		return nil, false
	}
	return b.FeedSessionTodos(want), true
}

// todo reports whether to-do id is kept in todobook and whether it is still open (DoneAt == nil).
// Fails closed (false, false) when todobook is unwired or returns nil.
func (s *Component) todo(id string) (kept, open bool) {
	if s.hooks.todo != nil {
		return s.hooks.todo(id)
	}
	b := s.todoBook()
	if b == nil {
		return false, false
	}
	t, kept := b.Now(id)
	return kept, kept && t.DoneAt == nil
}

// machineAllowed reports whether the settings allow machine for conversation id's space.
// Fails closed (false) when unwired.
func (s *Component) machineAllowed(ctx context.Context, machine, id string) bool {
	if s.deps.machineAllowed == nil {
		return false
	}
	return s.deps.machineAllowed(ctx, machine, id)
}

// interactionStore returns the outgoing-redacted InteractionStore and the fleet-canonical machine ID.
// Returns (nil, machine) when interactionStoreOf or outgoingCard is unwired or returns nil (fail closed
// so blocked-bot card words cannot leak unredacted).
func (s *Component) interactionStore(machine string) (InteractionStore, string) {
	if s.hooks.interactionStore != nil {
		return s.hooks.interactionStore(machine)
	}
	if s.deps.interactionStore == nil || s.deps.outgoingCard == nil {
		return nil, machine
	}
	st := s.deps.interactionStore()
	if st == nil {
		return nil, machine
	}
	if devs := s.devices(); devs != nil && machine != "" {
		if d, found := devs.Summary(machine); found {
			machine = d.ID
		}
	}
	return WithoutWords(st, s.deps.outgoingCard), machine
}

// isAssistantRow reports whether c is one of this manager's assistant conversations (or a meeting room).
// Fails closed (false) when unwired.
func (s *Component) isAssistantRow(c proto.Session) bool {
	if s.deps.isAssistantRow == nil {
		return false
	}
	return s.deps.isAssistantRow(c)
}

// assistantRow reports whether c is one of this manager's assistant conversations and whether it is an
// offline logical placeholder with no physical directory or space. When isAssistantRow or logicalHistory
// is unwired, it fails closed (assistant=false) so an extension cannot pass the early allow shortcut in
// HiddenFromExtension.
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
// Fails closed (returns nil) when logicalHistory is unwired so historical-branch cards cannot leak.
func (s *Component) archivedFeed(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem {
	if s.hooks.archivedFeed != nil {
		return s.hooks.archivedFeed(ctx, conversation, items)
	}
	lh := s.logicalHistory()
	if lh == nil {
		return nil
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
