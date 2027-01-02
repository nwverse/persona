// Package knowledge is the assistant's knowledge base (docs/assistant/knowledge.md): the engine's loop and lanes, its
// routes and bus methods, the sources it archives, the posts and owner identities it keeps, and the choice of what is
// brought in. It moved out of the root package as one component (#22547): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package knowledge

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// Host is what the knowledge base takes from the rest of the assistant: platform.Base plus the narrow methods
// implemented by the root's knowledge_wire.go (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base

	SavedProfile(ctx context.Context) (SavedProfileView, bool)
	RecordingRetention() RecordingRetentionView
	OpenTodoProjects(ctx context.Context) ([]string, error)
	TaskLessonSources(ctx context.Context, todoIDs []string) (enabled bool, titles map[string]string)
	HistoryNotice(ctx context.Context, title, body string)
	OutageNotice(ctx context.Context, id, title, body string) error
}

// SavedProfileView holds the saved settings knowledge reads when a stale value is unsafe (time zone and aliases).
type SavedProfileView struct {
	zone         *time.Location
	ownerAliases []string
}

func NewSavedProfileView(zone *time.Location, ownerAliases []string) SavedProfileView {
	return SavedProfileView{zone: zone, ownerAliases: ownerAliases}
}

// RecordingRetentionView holds the last-good recording retention days (text, audio, minutes; 0 keeps forever).
type RecordingRetentionView struct {
	textDays    int
	audioDays   int
	minutesDays int
}

func NewRecordingRetentionView(textDays, audioDays, minutesDays int) RecordingRetentionView {
	return RecordingRetentionView{textDays: textDays, audioDays: audioDays, minutesDays: minutesDays}
}

// EventPublisher publishes typed kb events (EventKBChanged, EventKBForgotten) to the hub.
type EventPublisher interface {
	KBEvent(event string, params any) error
}

// DocGrant decides whether a sensitive document is hidden from an extension (nil hides every sensitive document).
type DocGrant interface {
	Hides(sensitive bool, category string) bool
}

// PurposeModeler resolves the AI client configured for a purpose id (satisfied by *models.Component).
type PurposeModeler interface {
	PurposeModel(id string) *ai.Client
}

// ChatInboxLookup reads the Inbox items belonging to one knowledge-base chat (satisfied by *kbchat.Chats).
type ChatInboxLookup interface {
	OfChat(ctx context.Context, c *kb.Chat) []ChatInboxItem
}

// EveningClocker reads the evening routine's time of day (satisfied by *schedule.Component).
type EveningClocker interface {
	EveningClock(ctx context.Context) (int, int)
}

// Options configures the knowledge base and its direct collaborators wired at construction.
type Options struct {
	// RetryWrites processes a bounded batch of private, unclassified writes.
	RetryWrites             func(context.Context, *kb.Engine)
	Dir                     string                                         // data directory (~/.persona/data); "": none
	KeyDir                  string                                         // handles.key directory; "": none kept
	ModuleSwitch            moduleswitch.Set                               // modules row fixed at startup
	HandleFallback          func(pattern string, fn http.HandlerFunc)      // path-only HTTP fallbacks; nil skips
	Connected               func() bool                                    // hub connectivity probe; nil defaults to true
	EventPublisher          func() EventPublisher                          // typed kb event publisher; nil disables
	RecordingRuntime        func() *meetingbook.RecordingRuntime           // recording runtime collaborator; nil means absent
	ResidentSpace           ResidentSpaceHost                              // track-owned recordings in phone-sync routes
	RecordingNowConnections func(context.Context) (map[string]bool, error) // active audio sockets for ?now=1
	BroadcastEvent          func(context.Context, any)                     // settings-change broadcast; nil skips
	Models                  func() PurposeModeler                          // purpose-model resolver (*models.Component); nil returns nil
	InboxChats              func() ChatInboxLookup                         // chat inbox lookup (*kbchat.Chats); nil returns nil
	EveningClockProvider    func() EveningClocker                          // evening routine clock (*schedule.Component); nil returns (-1, -1)
	TranscriptionReady      func() bool                                    // cached hub meeting transcription readiness; nil fails closed (false)
	ExtensionGrant          func(context.Context, string) DocGrant         // extension sensitive-doc grant; nil fails closed (hides all sensitive docs)
}

