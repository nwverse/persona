package inboxlink

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/replyflow"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host supplies the assistant facts and side effects that stay with the root Service. The bridge owns inbox-side
// candidate checks, receipts, item writes and the sequence of a forward; the host performs only another owner's
// operations.
type Host interface {
	ForwardEnabled(ctx context.Context) bool
	IDAllowed(ctx context.Context, itemID string) (bool, error)
	LoadIndex(ctx context.Context) (*Index, error)
	StalePR(ctx context.Context, it record.InboxItem, todo todobook.Todo, url string, mode StalePRMode) (blocked bool, handledDeployment *Delivery)
	ObserveCI(ctx context.Context, it record.InboxItem, candidate Candidate) bool
	// BoundAgent finds the to-do's latest bound session. With a target it first requires the target's computer to be
	// reachable, and returns that computer as read then, for ResumeAgent.
	BoundAgent(ctx context.Context, todo todobook.Todo, targetMachineID, targetSessionID string) (found bool, session proto.Session, target assistantwire.Device, reason string, unreachable bool)
	Supervisor(ctx context.Context, todo todobook.Todo) (machineID, conversationID string, reporterStopped bool)
	BudgetForward(ctx context.Context, machineID, sessionID, key string, it record.InboxItem, canonicalURL, envelope string) (string, error)
	SendAgent(ctx context.Context, machineID, sessionID, text, clientMsgID string) (unknown bool, err error)
	// ResumeAgent resumes the stopped session on the caller's to-do snapshot, checking after the resume policy and right
	// before the send that the to-do still owns the session.
	ResumeAgent(ctx context.Context, todo todobook.Todo, device assistantwire.Device, session proto.Session, url, text, clientMsgID string, check func() bool) error
	RelayNotice(ctx context.Context, phase RelayPhase, task todobook.Todo, machineID, conversationID, onceID, url, reason, body string, check func() bool) (accepted bool, failReason string, ambiguous, coalesced bool)
	QueueWake(ctx context.Context, kind WakeKind, signal supervisequeue.Signal) (enqueued bool, err error)
	AppendAudit(ctx context.Context, kind AuditKind, conversation, ref, id string, body map[string]string, at time.Time) error
	CreateFromInbox(ctx context.Context, source, inboxID, title, notes, message string, plan db.TodoEdit, fields db.PersonalTodoFieldsEdit, promise *connectorwire.OwnerPromise) (todobook.Todo, bool, error)
	EditSource(ctx context.Context, todoID, source string) error
	RemoveTodo(ctx context.Context, todoID string, mode RemoveMode) error
	FileItems(ctx context.Context, action string, targets []ledger.BulkTarget, filter *inboxreconcile.BulkFilter, asOf, now time.Time, todoOf map[string]string, undoArchives ...map[string]string) FileResult
	Logf(format string, args ...any)
}

// Delivery is the outcome of one forward attempt.
type Delivery struct {
	status       string
	machineID    string
	sessionID    string
	clientMsgID  string
	wasResume    bool
	reason       string
	commitLedger bool
	uncertain    bool
	coalesced    bool
}

// NewDelivery constructs a forward outcome.
func NewDelivery(status, machineID, sessionID, clientMsgID, reason string, commitLedger, uncertain, coalesced, wasResume bool) Delivery {
	return Delivery{status: status, machineID: machineID, sessionID: sessionID, clientMsgID: clientMsgID, reason: reason,
		commitLedger: commitLedger, uncertain: uncertain, coalesced: coalesced, wasResume: wasResume}
}

func (d Delivery) Status() string      { return d.status }
func (d Delivery) MachineID() string   { return d.machineID }
func (d Delivery) SessionID() string   { return d.sessionID }
func (d Delivery) ClientMsgID() string { return d.clientMsgID }
func (d Delivery) WasResume() bool     { return d.wasResume }
func (d Delivery) Reason() string      { return d.reason }
func (d Delivery) CommitLedger() bool  { return d.commitLedger }
func (d Delivery) Uncertain() bool     { return d.uncertain }
func (d Delivery) Coalesced() bool     { return d.coalesced }

// FileResult is the filing result in detached values.
type FileResult struct {
	changed   []record.InboxItem
	unchanged []string
	skipped   []FileSkip
	failed    []string
}

// FileSkip says why an item was not filed.
type FileSkip struct {
	id     string
	reason string
}

// NewFileResult builds a detached filing result for the root adapter.
func NewFileResult(changed []record.InboxItem, unchanged, failed []string, skipped []FileSkip) FileResult {
	return FileResult{changed: changed, unchanged: unchanged, failed: failed, skipped: skipped}
}

// NewFileSkip builds a skipped target.
func NewFileSkip(id, reason string) FileSkip { return FileSkip{id: id, reason: reason} }

func (r FileResult) Changed() []record.InboxItem { return r.changed }
func (r FileResult) Unchanged() []string         { return r.unchanged }
func (r FileResult) Failed() []string            { return r.failed }
func (r FileResult) Skipped() []FileSkip         { return r.skipped }
func (s FileSkip) ID() string                    { return s.id }
func (s FileSkip) Reason() string                { return s.reason }

// Bridge runs the deterministic inbox-to-task flow over the existing ledger and forward receipt ledger.
type Bridge struct {
	book     *todobook.Book
	store    platform.Store
	links    *Linker
	receipts *ForwardLedger
	sources  ExternalReserver
	events   InboxEventRemover
	host     Host
}

// ExternalReserver reserves an external source receipt before legacy forwarding.
type ExternalReserver interface {
	ReserveLegacyExternalInbox(ctx context.Context, it record.InboxItem, todoID string) (func(context.Context) error, bool, error)
}

// New binds the bridge to the task book, inbox linker, forward receipts and root host.
func New(book *todobook.Book, store platform.Store, links *Linker, receipts *ForwardLedger, sources ExternalReserver, events InboxEventRemover, host Host) *Bridge {
	return &Bridge{book: book, store: store, links: links, receipts: receipts, sources: sources, events: events, host: host}
}

// ClientID is the stable idempotency key for a direct agent send.
func ClientID(itemID, todoID, last string) string {
	return replyflow.NamedClientID("inbox-todo-forward\n" + itemID + "\n" + todoID + "\n" + last)
}

// FallbackClientID is the stable idempotency key for supervisor fallback.
func FallbackClientID(itemID, todoID, last string) string {
	return replyflow.NamedClientID("inbox-todo-forward-fallback\n" + itemID + "\n" + todoID + "\n" + last)
}
