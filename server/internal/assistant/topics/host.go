// Package topics is a conversation's topic board (docs/assistant/assistant.md "Conversation topics"): the model's
// organization of what a conversation is about after its settled turns, the owner's own topics and corrections, the
// proof that a topic was handed off, the board's routes and change events, the topics' section of <persona-context>
// and their compaction recovery entry, and the topic summaries of the conversation list. It moved out of the
// assistant root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the
// rest of the assistant only through its Host, and the root reaches it only through its exported methods. What it
// reads of the to-do and direction state stays in the root beside that state (the conversation_topics_todo_*.go
// files), and so do the root's integration tests of the topics.
//
// Automatic organization is the only scheduling this component derives from conversation events. Its setting gates
// every automatic pass and retry: while off, no automatic job starts and no automatic organization write is
// committed. Board reads, list summaries and filters, owner edits and an explicit refresh stay available, and
// restarting the component leaves the stored board's read projections unchanged.
//
//persona:layer application
package topics

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/memorybridge"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the topics take from the rest of the assistant: the platform's base and routes, and what they ask of
// the root Service (docs/server/architecture.md "The assistant root package"). Direct subpackage collaborators
// (logicalhistory, models, meetingbook) and read-only policy/projection readers are wired at construction via
// BridgeOption helpers.
type Host interface {
	platform.Base
	platform.Routes

	// Settings returns the conversation topics switches (auto-organization and context injection).
	Settings(ctx context.Context) TopicSettings
	// ConversationEvent tells the apps that watch conversation what changed in it (Service.conversationEvent).
	ConversationEvent(ctx context.Context, conversation string, ev any)
	// HistoryEligible says whether durable history keeps machine's conversation sid (Service.historyEligible).
	HistoryEligible(ctx context.Context, machine string, sid string) bool
	// HistorySession is machine's session sid as it lists it; false when it lists none (Service.historySession).
	HistorySession(ctx context.Context, machine string, sid string) (proto.Session, bool)
	// NoteSpace notes the space machine's conversation id runs in, from its listed row or as the main
	// conversation's; false when it is neither (Service.conversationTopicNoteSpace).
	NoteSpace(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool
	// SpaceConversationOnMachine is conversation id on machine, within the space in names
	// (Service.spaceConversationOnMachine).
	SpaceConversationOnMachine(ctx context.Context, machine string, id string, in *string) (proto.Session, error)
}

// LogicalStore is the logical conversation store the topics' history reads take.
type LogicalStore = ports.LogicalConversationStore

// Component is the topics on a Host, with the state the Service held before the move: the change events waiting to
// be told, the organization's workers, and the model a test may supply.
type Component struct {
	host            Host
	bridge          *memorybridge.Service
	spaceDomain     func(context.Context, string) string
	memoryCaller    func(context.Context, string, string) (string, []string)
	outward         func(context.Context, string, string) bool
	logicalOf       func() *logicalhistory.Component
	modelsOf        func() *models.Component
	guestsOf        func() *meetingbook.Port
	assistantID     func() string
	defaultLauncher func(context.Context) string
	todoOpenFn      func(context.Context, string) bool
	todoJourneyFn   func(context.Context, string) (topicprogress.JourneyInput, error)
	todoViewsFn     func(context.Context, []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection
	requestMachFn   func(context.Context, string) string
	persistentFn    func(context.Context, string, string) bool
	recoverySpaceFn func(context.Context, assistantwire.ContextParams) (string, bool)
	backgroundFn    func(context.Context, string) bool
	feedbackSem     chan struct{}
	// feedbackWG joins the bounded asynchronous topic-close writes in tests;
	// production never waits on it from a request path.
	feedbackWG sync.WaitGroup

	// conversationTopicEvents are the boards' change events, coalesced per conversation (conversation_topics_routes.go).
	conversationTopicEvents conversationTopicNotifications
	// conversationTopicJSON is the topics' model; nil: the configured knowledge model (conversation_topics_worker.go).
	conversationTopicJSON JSONModel
	// conversationTopicWorkers are the organization's jobs, follow-ups and backoffs (conversation_topics_worker.go).
	conversationTopicWorkers ConversationTopicWorkerBook

	// Package-internal test overrides; nil in production.
	logicalSpaceHook  func(context.Context, *db.LogicalConversation) (string, bool)
	logicalPageHook   func(context.Context, LogicalStore, *db.LogicalConversation, durablehistory.Params) (durablehistory.Page, error)
	logicalItemHook   func(context.Context, *db.LogicalConversation, string, durablehistory.Params) (json.RawMessage, error)
	physicalAliasHook func(string) []string
	linkHook          func(string, string) string
	knowledgeHook     func() JSONModel
}

// New is the topics on h, with no job running and no change waiting to be told, as the Service's fields were.
func New(h Host, opts ...BridgeOption) *Component {
	cfg := bridgeConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &Component{
		host:            h,
		bridge:          newMemoryBridge(h, cfg),
		spaceDomain:     cfg.spaceDomain,
		memoryCaller:    cfg.memoryCaller,
		outward:         cfg.outwardReader,
		logicalOf:       cfg.logicalOf,
		modelsOf:        cfg.modelsOf,
		guestsOf:        cfg.guestsOf,
		assistantID:     cfg.assistantID,
		defaultLauncher: cfg.defaultLauncher,
		todoOpenFn:      cfg.todoOpen,
		todoJourneyFn:   cfg.todoJourney,
		todoViewsFn:     cfg.todoViews,
		requestMachFn:   cfg.requestMachine,
		persistentFn:    cfg.persistent,
		recoverySpaceFn: cfg.recoverySpace,
		backgroundFn:    cfg.backgroundSession,
		feedbackSem:     make(chan struct{}, feedbackConcurrentMost),
	}
}

// WithCollaborators wires direct subpackage collaborators (logicalhistory, models, meetingbook, and assistant id)
// onto Component at construction without routing their methods through Host.
func WithCollaborators(
	logical func() *logicalhistory.Component,
	modelsOf func() *models.Component,
	guests func() *meetingbook.Port,
	assistantID func() string,
) BridgeOption {
	return func(cfg *bridgeConfig) {
		cfg.logicalOf, cfg.modelsOf, cfg.guestsOf, cfg.assistantID = logical, modelsOf, guests, assistantID
	}
}

// WithDefaultLauncher supplies the configured default launcher name used when adopting a session without an observed
// engine identity. Omitting it falls back to an empty launcher (Claude Code default).
func WithDefaultLauncher(defaultLauncher func(context.Context) string) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.defaultLauncher = defaultLauncher }
}

