// Package schedule is the assistant's scheduler (docs/assistant/assistant.md "Scheduled tasks"): the tasks, routines
// and follow-ups and their runs, the delayed waits that outlive a restart, a task's execution, delivery, grant and
// consent, quiet runs, streaks and failure notices, the run_if checks, the wake-ons and the linked to-do's assessment.
// It moved out of the root package as one component (#23799): it reaches the rest of the assistant only through its
// Host and feature collaborators, and the root reaches it only through its exported methods.
//
//persona:layer application
package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	titlebook "github.com/nwverse/persona/server/internal/assistant/conversation/titles"
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errModelsUnavailable         = errors.New("schedule: models collaborator unavailable")
	errWorkoutUnavailable        = errors.New("schedule: workout collaborator unavailable")
	errSpacePrivacyUnavailable   = errors.New("schedule: space privacy collaborator unavailable")
	errSpaceWorkspaceUnavailable = errors.New("schedule: space workspace collaborator unavailable")
	errQuietArchiveUnavailable   = errors.New("schedule: quiet archive collaborator unavailable")
	errAssistantMachineMissing   = errors.New("assistant machine is not configured")
)

// Host is what the schedule takes from the rest of the assistant: the platform's base, and what it asks of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). The root's schedule_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request

	// Ask is Service.ask (1 uses).
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	// NodeCall calls machine's node directly when a device layer is present, else falls back to Call.
	NodeCall(ctx context.Context, machine string, method string, params any, out any) error
	// SendModel is Service.sendModel (1 uses).
	SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error
	// StartTaskConversation is Service.startTaskConversation (1 uses).
	StartTaskConversation(ctx context.Context, t Task, text string, ex TaskExecution, newSessionID string) (proto.Session, error)
}

// ConversationWaits are the facts and operations of the conversation/relay/dispatch owners that decide whether a
// run waits or was refused for same-round overlap.
type ConversationWaits interface {
	// DirectionClearInProgress is the logical-switch owner's fact that the conversation's context is being cleared.
	DirectionClearInProgress(ctx context.Context, machine, session string) bool
	// RefusalStops is the relay owner's operation: the latest turn is a safety refusal; it also marks the refusal told.
	RefusalStops(ctx context.Context, machine, session string) bool
	// DispatchOverlapTodo classifies a task-plan refusal as a same-schedule round overlap, returning the covering todo.
	DispatchOverlapTodo(err error) (todoID string, ok bool)
}

// DirectionSource is the direction owner's leadership fact and unassigned-todo list.
type DirectionSource interface {
	IsDirectionLeader(ctx context.Context, sessionID string) bool
	UnassignedDirectionTodos(ctx context.Context, lead string) string
}

// MachineFallback is the machine owner's fallback policy and physical link state.
type MachineFallback interface {
	MachineFallbackConfig(ctx context.Context) (machines []string, threshold time.Duration)
	MachinePhysicallyOffline(ctx context.Context, machine string) bool
	MachinePhysicallyOnline(ctx context.Context, machine string) bool
	MachineOfflineSince(machine string) (time.Time, bool)
}

// ReadyGate is the readiness owner's assessment and the schedule-run waiting mark, plus the main-conversation facts
// the recovery notice needs. The readiness record and its stored JSON shape stay with readiness.
type ReadyGate interface {
	ReadinessAssess(ctx context.Context, probe bool, wait time.Duration) readiness.Readiness
	// RoutinesWaiting sets (on) or clears (off) the scheduled-routines-waiting mark; changed is true when it changed.
	RoutinesWaiting(ctx context.Context, on bool) (changed bool)
	MainConversationID(ctx context.Context) string
	SpaceRedacts(ctx context.Context, space string) bool
	AppendFeedNotice(ctx context.Context, conversation, text string) error
}

// TodoBook is the to-do seam while the root still owns the row/ledger (task/book is not yet the book owner). The
// schedule owns evidence, open-state, supervision-permission and escalation rules; these are the named operations over
// the root book. They switch to book.Book when that owner lands.
type TodoBook interface {
	EnsureScheduledTodos(ctx context.Context) error
	ScheduledTodo(id string) (ScheduledTodo, bool)
	CanSuperviseScheduledTodo(ctx context.Context, machine, self, id string) bool
	ScheduledTodoAgent(id string) (machine, session string)
	SignalScheduledCheck(todoID, report, key, detail string, at time.Time, minutes int64, machine, session string)
	BackfillScheduledReview(ctx context.Context, todoID string, at time.Time, note, verdict string) error
	RaiseScheduledDecision(ctx context.Context, supervisor string, args json.RawMessage) error
	SavedPermissionPolicy(ctx context.Context) string
	ResolveScheduledTodoSupervisor(ctx context.Context, id string) string
	TaskOrigins(ctx context.Context) (map[string]TaskOrigin, bool)
	ScheduledAskAfterOverride() time.Duration
}