// Component is the assistant's knowledge base: its engine, loop, routes and bus methods, with the state that was the
// Service's (kb, kbDisk and the history import's layer).
type Component struct {
	retryWrites func(context.Context, *kb.Engine)
	host        Host
	// kernel is what the assistant's kernel registered this component through (module.go): its routes go through
	// it, and their handlers read Full and BodyError from it. nil until Module.Register runs.
	kernel *seam.Kernel
	kb     kbState
	// kbPressure decides when background scans and heavy lanes yield to the foreground (kb_backpressure.go).
	kbPressure kbPressureGate
	kbDisk     kbDiskUse
	kbCounts   kbCountsSnapshot
	// searchBudget bounds one HTTP/RPC search; zero uses kb.ForegroundSearchBudget. Tests may shorten it to exercise
	// the interrupted-zero response without waiting for a real deadline.
	searchBudget   time.Duration
	extReads       kbExtReadCache
	outage         kbOutage
	controls       knowledgeuihost.Controls
	dispatch       knowledgeuihost.Dispatch
	historyHost    func(context.Context) (context.Context, context.CancelFunc, knowledgeuihost.Installation, error)
	memoryRetainer MemoryRetainer
	workspaces     WorkspaceProvider

	moduleSwitch     moduleswitch.Set
	handleFallbackFn func(pattern string, fn http.HandlerFunc)
	connectedFn      func() bool
	eventPublisherFn func() EventPublisher
	recordingRuntime func() *meetingbook.RecordingRuntime
	modelsFn         func() PurposeModeler
	inboxChatsFn     func() ChatInboxLookup
	eveningClockFn   func() EveningClocker
	transcriptionRdy func() bool
	extensionGrantFn func(context.Context, string) DocGrant
	// daySentHook, topicsOnHook and ownerLangHook are package-internal test overrides; nil in production.
	daySentHook   func(context.Context, *kb.Engine, assistantwire.KBDayParams) (assistantwire.KBDayResult, error)
	topicsOnHook  func() bool
	ownerLangHook func() i18n.Lang

	// recordingResidentMu guards the old writer's ?now=1 handler and per-id first-upload gates used by the resident
	// phone-sync endpoints (recording_routes_c5c2.go).
	recordingResidentMu     sync.RWMutex
	recordingLegacy         map[string]http.HandlerFunc
	recordingUploadGates    map[string]*recordingUploadGate
	residentSpace           ResidentSpaceHost
	recordingNowConnections func(context.Context) (map[string]bool, error)
	broadcastEvent          func(context.Context, any)
	// heavyDisk is the data directory's heavy-disk lock shared with host tools (kb_heavy_disk.go).
	heavyDisk      kbHeavyDisk
	archiveControl archiveControl
}

// searchContext applies the interactive KB read budget while preserving the caller's cancellation and deadline.
func (c *Component) searchContext(parent context.Context) context.Context {
	budget := c.searchBudget
	if budget <= 0 {
		budget = kb.ForegroundSearchBudget
	}
	return kb.WithSearchBudget(parent, budget)
}

// New is the knowledge base kept as o says (Dir "": none) on h; it opens when it is first needed (Get).
func New(h Host, o Options) *Component {
	c := &Component{host: h, retryWrites: o.RetryWrites}
	c.kbPressure.sample = c.readKBResources
	c.kb.kick = make(chan struct{}, 1)
	c.kb.wake = make(chan struct{}, 1)
	c.archiveControl.resume = make(chan struct{}, 1)
	c.kb.chatCompression.writer = &chatCompressionWriter{builtin: true}
	c.kbHistoryInit()
	c.kb.dir, c.kb.keyDir = o.Dir, o.KeyDir
	c.moduleSwitch = o.ModuleSwitch
	c.handleFallbackFn = o.HandleFallback
	c.connectedFn = o.Connected
	c.eventPublisherFn = o.EventPublisher
	c.recordingRuntime = o.RecordingRuntime
	c.residentSpace = o.ResidentSpace
	c.recordingNowConnections = o.RecordingNowConnections
	c.broadcastEvent = o.BroadcastEvent
	c.modelsFn = o.Models
	c.inboxChatsFn = o.InboxChats
	c.eveningClockFn = o.EveningClockProvider
	c.transcriptionRdy = o.TranscriptionReady
	c.extensionGrantFn = o.ExtensionGrant
	return c
}

func (c *Component) extensionGrant(ctx context.Context, ext string) DocGrant {
	if c.extensionGrantFn == nil {
		return nil
	}
	return c.extensionGrantFn(ctx, ext)
}

func (c *Component) eveningClock() (int, int) {
	if c.eveningClockFn == nil {
		return -1, -1
	}
	src := c.eveningClockFn()
	if src == nil {
		return -1, -1
	}
	parent := context.Background()
	if c.host != nil {
		if runCtx := c.host.RunCtx(); runCtx != nil {
			parent = runCtx
		}
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	return src.EveningClock(ctx)
}

func (c *Component) transcriptionReadyCached() bool {
	return c.transcriptionRdy != nil && c.transcriptionRdy()
}
