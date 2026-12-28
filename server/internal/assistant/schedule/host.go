// Package schedule is the assistant's scheduler (docs/assistant/assistant.md "Scheduled tasks"): the tasks, routines
// and follow-ups and their runs, the delayed waits that outlive a restart, a task's execution, delivery, grant and
// consent, quiet runs, streaks and failure notices, the run_if checks, the wake-ons and the linked to-do's assessment.
// It moved out of the root package as one component (#23799): it reaches the rest of the assistant only through its
// Host and feature collaborators, and the root reaches it only through its exported methods.
//
//persona:layer application
package schedule

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the schedule takes from the rest of the assistant: the platform's base, and what it asks of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). The root's schedule_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request

	// ActiveExternalWatchWake returns the watch ID from the active wake mark.
	ActiveExternalWatchWake(machine string, session string, now time.Time) (assistantwire.ExternalWatchID, bool)
	ArmFanoutWake(w DelayedWait, persisted bool)
	ArmReceiptRecheck(w DelayedWait, persisted bool)
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	ClearConversationOriginDevice(sid string)
	ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	CrossSpaceDenied(ctx context.Context, callerSpace string, targetSpace string) bool
	DefaultPermissionMode(ctx context.Context) string
	// RunWaits reports whether a run waits outside conversation id: while its context is being cleared, or, asked last for
	// a run that is due, while its latest turn is a safety refusal.
	RunWaits(ctx context.Context, machine string, id string, due bool) bool
	DirectionTaskPrompt(ctx context.Context, t Task, due time.Time, now time.Time, loc *time.Location, manual bool, kb bool) string
	EnsureFanoutLoaded(ctx context.Context)
	ExitRedact(ctx context.Context, text string, sid string, space string) bool
	FanoutSenderWindow(sender string, now time.Time) map[string]time.Time
	GateRun(ctx context.Context, t Task) error
	HandedOver(id string) bool
	HumanSentFirst(session string, text string, line string) bool
	HumanSentHas(session string, id string, text string, picture bool, line string) bool
	IsGuest(ctx context.Context, machine string, session string) bool
	IsInboxAgent(sessionID string) bool
	IsInboxModelCall(ctx context.Context, machine string, session string, originHint string) bool
	// IsInternalScheduleCaller delegates to notifygate.Component.
	IsInternalScheduleCaller(ctx context.Context, machine string, session string) bool
	IsStopping() bool
	KeepNoticeLater(to string, src string, title string, text string) (int, bool)
	// KeepWorkoutReceipt must succeed before deletion or pruning can remove the upload's deduplication key.
	KeepWorkoutReceipt(ctx context.Context, t Task) error
	KnownMain(ctx context.Context) (string, bool)
	LastTurnItems(ctx context.Context, machine string, sid string) ([]proto.Item, bool)
	LoadWork(ctx context.Context) bool
	MachineFallbackScheduleMachine(ctx context.Context, defMachine string, now time.Time) string
	ManagerOriginDecision(ctx context.Context, machine string, session string, startOrigin string, newConversation bool) (string, bool)
	MissingAssistantMachine(ctx context.Context) error
	// OwnerFindingDropRequest requires a full-access owner app request with no extension identity.
	OwnerFindingDropRequest(r *http.Request) bool
	// Models is the models component itself, Service.models (60 uses of 30 of its methods): a task's model record,
	// launchers and tiers, and the models' lock (LockModels, UnlockModels) the schedule holds around a task's model
	// edit, as it did before the move. With Knowledge, it is the one place a component reaches a sibling component.
	Models() *models.Component
	Muted(machineID string, sessionID string) bool
	NodeCall(ctx context.Context, machine string, method string, params any, out any) error
	NodeLayer() bool
	NoteAsked(session string)
	NoteReportTurn(session string)
	ObserveStoreWriteErr(err error)
	OwnerHold(now time.Time) func(Task, time.Time) time.Duration
	PrepareSpace(ctx context.Context, machine string, space string) (string, error)
	// PrepareWorkoutRun assembles the report and selects the training chat for its local start day.
	// Without a fresh report it returns the original task and an empty day.
	PrepareWorkoutRun(ctx context.Context, t Task) (Task, WorkoutRouting, error)
	PublishSessions(machine string)
	QuietRow(c proto.Session) func(proto.Session) bool
	QuietRowAt(rev int64, seen time.Time) func(proto.Session) bool
	RaiseScheduledTodo(ctx context.Context, task Task, run ScheduleRun, result ScheduleTodoAssessment) (ScheduleTodoProgress, bool)
	RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string)
	RetargetFormerMainTask(ctx context.Context, t *Task, run *ScheduleRun)
	RunRetry() time.Duration
	ScheduleFailureTarget(ctx context.Context, t Task) (string, bool)
	ScheduledTodoSnapshot(ctx context.Context, task Task, run ScheduleRun) (ScheduleTodoSnapshot, bool)
	ScheduledWake(id string, now time.Time)
	SelfSpace(ctx context.Context, self string) (string, bool)
	SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error
	SettingsMachineID(ctx context.Context) string
	SignalScheduledTodoSaveFailed(task Task, run ScheduleRun, detail string)
	SkillCatalogFor(ctx context.Context, machine string, sid string, params map[string]any) (assistantskills.Catalog, error)
	SkillOwner() string
	SnapshotOld()
	SpaceCwd(ctx context.Context, d assistantwire.Device, space string) string
	// CheckSpaceTaskCwd validates a Space task's optional target directory on machine.
	CheckSpaceTaskCwd(ctx context.Context, machine string, space string, cwd string) error
	StartTaskConversation(ctx context.Context, t Task, text string, ex TaskExecution, newSessionID string) (proto.Session, error)
	StoreInstalled() bool
	TaskKnowledge(ctx context.Context) (dir string, enabled bool)
	TaskOwnOrigin(ctx context.Context, t Task) bool
	// TitleFixed names a new scheduled conversation after its task.
	TitleFixed(machine, id string, started time.Time, topic string)
	TransientTriageOn(ctx context.Context) bool
	UserOpened(ctx context.Context, id string) bool
	ValidateScheduleTodo(ctx context.Context, self string, id *string) error
	ValidateTaskSelections(ctx context.Context, machine string, sid string, params map[string]any, promptSelections bool) error
	WorkEntry(k [2]string) (db.SessionWork, bool)
	// The root's rules and shared constants the schedule asks for (schedule.map's c.host ident lines).
	// AgentState is the state a session row shows (fleet.go).
	AgentState(sess proto.Session, seenAt time.Time) string
	// ListScopeIncludes: scope lists raw (conversations.go).
	ListScopeIncludes(scope spaceprofile.ListScope, raw string) bool
	// NewGuestSessionID is a new conversation id the assistant picks itself (guest.go).
	NewGuestSessionID() string
	// NextFanoutSlot is the next time sender may wake a conversation (conversation_fanout.go).
	NextFanoutSlot(actual map[string]time.Time, waits []DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time
	// SameTurn: c is still at the turn that began at turnAt (agents_work.go).
	SameTurn(c proto.Session, turnAt time.Time) bool
	// SendUnknown: err leaves unknown whether a send went out (tools.go).
	SendUnknown(err error) bool
	// StateWithBackground: sess's state with its background work (fleet.go).
	StateWithBackground(host string, sess proto.Session) (string, bool)
	// WithTaskViewMemo is ctx with a memo of the task views (devices_list_cache.go).
	WithTaskViewMemo(ctx context.Context) context.Context
	// SettingCardWait is how long a settings card waits for the owner (settings_tool.go).
	SettingCardWait() time.Duration
	// ErrNotReady is why a run whose inputs were not ready was skipped (schedule_ready.go).
	ErrNotReady() error
}