// CardWaits is what the owner of the cards and of the published session states tells of a wait, each answer from one
// moment.
type CardWaits interface {
	// WaitFacts are the ids of the cards session waits on, in any order, and the state published for it on machine with
	// when it was entered; published is false when none was.
	WaitFacts(machine, session string) (cards []string, state string, at time.Time, published bool)
	// ManagerCardsOf counts cards on that exact machine. Only manager notices
	// and the manager's verified nonblocking asks can leave the turn free.
	ManagerCardsOf(machine, session string) (n int, only bool)
}

// OwnQuestions is the owner of the questions conversations raise through the manager's own tools.
type OwnQuestions interface {
	// OwnQuestionOut reports an outstanding blocking question, including one not yet published.
	OwnQuestionOut(machine, session string) bool
}

type PageRoutines interface {
	WritablePage(ctx context.Context, machine, session, id string, create bool) (RoutinePage, error)
	Refresh(ctx context.Context, id string)
	StatusChanged(id string)
	CleanOrphans(ctx context.Context)
	Unbound(ctx context.Context, routineID string)
	IsSession(ctx context.Context, session string) bool
	PrepareRun(ctx context.Context, task Task) (string, error)
}

type RoutinePush func(ctx context.Context, source string, notice assistantwire.Notification, taskID, title, runID string, status assistantwire.NotificationRunStatus, space string, spaceKnown bool) error

