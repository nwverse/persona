// Package recovery is the supervised task's restart recovery: the checkpoint of a supervised task's Agent that is
// observed working, its reset when the task is done, and the sweep that finds the Agents a manager or computer restart
// interrupted and, on todo/runtime's ledger, resumes them or reports them to the supervisor (#16099). It moved out of
// the root package as one component (docs/server/architecture.md "The assistant root package"; step 4 of the plan on
// #19908): it reaches the to-do book, the sessions and the supervisor through its Host, and its independent
// collaborators (start claims, boot epoch, open asks, live send timeout and feed writer) via construction options.
//
//persona:layer application
package recovery

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const defaultLiveSendWait = 90 * time.Second

// Option configures direct collaborators and dynamic settings on Component at construction time.
type Option func(*Component)

// WithStartClaims wires the in-flight task start claims (*taskapp.StartClaims) directly. Omitting it or passing nil
// fails closed by treating tasks as having a start on the way (never sending or reporting recovery).
func WithStartClaims(claims *taskapp.StartClaims) Option {
	return func(c *Component) { c.startClaims = claims }
}

// WithBootEpoch wires the manager boot-epoch reader (Service.runtimeBootEpoch). Omitting it or passing nil causes
// Sweep to fail closed and skip recovery.
func WithBootEpoch(fn func() string) Option {
	return func(c *Component) { c.bootEpoch = fn }
}

// WithLiveSendWait wires the dynamic timeout reader for sending to a live Agent (reading liveSendWait on each send so
// runtime overrides apply without value-copying at construction). Omitting it, passing nil, or returning <= 0 falls
// back to defaultLiveSendWait (90s).
func WithLiveSendWait(fn func() time.Duration) Option {
	return func(c *Component) { c.liveSendWait = fn }
}

// WithAppendFeedOnce wires the idempotent feed item writer (Service.appendFeedOnce). Omitting it or passing nil is a
// safe no-op returning (false, nil).
func WithAppendFeedOnce(fn func(ctx context.Context, id, conversation, kind, ref string, body any) (bool, error)) Option {
	return func(c *Component) { c.appendFeedOnce = fn }
}

// WithOpenAsks wires the open owner-asks reader (Service.todoAsks). Omitting it or passing nil fails closed so no task
// is treated as eligible for recovery.
func WithOpenAsks(fn func(context.Context) map[string]bool) Option {
	return func(c *Component) { c.openAsks = fn }
}

// Host is what the restart recovery takes from the rest of the assistant: the platform's base, and the narrow to-do
// book, session and supervisor operations the root's taskrecovery_wire.go implements (docs/server/architecture.md
// "The assistant root package").
type Host interface {
	platform.Base

	// ActiveAgent says whether machine/session is to-do todoID's active, linked, supervised Agent, reading the to-do
	// book first (activeRecoveryAgent).
	ActiveAgent(ctx context.Context, todoID string, machine string, session string) (bool, error)
	// Task is rec's task after reading the to-do book: its conversation, and whether rec's Agent is still its active
	// supervised Agent and its supervision waits on nothing (no review state, wait, pending plan, check that needs the
	// owner or is done, or progress reported done); false for no such task.
	Task(ctx context.Context, rec db.TodoRecoveryState) (string, bool, error)
	// TaskNow is Task on the to-do book as it is now.
	TaskNow(rec db.TodoRecoveryState) (string, bool)
	// SessionUnresolvedApproval says whether session c has an unresolved approval or owner interaction
	// (Service.sessionUnresolvedApproval).
	SessionUnresolvedApproval(c proto.Session) bool
	// SessionReceipt says whether the input to sent with its id landed in the session's recent turns
	// (Service.todoSessionReceipt).
	SessionReceipt(ctx context.Context, to todoruntime.Transport) (bool, error)
	// ReportToSupervisor queues the supervisor's wake for rec's interrupted task in the to-do Outbox
	// (Service.enqueueTodoWake).
	ReportToSupervisor(ctx context.Context, rec db.TodoRecoveryState) error
	// ResumeStopped resumes session on machine with prompt (its send params) when it is a stopped Agent, for the task in
	// conversation origin, and says whether it was one: an unreachable computer or a resume that is not allowed is not
	// sent (Service.resumeAndSend).
	ResumeStopped(ctx context.Context, origin string, machine string, session proto.Session, params map[string]any, prompt string) (bool, error)
}

// Component is the restart recovery on a Host. It holds no mutable state of its own: the checkpoints are the store's,
// and the tasks, asks, start claims and sessions are read through the Host and direct collaborators at each call.
type Component struct {
	host           Host
	startClaims    *taskapp.StartClaims
	bootEpoch      func() string
	liveSendWait   func() time.Duration
	appendFeedOnce func(ctx context.Context, id, conversation, kind, ref string, body any) (bool, error)
	openAsks       func(context.Context) map[string]bool
}

// New is the restart recovery on h with optional direct collaborators.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