// CardWaits is what the owner of the cards and of the published session states tells of a wait, each answer from one
// moment.
type CardWaits interface {
	// WaitFacts are the ids of the cards session waits on, in any order, and the state published for it on machine with
	// when it was entered; published is false when none was.
	WaitFacts(machine, session string) (cards []string, state string, at time.Time, published bool)
	// ManagerCardsOf is how many cards are held for session on exactly machine; only is false when one of them is not a
	// question the manager opened about it.
	ManagerCardsOf(machine, session string) (n int, only bool)
}

// OwnQuestions is the owner of the questions conversations raise through the manager's own tools.
type OwnQuestions interface {
	// OwnQuestionOut reports whether session has one out on machine, or on no machine in particular.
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
	host         Host
	briefing     Briefing
	pages        PageRoutines
	pushRoutine  RoutinePush
	cards        CardWaits
	questions    OwnQuestions
	sourceChecks questionChecks
	fleetLocal   func() bool // this manager publishes the session states itself, so it can read one before that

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

	// ownedSlotResolver resolves the live module consumer for an owned task at
	// dispatch. It is wired by the assistant composition root without widening Host.
	ownedSlotsMu      sync.RWMutex
	ownedSlotResolver func(Task) (modapi.ScheduleConsumer, error)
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
func New(h Host) *Component { return &Component{host: h} }

func NewWithFeatures(host Host, briefing Briefing, pages PageRoutines, push RoutinePush, opts ...Option) *Component {
	c := &Component{host: host, briefing: briefing, pages: pages, pushRoutine: push}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Option configures a schedule component at construction.
type Option func(*Component)

// WithOwnedSlotResolver wires the live module consumer resolver for owned
// tasks at construction, avoiding a second composition-root call.
func WithOwnedSlotResolver(fn func(Task) (modapi.ScheduleConsumer, error)) Option {
	return func(c *Component) { c.ownedSlotResolver = fn }
}

// WithWaits wires the owners of the cards and of the conversations' own questions, and whether this manager runs the
// fleet itself.
func WithWaits(cards CardWaits, questions OwnQuestions, fleetLocal func() bool) Option {
	return func(c *Component) { c.cards, c.questions, c.fleetLocal = cards, questions, fleetLocal }
}

// logf, lang, location and store are the Host's base under the names they had as the Service's methods, which
// schedule_todo.go still reads them by, so that git sees the file moved from the root's (#23799).
func (c *Component) logf(format string, args ...any)             { c.host.Logf(format, args...) }
func (c *Component) lang(ctx context.Context) i18n.Lang          { return c.host.Lang(ctx) }
func (c *Component) location(ctx context.Context) *time.Location { return c.host.Location(ctx) }
func (c *Component) store() platform.Store                       { return c.host.Store() }
