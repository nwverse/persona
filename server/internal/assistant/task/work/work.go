// Package work owns a task's working-time segment, completion serialization, receipt reservation, pending agent
// sends, recorded outcomes and the per-source review/handoff serial locks. The assistant root keeps the orchestration
// (node calls, transcripts, model and notifications) and reaches this state only through the named operations here;
// maps, timers and locks are never handed out.
//
//persona:layer library
package work

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SessionRef identifies one agent session; the root protocol type is the same wire alias.
type SessionRef = assistantwire.SessionRef

// Host is the narrow set of root orchestration facts the state owner needs. The root Service implements it; the
// concrete shared books and caches are passed separately and are never returned to the root. Lock-held side effects
// that publish to the root (notifications, ledger effects, review publications and handoff signals) are returned as
// results instead and run outside the completion lock.
type Host interface {
	// Reopen reopens a closed to-do through the ordinary edit semantics (user-check and all).
	Reopen(ctx context.Context, id string) error
	// AllowSend reports whether self may ask the closed accepted task t for more through a send.
	AllowSend(ctx context.Context, self string, t todobook.Todo) bool
	// Call performs one device session call (a send or handoff delivery) with the method and params.
	Call(ctx context.Context, machine, method string, params, out any) error
	// Followup records a confirmed supervisor follow-up timestamp for the conversation.
	Followup(ctx context.Context, self, machine, session string)
	// Directive records the per-agent supervisor directive cutoff when a send is taken.
	Directive(ctx context.Context, self, machine, session string, sentAt time.Time)
	// Settle runs the root turn-reporting/receipt settlement and reports its outcome.
	Settle(ctx context.Context, machine, session, unheard string, unreachable *bool) TurnSettle
	// RunCtx is the service run context (background when the service is not running).
	RunCtx() context.Context
	// BeginWork runs the root work-start side effects (row write, reopen, goal reset and ledger cleanup).
	BeginWork(ctx context.Context, t todobook.Todo, nativeLoop, keepReportedWait bool, recoveredEndAt time.Time, reserved ...time.Time)
	// RefreshLogical refreshes the logical history index before a close write.
	RefreshLogical()
	// EnsureLoaded loads the to-do rows needed for a prune; failure leaves the state untouched.
	EnsureLoaded(ctx context.Context) error
	// OwnerWait reports whether the to-do currently has an owner wait open.
	OwnerWait(t todobook.Todo) bool
	// Canonical resolves a machine id to its canonical form used for session keys.
	Canonical(machine string) string
}

// Config is the assembly input. Collaborators are shared singleton instances the root owns; New performs no I/O.
// Its fields are private and set through the With* options, so the owner package keeps its assembly shape local.
type Config struct {
	// rows resolves the shared to-do book through the root's single workBook pointer, so a test inventory swap is
	// visible without rebinding the owner after construction.
	rows       func() *todobook.Book
	ledger     *turns.Ledger
	judging    *roundbind.Judging
	replies    *agentwait.ReplyWaits
	compact    *agentdelivery.CompactDeliveryBook
	taken      *taskapp.TakenSends
	store      func() any
	now        func() time.Time
	logf       func(format string, args ...any)
	host       Host
	retryAfter time.Duration
	// settle supplies the shared turn-settle timers for the activity reads (turnstart/worktime code).
	settle *taskapp.SettleTimers[SessionRef]
}

// Option configures a State at construction.
type Option func(*Config)

// WithRows supplies the to-do book through the root's single book accessor. The accessor is read on every operation,
// so a test harness inventory replacement installed through the root book pointer needs no post-construction rebind.
func WithRows(rows func() *todobook.Book) Option { return func(c *Config) { c.rows = rows } }

// WithLedger supplies the turn ledger.
func WithLedger(ledger *turns.Ledger) Option { return func(c *Config) { c.ledger = ledger } }

// WithJudging supplies the judging gate.
func WithJudging(judging *roundbind.Judging) Option { return func(c *Config) { c.judging = judging } }

// WithReplies supplies the agent reply-wait book.
func WithReplies(replies *agentwait.ReplyWaits) Option {
	return func(c *Config) { c.replies = replies }
}

// WithCompact supplies the compact-delivery book.
func WithCompact(compact *agentdelivery.CompactDeliveryBook) Option {
	return func(c *Config) { c.compact = compact }
}

// WithTaken supplies the node receive-time book.
func WithTaken(taken *taskapp.TakenSends) Option { return func(c *Config) { c.taken = taken } }

// WithStore supplies the root store accessor.
func WithStore(store func() any) Option { return func(c *Config) { c.store = store } }