// WithTodoProjections wires read-only to-do projection readers (open check, canonical journey input, and board views)
// onto Component at construction. Omitted or nil readers fail closed.
func WithTodoProjections(
	open func(context.Context, string) bool,
	journey func(context.Context, string) (topicprogress.JourneyInput, error),
	views func(context.Context, []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection,
) BridgeOption {
	return func(cfg *bridgeConfig) {
		cfg.todoOpen, cfg.todoJourney, cfg.todoViews = open, journey, views
	}
}

// WithBoardPolicy wires read-only board routing and persistence readers (request machine and whether a board outlives
// its conversation) onto Component at construction. Omitted or nil readers fail closed (empty machine, non-persistent).
func WithBoardPolicy(
	requestMachine func(context.Context, string) string,
	persistent func(context.Context, string, string) bool,
) BridgeOption {
	return func(cfg *bridgeConfig) {
		cfg.requestMachine, cfg.persistent = requestMachine, persistent
	}
}

// WithRecoverySpace wires the compaction-recovery space resolver onto Component at construction.
// Omitting it or passing nil fails closed ("", false) so recovery entries are never injected into an unknown space.
func WithRecoverySpace(recoverySpace func(context.Context, assistantwire.ContextParams) (string, bool)) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.recoverySpace = recoverySpace }
}

// WithBackgroundSession wires the background-conversation predicate onto Component at construction.
// Omitting it or passing nil fails closed: memory-bridge forwarding/briefing treats the session as background (denied),
// while recovery hooks do not suppress solely on background status (still gated by RecoverySpace).
func WithBackgroundSession(isBackground func(context.Context, string) bool) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.backgroundSession = isBackground }
}