// Component is the assistant's scheduler, with the state that was the Service's.
type Component struct {
	host              Host
	conversationWaits ConversationWaits
	direction         DirectionSource
	machineFallback   MachineFallback
	readyGate         ReadyGate
	todoBook          TodoBook
	briefing          Briefing
	pages             PageRoutines
	pushRoutine       RoutinePush
	cards             CardWaits
	questions         OwnQuestions
	sourceChecks      questionChecks
	fleetLocal        func() bool // this manager publishes the session states itself, so it can read one before that

	// Direct collaborators owned by independent subpackages (not wrapped behind scheduleHost).
	doneAlerts    *donealert.Book
	originDevices *connector.OriginDevices
	fanoutWoken   *keptwatch.Woken
	titles        *titlebook.Book
	originsOf     func() *origins.Book
	relaysOf      func() *relay.Ledger
	humanSent     *sharedelegation.HumanSends
	guests        *meetingbook.Port
	writerLease   *writerlease.Watch
	inventory     func() tooltelemetry.Inventory
	storeFn       *atomic.Pointer[func() platform.Store]
	stopping      *atomic.Bool
	skillOwnerID  string
	modelsOf      func() *models.Component

	// Explicit one-way / read-only callbacks wired via construction options (not wrapped behind Host).
	isInboxModelCallFn         func(ctx context.Context, machine, session, originHint string) bool
	managerOriginDecisionFn    func(ctx context.Context, machine, session, startOrigin string, newConversation bool) (string, bool)
	isInternalScheduleCallerFn func(ctx context.Context, machine, session string) bool
	keepWorkoutReceiptFn       func(ctx context.Context, t Task) error
	prepareWorkoutRunFn        func(ctx context.Context, t Task) (Task, WorkoutRouting, error)
	taskKnowledgeFn            func(ctx context.Context) (string, bool)
	activeExternalWatchWakeFn  func(machine, session string, now time.Time) (assistantwire.ExternalWatchID, bool)
	isInboxAgentFn             func(sessionID string) bool
	armFanoutWakeFn            func(w DelayedWait, persisted bool)
	armReceiptRecheckFn        func(w DelayedWait, persisted bool)
	mutedFn                    func(machineID, sessionID string) bool
	publishSessionsFn          func(machine string)
	snapshotOldFn              func()
	loadWorkFn                 func(ctx context.Context) bool
	workEntryFn                func(k [2]string) (db.SessionWork, bool)
	transientTriageOnFn        func(ctx context.Context) bool
	retargetFormerMainTaskFn   func(ctx context.Context, t *Task, run *ScheduleRun)
	// Space privacy, workspace, settings, and quiet-archive callbacks wired via construction options.
	crossSpaceDeniedFn      func(ctx context.Context, callerSpace, targetSpace string) bool
	selfSpaceFn             func(ctx context.Context, self string) (string, bool)
	exitRedactFn            func(ctx context.Context, text, sid, space string) bool
	redactedNoticeFn        func(ctx context.Context, l i18n.Lang, space string) (string, string)
	confirmOutboundOrErrFn  func(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error
	prepareSpaceFn          func(ctx context.Context, machine, space string) (string, error)
	spaceCwdFn              func(ctx context.Context, d assistantwire.Device, space string) string
	checkSpaceTaskCwdFn     func(ctx context.Context, machine, space, cwd string) error
	settingsMachineIDFn     func(ctx context.Context) string
	knownMainFn             func(ctx context.Context) (string, bool)
	defaultPermissionModeFn func(ctx context.Context) string
	missingAssistantMachFn  func(ctx context.Context) error
	scheduleFailureTargetFn func(ctx context.Context, t Task) (string, bool)
	archiveQuietScheduledFn func(ctx context.Context, machine, session string, expectedRev int64, expectedUpdatedAt time.Time) (bool, error)
	// Test-only overrides (nil / zero in production).
	nextFanoutSlot           func(actual map[string]time.Time, waits []DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time
	lastTurnFn               func(ctx context.Context, machine, sid string) ([]proto.Item, bool)
	userOpenedFn             func(ctx context.Context, id string) bool
	taskOriginFn             func(ctx context.Context, t Task) bool
	sendUnknownFn            func(error) bool
	keepNoticeFn             func(to, src, title, text string) (int, bool)
	handedOverFn             func(string) bool
	humanSentHasFn           func(session, id, text string, picture bool, line string) bool
	humanSentFirstFn         func(session, text, line string) bool
	isGuestFn                func(ctx context.Context, machine, session string) bool
	validateTaskSelectionsFn func(ctx context.Context, machine, sid string, params map[string]any, promptSelections bool) error

	sched                    Schedule   // schedule.go
	delayedMu                sync.Mutex // delayed_waits.go: one local writer to the durable wait backlog
	delayedRecoveryMu        sync.Mutex // one restore pass; tracks entries already armed by this incarnation
	delayedReceiptsRecovered bool       // initial receipt-claim requeue has completed for this incarnation
	delayedRestored          map[string]bool
	delayedRestoredDone      atomic.Bool // true once restoreDelayedWaits succeeded for this incarnation
	routineChecks            routinecheck.ApprovalBook
	wakeOns                  wakeOnBook   // schedule_wake_on.go: the chats follow-ups wait on for a reply
	quietRuns                QuietRunBook // scheduled runs with nothing to report (schedule_quiet.go)
	// conclusions are the runs whose conclusion the main conversation got (schedule_conclusion_relay.go).
	conclusions scheduledrun.ConclusionBook
	// escalated are the runs whose failure went to the main conversation and the Inbox (schedule_launcher_fallback.go).
	escalated fallbackBook
	// retryNow is the clock a due retry checks the task's time against (retryStillDue; nil: time.Now, tests set it).
	retryNow func() time.Time
	// failureNoticeNow is the clock failure-notice settlement and backoff read (schedule_failure_notices.go; nil:
	// time.Now, tests set it).
	failureNoticeNow func() time.Time
	// turnPoll is how often a run's watcher reads its turn (0: TurnPollInterval; tests shorten it).
	turnPoll time.Duration
	// These durations override scheduled watch timing in tests.
	watchStep  time.Duration
	watchCap   time.Duration
	watchQuiet time.Duration

	// Busy-defer edge machinery (schedule_busy_defer.go): busyWaiters holds the early-wake channels of durable
	// busy-deferred dispatches keyed by machine NUL conversation; busyHeld tracks the RunDue pre-dispatch holds for
	// the same keys; busyHoldSince records when each one-off hold started for its budget. All are in-memory only;
	// the durable authority is assistant.delayed_waits.
	busyMu        sync.Mutex
	busyWaiters   map[[2]string]map[*busyWake]struct{}
	busyHeld      map[[2]string]map[string]struct{}
	busyHoldSince map[string]time.Time
	// busyRetryDelay and busyBudget override the pure scheduledrun policies in tests; nil uses the production ladder.
	busyRetryDelay func(attempt int) time.Duration
	busyBudget     func(repeat string, everyMinutes int) time.Duration
	// transientRetry holds optional policy overrides for bounded exponential-backoff retries on transient 401/429/5xx.
	transientRetry *transientRetryConfig
	// transientRand overrides the jitter RNG for transient retry backoff in tests; nil uses math/rand/v2.Int64N.
	transientRand func(int64) int64

	// scriptNodeCapable, scriptManagerID and scriptConsumers are wired without widening Host.
	scriptNodeCapable func(machine string) bool
	scriptManagerID   string
	scriptConsumersMu sync.RWMutex
	scriptConsumers   map[string]func(ctx context.Context, owner, taskID, runID string, payload json.RawMessage) (string, error)
}

// SetScriptNodeCapable wires the fail-closed nodeproto.ScheduledScript capability check without widening Host.
func (c *Component) SetScriptNodeCapable(fn func(machine string) bool) {
	c.scriptNodeCapable = fn
}

// SetScriptManagerID sets the stable manager identity bound into scheduled script approval digests.
func (c *Component) SetScriptManagerID(id string) {
	c.scriptManagerID = id
}

// RegisterScriptConsumer binds a trusted internal artifact consumer for json_v1 scheduled scripts.
func (c *Component) RegisterScriptConsumer(name string, fn func(ctx context.Context, owner, taskID, runID string, payload json.RawMessage) (string, error)) {
	c.scriptConsumersMu.Lock()
	defer c.scriptConsumersMu.Unlock()
	if c.scriptConsumers == nil {
		c.scriptConsumers = map[string]func(ctx context.Context, owner, taskID, runID string, payload json.RawMessage) (string, error){}
	}
	if fn == nil {
		delete(c.scriptConsumers, name)
		return
	}
	c.scriptConsumers[name] = fn
}

// New is the schedule component on h, its books empty as the Service's were.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return c
}

func NewWithFeatures(host Host, briefing Briefing, pages PageRoutines, push RoutinePush, opts ...Option) *Component {
	c := &Component{host: host, briefing: briefing, pages: pages, pushRoutine: push}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Option configures a schedule component at construction.
type Option func(*Component)

// WithWaits wires the owners of the cards and of the conversations' own questions, and whether this manager runs the
// fleet itself.
func WithWaits(cards CardWaits, questions OwnQuestions, fleetLocal func() bool) Option {
	return func(c *Component) { c.cards, c.questions, c.fleetLocal = cards, questions, fleetLocal }
}

// WithConversationWaits wires the conversation/relay/dispatch facts the wait and round-overlap rules use.
func WithConversationWaits(p ConversationWaits) Option {
	return func(c *Component) { c.conversationWaits = p }
}

// WithDirectionSource wires the direction owner's leader and unassigned-to-do facts.
func WithDirectionSource(p DirectionSource) Option {
	return func(c *Component) { c.direction = p }
}

// WithMachineFallback wires the machine owner's fallback policy and physical link state.
func WithMachineFallback(p MachineFallback) Option {
	return func(c *Component) { c.machineFallback = p }
}

// WithReadyGate wires the readiness owner's assessment and the schedule-run waiting mark.
func WithReadyGate(p ReadyGate) Option {
	return func(c *Component) { c.readyGate = p }
}

// WithTodoBook wires the to-do row/ledger seam until the book owner exposes named operations.
func WithTodoBook(p TodoBook) Option {
	return func(c *Component) { c.todoBook = p }
}

// WithCollaborators wires independent subpackage books and runtime flags directly onto Component without routing them through Host.
func WithCollaborators(
	done *donealert.Book,
	originDevices *connector.OriginDevices,
	fanoutWoken *keptwatch.Woken,
	titles *titlebook.Book,
	originsOf func() *origins.Book,
	relaysOf func() *relay.Ledger,
	humanSent *sharedelegation.HumanSends,
	guests meetingbook.Port,
	writerLease *writerlease.Watch,
	inventory func() tooltelemetry.Inventory,
	storeFn *atomic.Pointer[func() platform.Store],
	stopping *atomic.Bool,
	skillOwnerID string,
) Option {
	return func(c *Component) {
		c.doneAlerts, c.originDevices, c.fanoutWoken = done, originDevices, fanoutWoken
		c.titles, c.originsOf, c.relaysOf, c.humanSent = titles, originsOf, relaysOf, humanSent
		c.guests, c.writerLease, c.inventory, c.storeFn = &guests, writerLease, inventory, storeFn
		c.stopping, c.skillOwnerID = stopping, skillOwnerID
	}
}

// WithModels wires the sibling models component directly onto Component without routing it through Host.
func WithModels(modelsOf func() *models.Component) Option {
	return func(c *Component) { c.modelsOf = modelsOf }
}

// WithInboxAccess wires the inbox/assist/access model-call and manager-origin checks onto Component without routing them
// through Host (direct package import is prevented by the inbox/ledger -> feed -> schedule cycle).
// When omitted or nil, isInboxModelCall fails closed (true) and managerOriginDecision fails closed ("", false).
func WithInboxAccess(
	isModelCall func(ctx context.Context, machine, session, originHint string) bool,
	managerOriginDecision func(ctx context.Context, machine, session, startOrigin string, newConversation bool) (string, bool),
) Option {
	return func(c *Component) {
		c.isInboxModelCallFn = isModelCall
		c.managerOriginDecisionFn = managerOriginDecision
	}
}

// WithInternalScheduleCaller wires the caller check that marks internal scheduled tasks (notifygate.Component).
// When omitted or nil, internalCaller fails closed (returns true).
func WithInternalScheduleCaller(fn func(ctx context.Context, machine, session string) bool) Option {
	return func(c *Component) { c.isInternalScheduleCallerFn = fn }
}

// WithWorkoutCollaborators wires workout upload receipt retention and workout run routing.
// When omitted or nil, keepWorkoutReceipt fails closed with an error and prepareWorkoutRun rejects workout tasks.
func WithWorkoutCollaborators(
	keepReceipt func(ctx context.Context, t Task) error,
	prepareRun func(ctx context.Context, t Task) (Task, WorkoutRouting, error),
) Option {
	return func(c *Component) {
		c.keepWorkoutReceiptFn = keepReceipt
		c.prepareWorkoutRunFn = prepareRun
	}
}

// WithTaskKnowledge wires the knowledge-base directory readiness probe. When omitted or nil, it fails closed ("", false).
func WithTaskKnowledge(fn func(ctx context.Context) (string, bool)) Option {
	return func(c *Component) { c.taskKnowledgeFn = fn }
}

// WithUnattendedChecks wires the active external-watch wake and inbox-agent checks used by recurringCallUnattended.
// When omitted or nil, both fail closed (treat the call as unattended).
func WithUnattendedChecks(
	activeExternalWatchWake func(machine, session string, now time.Time) (assistantwire.ExternalWatchID, bool),
	isInboxAgent func(sessionID string) bool,
) Option {
	return func(c *Component) {
		c.activeExternalWatchWakeFn = activeExternalWatchWake
		c.isInboxAgentFn = isInboxAgent
	}
}

// WithDelayedWaitArmers wires the one-way armers for restored fanout-wake and receipt-recheck delayed waits.
func WithDelayedWaitArmers(
	armFanoutWake func(w DelayedWait, persisted bool),
	armReceiptRecheck func(w DelayedWait, persisted bool),
) Option {
	return func(c *Component) {
		c.armFanoutWakeFn = armFanoutWake
		c.armReceiptRecheckFn = armReceiptRecheck
	}
}

// WithRuntimeCallbacks wires one-way runtime notifications and read-only session/work queries onto Component.
func WithRuntimeCallbacks(
	muted func(machineID, sessionID string) bool,
	publishSessions func(machine string),
	snapshotOld func(),
	loadWork func(ctx context.Context) bool,
	workEntry func(k [2]string) (db.SessionWork, bool),
	transientTriageOn func(ctx context.Context) bool,
	retargetFormerMainTask func(ctx context.Context, t *Task, run *ScheduleRun),
) Option {
	return func(c *Component) {
		c.mutedFn = muted
		c.publishSessionsFn = publishSessions
		c.snapshotOldFn = snapshotOld
		c.loadWorkFn = loadWork
		c.workEntryFn = workEntry
		c.transientTriageOnFn = transientTriageOn
		c.retargetFormerMainTaskFn = retargetFormerMainTask
	}
}

// WithSpacePrivacy wires the space-isolation, exit-redaction, and outbound-confirmation privacy gates onto Component.
// When omitted or nil, every gate fails closed: cross-space access is denied, exit redaction is active, outbound
// confirmation errors, selfSpace reports ("", false) for non-empty sessions, and redactedNotice returns generic copy.
func WithSpacePrivacy(
	crossSpaceDenied func(ctx context.Context, callerSpace, targetSpace string) bool,
	selfSpace func(ctx context.Context, self string) (string, bool),
	exitRedact func(ctx context.Context, text, sid, space string) bool,
	redactedNotice func(ctx context.Context, l i18n.Lang, space string) (string, string),
	confirmOutboundOrErr func(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error,
) Option {
	return func(c *Component) {
		c.crossSpaceDeniedFn = crossSpaceDenied
		c.selfSpaceFn = selfSpace
		c.exitRedactFn = exitRedact
		c.redactedNoticeFn = redactedNotice
		c.confirmOutboundOrErrFn = confirmOutboundOrErr
	}
}

// WithSpaceWorkspace wires the space directory projection, preparation, and target-workdir validation onto Component.
// When omitted or nil, prepareSpace and checkSpaceTaskCwd fail closed with errSpaceWorkspaceUnavailable and spaceCwd
// returns "".
func WithSpaceWorkspace(
	prepareSpace func(ctx context.Context, machine, space string) (string, error),
	spaceCwd func(ctx context.Context, d assistantwire.Device, space string) string,
	checkSpaceTaskCwd func(ctx context.Context, machine, space, cwd string) error,
) Option {
	return func(c *Component) {
		c.prepareSpaceFn = prepareSpace
		c.spaceCwdFn = spaceCwd
		c.checkSpaceTaskCwdFn = checkSpaceTaskCwd
	}
}

// WithSettingsQueries wires read-only settings, main-conversation, missing-machine, and failure-routing lookups onto
// Component. When omitted or nil, knownMain fails closed ("", false), missingAssistantMachine returns an error, and
// defaultPermissionMode / settingsMachineID / scheduleFailureTarget return safe conservative values.
func WithSettingsQueries(
	settingsMachineID func(ctx context.Context) string,
	knownMain func(ctx context.Context) (string, bool),
	defaultPermissionMode func(ctx context.Context) string,
	missingAssistantMachine func(ctx context.Context) error,
	scheduleFailureTarget func(ctx context.Context, t Task) (string, bool),
) Option {
	return func(c *Component) {
		c.settingsMachineIDFn = settingsMachineID
		c.knownMainFn = knownMain
		c.defaultPermissionModeFn = defaultPermissionMode
		c.missingAssistantMachFn = missingAssistantMachine
		c.scheduleFailureTargetFn = scheduleFailureTarget
	}
}

// WithQuietArchive wires the verified fresh-run conversation archival callback onto Component.
// When omitted or nil, archiveQuietScheduledConversation fails closed with errQuietArchiveUnavailable.
func WithQuietArchive(
	archiveQuiet func(ctx context.Context, machine, session string, expectedRev int64, expectedUpdatedAt time.Time) (bool, error),
) Option {
	return func(c *Component) {
		c.archiveQuietScheduledFn = archiveQuiet
	}
}

func (c *Component) modelsComp() *models.Component {
	if c == nil || c.modelsOf == nil {
		return nil
	}
	return c.modelsOf()
}

func (c *Component) isInboxModelCall(ctx context.Context, machine, session, originHint string) bool {
	if c == nil || c.isInboxModelCallFn == nil {
		return true // fail closed: an unwired inbox boundary never vouches that a call is ordinary
	}
	return c.isInboxModelCallFn(ctx, machine, session, originHint)
}

func (c *Component) managerOriginDecision(ctx context.Context, machine, session, startOrigin string, newConversation bool) (string, bool) {
	if c == nil || c.managerOriginDecisionFn == nil {
		return "", false // fail closed: unknown origin
	}
	return c.managerOriginDecisionFn(ctx, machine, session, startOrigin, newConversation)
}

func (c *Component) isInternalScheduleCaller(ctx context.Context, machine, session string) bool {
	if c == nil || c.isInternalScheduleCallerFn == nil {
		return true // fail closed: treat unknown caller as internal
	}
	return c.isInternalScheduleCallerFn(ctx, machine, session)
}

func (c *Component) keepWorkoutReceipt(ctx context.Context, t Task) error {
	if c == nil || c.keepWorkoutReceiptFn == nil {
		if t.WorkoutID == "" {
			return nil
		}
		return errWorkoutUnavailable // fail closed: never delete or prune a workout task without persisting its receipt
	}
	return c.keepWorkoutReceiptFn(ctx, t)
}

func (c *Component) prepareWorkoutRun(ctx context.Context, t Task) (Task, WorkoutRouting, error) {
	if c == nil || c.prepareWorkoutRunFn == nil {
		if t.WorkoutID == "" {
			return t, WorkoutRouting{}, nil
		}
		return t, WorkoutRouting{}, errWorkoutUnavailable // fail closed for workout reports
	}
	return c.prepareWorkoutRunFn(ctx, t)
}

func (c *Component) taskKnowledge(ctx context.Context) (string, bool) {
	if c == nil || c.taskKnowledgeFn == nil {
		return "", false
	}
	return c.taskKnowledgeFn(ctx)
}

func (c *Component) activeExternalWatchWake(machine, session string, now time.Time) (assistantwire.ExternalWatchID, bool) {
	if c == nil || c.activeExternalWatchWakeFn == nil {
		return "", true // fail closed: treat caller as potentially woken by an external watch
	}
	return c.activeExternalWatchWakeFn(machine, session, now)
}

func (c *Component) isInboxAgent(sessionID string) bool {
	if c == nil || c.isInboxAgentFn == nil {
		return true // fail closed: treat unknown session as inbox agent
	}
	return c.isInboxAgentFn(sessionID)
}

func (c *Component) armFanoutWake(w DelayedWait, persisted bool) {
	if c != nil && c.armFanoutWakeFn != nil {
		c.armFanoutWakeFn(w, persisted)
	}
}

func (c *Component) armReceiptRecheck(w DelayedWait, persisted bool) {
	if c != nil && c.armReceiptRecheckFn != nil {
		c.armReceiptRecheckFn(w, persisted)
	}
}

func (c *Component) isMuted(machineID, sessionID string) bool {
	if c == nil || c.mutedFn == nil {
		return false
	}
	return c.mutedFn(machineID, sessionID)
}

func (c *Component) publishSessions(machine string) {
	if c != nil && c.publishSessionsFn != nil {
		c.publishSessionsFn(machine)
	}
}

func (c *Component) snapshotOld() {
	if c != nil && c.snapshotOldFn != nil {
		c.snapshotOldFn()
	}
}

func (c *Component) loadWork(ctx context.Context) bool {
	if c == nil || c.loadWorkFn == nil {
		return false // fail closed: session work unavailable
	}
	return c.loadWorkFn(ctx)
}

func (c *Component) workEntry(k [2]string) (db.SessionWork, bool) {
	if c == nil || c.workEntryFn == nil {
		return db.SessionWork{}, false
	}
	return c.workEntryFn(k)
}

func (c *Component) transientTriageOn(ctx context.Context) bool {
	if c == nil || c.transientTriageOnFn == nil {
		return false // fail closed: do not defer settlement assuming triage is enabled
	}
	return c.transientTriageOnFn(ctx)
}

func (c *Component) retargetFormerMainTask(ctx context.Context, t *Task, run *ScheduleRun) {
	if c != nil && c.retargetFormerMainTaskFn != nil {
		c.retargetFormerMainTaskFn(ctx, t, run)
	}
}

func (c *Component) crossSpaceDenied(ctx context.Context, callerSpace, targetSpace string) bool {
	if c == nil || c.crossSpaceDeniedFn == nil {
		// Fail closed: deny any cross-space access when the privacy gate is unwired; only identical space (including
		// main-to-main "") is permitted.
		return callerSpace != targetSpace
	}
	return c.crossSpaceDeniedFn(ctx, callerSpace, targetSpace)
}

func (c *Component) selfSpace(ctx context.Context, self string) (string, bool) {
	if c == nil || c.selfSpaceFn == nil {
		if self == "" {
			return "", true
		}
		return "", false // fail closed: space membership of a non-empty conversation is unknown
	}
	return c.selfSpaceFn(ctx, self)
}

func (c *Component) exitRedact(ctx context.Context, text, sid, space string) bool {
	if c == nil || c.exitRedactFn == nil {
		return true // fail closed: redact outbound notification text when the privacy gate is unwired
	}
	return c.exitRedactFn(ctx, text, sid, space)
}

func (c *Component) redactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	if c == nil || c.redactedNoticeFn == nil {
		// Fail closed: generic localized sensitive-notice copy that never leaks task or space details.
		return i18n.T(l, "assistant-health.sensitive_notice_title"), i18n.T(l, "assistant-health.sensitive_notice_body")
	}
	return c.redactedNoticeFn(ctx, l, space)
}

func (c *Component) confirmOutboundOrErr(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error {
	if c == nil || c.confirmOutboundOrErrFn == nil {
		return errSpacePrivacyUnavailable // fail closed: never allow unconfirmed cross-space mutation
	}
	return c.confirmOutboundOrErrFn(ctx, machine, self, targetMachine, targetSession, tool, text, summary, args, nothing)
}

func (c *Component) prepareSpace(ctx context.Context, machine, space string) (string, error) {
	if c == nil || c.prepareSpaceFn == nil {
		return "", errSpaceWorkspaceUnavailable // fail closed: cannot prepare a space directory without workspace collaborator
	}
	return c.prepareSpaceFn(ctx, machine, space)
}

func (c *Component) spaceCwd(ctx context.Context, d assistantwire.Device, space string) string {
	if c == nil || c.spaceCwdFn == nil {
		return "" // fail closed: unknown directory, never falls back to another space's cwd
	}
	return c.spaceCwdFn(ctx, d, space)
}

func (c *Component) checkSpaceTaskCwd(ctx context.Context, machine, space, cwd string) error {
	if c == nil || c.checkSpaceTaskCwdFn == nil {
		return errSpaceWorkspaceUnavailable // fail closed: reject unvalidated space or target directory
	}
	return c.checkSpaceTaskCwdFn(ctx, machine, space, cwd)
}

func (c *Component) settingsMachineID(ctx context.Context) string {
	if c == nil || c.settingsMachineIDFn == nil {
		return ""
	}
	return c.settingsMachineIDFn(ctx)
}

func (c *Component) knownMain(ctx context.Context) (string, bool) {
	if c == nil || c.knownMainFn == nil {
		return "", false // fail closed: main conversation unknown
	}
	return c.knownMainFn(ctx)
}

func (c *Component) defaultPermissionMode(ctx context.Context) string {
	if c == nil || c.defaultPermissionModeFn == nil {
		return "default" // fail closed: never escalate to bypassPermissions when unwired
	}
	return c.defaultPermissionModeFn(ctx)
}

func (c *Component) missingAssistantMachine(ctx context.Context) error {
	if c == nil || c.missingAssistantMachFn == nil {
		return errAssistantMachineMissing // fail closed: always report an error when no assistant machine is configured
	}
	return c.missingAssistantMachFn(ctx)
}

func (c *Component) scheduleFailureTarget(ctx context.Context, t Task) (string, bool) {
	if c == nil || c.scheduleFailureTargetFn == nil {
		return "", false
	}
	return c.scheduleFailureTargetFn(ctx, t)
}

func (c *Component) archiveQuietScheduledConversation(ctx context.Context, machine, session string, expectedRev int64, expectedUpdatedAt time.Time) (bool, error) {
	if c == nil || c.archiveQuietScheduledFn == nil {
		return false, errQuietArchiveUnavailable // fail closed: cannot archive without root safety fences
	}
	return c.archiveQuietScheduledFn(ctx, machine, session, expectedRev, expectedUpdatedAt)
}

func (c *Component) isStopping() bool             { return c.stopping != nil && c.stopping.Load() }
func (c *Component) skillOwner() string           { return cmp.Or(c.skillOwnerID, assistantwire.AssistantID) }
func (c *Component) runRetryDelay() time.Duration { return cmp.Or(c.sched.RunRetry, RunRetryDelay) }

// logf, lang, location and store are the Host's base under the names they had as the Service's methods, which
// schedule_todo.go still reads them by, so that git sees the file moved from the root's (#23799).
func (c *Component) logf(format string, args ...any)             { c.host.Logf(format, args...) }
func (c *Component) lang(ctx context.Context) i18n.Lang          { return c.host.Lang(ctx) }
func (c *Component) location(ctx context.Context) *time.Location { return c.host.Location(ctx) }
func (c *Component) store() platform.Store                       { return c.host.Store() }