// WithClock supplies the injected clock.
func WithClock(now func() time.Time) Option { return func(c *Config) { c.now = now } }

// WithLogf supplies the diagnostic logger.
func WithLogf(logf func(format string, args ...any)) Option { return func(c *Config) { c.logf = logf } }

// WithHost supplies the root orchestration port.
func WithHost(host Host) Option { return func(c *Config) { c.host = host } }

// WithRetryAfter sets the first send-retry delay.
func WithRetryAfter(d time.Duration) Option { return func(c *Config) { c.retryAfter = d } }

// WithSettle supplies the shared turn-settle timer group the activity reads inspect.
func WithSettle(settle *taskapp.SettleTimers[SessionRef]) Option {
	return func(c *Config) { c.settle = settle }
}

// State owns all task-work state. A zero value is ready for the read-only paths; New supplies the singleton maps.
type State struct {
	cfg Config

	// mu is the task-work lock T: working times, receipts, closed-turn logs and stage replies.
	mu sync.Mutex
	// completionMu is C: serializes a resumed turn with committing an earlier judgment and the send/handoff writes.
	completionMu sync.Mutex

	working   map[string]time.Time
	receipted map[string]time.Time

	stageReplies     map[SessionRef][3]string
	awaitingAnswer   map[SessionRef]bool
	limitLooks       map[SessionRef]time.Time
	closedTurnLogs   []closedTurnLog
	closedTurnLogged map[closedTurnLogKey]struct{}

	// sendsOut is keyed by agent (machine, session).
	sendsOut            map[[2]string]*sendsOut
	sendsSaving         sync.Mutex
	sendsLoaded         bool
	sendsDirty          bool
	sendsRetrying       bool
	sendsAcceptedUnread map[string]time.Time

	outcomes map[string]time.Time

	// reviews serializes review/handoff operations per originating task. reviewsMu guards the key map only.
	reviewsMu sync.Mutex
	reviews   map[string]*reviewLock
}

// New builds the state with its non-nil maps. It performs no store access, locking or retry.
func New(opts ...Option) *State {
	cfg := Config{
		now:  time.Now,
		logf: func(string, ...any) {},
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.logf == nil {
		cfg.logf = func(string, ...any) {}
	}
	if cfg.retryAfter == 0 {
		cfg.retryAfter = defaultSendRetryAfter
	}
	return &State{
		cfg:                 cfg,
		working:             map[string]time.Time{},
		receipted:           map[string]time.Time{},
		stageReplies:        map[SessionRef][3]string{},
		awaitingAnswer:      map[SessionRef]bool{},
		limitLooks:          map[SessionRef]time.Time{},
		closedTurnLogged:    map[closedTurnLogKey]struct{}{},
		sendsOut:            map[[2]string]*sendsOut{},
		sendsAcceptedUnread: map[string]time.Time{},
		outcomes:            map[string]time.Time{},
		reviews:             map[string]*reviewLock{},
	}
}

// Completion runs root orchestration that must remain serialized with the completion lock. The closure receives
// no lock or state; it calls the named State operations for state changes.
func (s *State) Completion(fn func()) {
	s.completionMu.Lock()
	defer s.completionMu.Unlock()
	fn()
}

// now is the injected clock.
func (s *State) now() time.Time { return s.cfg.now() }

// rows resolves the shared to-do book through the root accessor.
func (s *State) rows() *todobook.Book {
	if s.cfg.rows == nil {
		return nil
	}
	return s.cfg.rows()
}

// logf records a diagnostic line.
func (s *State) logf(format string, args ...any) { s.cfg.logf(format, args...) }

// reviewLock is one task source's review/handoff serialization.
type reviewLock struct {
	mu sync.Mutex
	n  int
}

// TurnSettle is how a turn end settles against its receipt reservation.
type TurnSettle int

const (
	// SettleRefused: the receipt is not reserved for this settlement.
	SettleRefused TurnSettle = iota
	// SettleLater: a later work start or missed-turn path owns the settlement.
	SettleLater
	// SettleHeld: the turn is held for a pending send.
	SettleHeld
	// SettleTaken: the turn was taken as the task's work.
	SettleTaken
)

// closedTurnLog is one diagnostic line for a closed task's turn edge.
type closedTurnLog struct {
	todo    string
	machine string
	session string
	doneAt  time.Time
	format  string
}

// closedTurnLogKey identifies a diagnostic line (task, acceptance, agent and edge kind).
type closedTurnLogKey struct {
	todoID  string
	doneAt  int64
	machine string
	session string
	ended   bool
}
