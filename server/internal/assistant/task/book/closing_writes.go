package book

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// closing_writes.go owns the last write boundaries moved out of the assistant root: concerns, reopen rollback,
// inbox creation, terminal authorization, topic follow-up checkpoints and plan takeover runs. Each operation holds
// the book write lock (W) across its store transaction and row publication; root keeps the business callbacks and
// runs its notifications after the boundary is released.

// ---- concerns report ----

type concernReportStore interface {
	ReportConcern(ctx context.Context, r db.TodoDecisionRow, reason string) (*db.TodoRow, bool, error)
}

// ReportConcern writes the reported decision and closes the concern in one store write, then publishes the stored
// row under W. The returned effects carry the row keys the root announces after the lock; closed is the store's
// close flag. A row deleted before publication comes back as db.ErrTodoNotFound.
func (b *Book) ReportConcern(ctx context.Context, decision db.TodoDecisionRow, summary string, store concernReportStore) (RowEffects, bool, error) {
	if store == nil {
		return RowEffects{}, false, errors.New("concerns need the hub's database")
	}
	b.writing.Lock()
	defer b.writing.Unlock()
	stored, closed, err := store.ReportConcern(ctx, decision, summary)
	if err != nil {
		return RowEffects{}, false, err
	}
	effects, applied := b.publishMark(decision.TodoID, *stored)
	if !applied {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	return effects, closed, nil
}

// ---- reopen rollback ----

type reopenTodoStore interface {
	FailTodo(ctx context.Context, id, startError string, at time.Time, runs ...*db.TodoRun) (*db.TodoRow, error)
	EditTodo(ctx context.Context, id string, e db.TodoEdit, at time.Time) (*db.TodoRow, error)
	SetTodoSomeday(ctx context.Context, id string, until *time.Time) (*db.TodoRow, error)
}

// RollbackReopen undoes a controlled reopen after a failed resume send: a failed start is written back through
// FailTodo with the Someday mark PutBack, otherwise the row is edited back to its previous done state. With no store
// the previous snapshot is published from memory. Store errors are logged and leave the row unchanged, as before.
// The returned effects are zero when nothing was published.
func (b *Book) RollbackReopen(ctx context.Context, prev Todo, doneAt time.Time, store reopenTodoStore) RowEffects {
	b.writing.Lock()
	defer b.writing.Unlock()
	if store != nil {
		var row *db.TodoRow
		var err error
		if prev.StartError != "" {
			cur, _ := b.ensureResident(ctx, prev.ID)
			putBack := b.marks.PutBack(ctx, store, b.logf, cur.SomedayUntil, prev.SomedayUntil)
			row, err = putBack(store.FailTodo(ctx, prev.ID, prev.StartError, doneAt))
		} else {
			done, reason := true, prev.DoneReason
			row, err = store.EditTodo(ctx, prev.ID, db.TodoEdit{Done: &done, DoneReason: &reason}, doneAt)
		}
		if err != nil {
			b.logf("resume todo %s: rollback reopen: %v", prev.ID, err)
			return RowEffects{}
		}
		if row != nil {
			effects, applied := b.publishMark(prev.ID, *row)
			if applied {
				return effects
			}
		}
		return RowEffects{}
	}
	row := RowFromTodo(prev)
	effects, applied := b.publishMark(prev.ID, row)
	if applied {
		return effects
	}
	return RowEffects{}
}

func (b *Book) logf(format string, args ...any) {
	if b.cfg.logf != nil {
		b.cfg.logf(format, args...)
	}
}

// ---- inbox creation from an inbox item ----

// ErrOwnerPromiseCovered tells the root to map the covered-promise refusal onto its localized error. The book itself
// never renders user-facing strings.
var ErrOwnerPromiseCovered = errors.New("owner promise already covered")

type personalTodoCreator interface {
	CreatePersonalTodo(ctx context.Context, row db.TodoRow, details *db.PersonalTodoFieldsEdit) error
}

// CreateFromInboxRequest is the one inbox-to-todo write boundary. PrepareRow resolves creation direction in the root;
// Covered rechecks owner-promise coverage against the root inbox sources while W is held.
type CreateFromInboxRequest struct {
	row        db.TodoRow
	fields     *db.PersonalTodoFieldsEdit
	promise    *connectorwire.OwnerPromise
	message    string
	personal   personalTodoCreator
	prepareRow func(context.Context, *db.TodoRow)
	covered    func() bool
}

// CreateFromInbox files the personal to-do for an inbox row under W. A repeated promise tap returns the existing
// stable-id row with created=false; a covered promise returns ErrOwnerPromiseCovered. created is true only after the
// row was stored and published.
func (b *Book) CreateFromInbox(ctx context.Context, req CreateFromInboxRequest) (Todo, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	row := req.row
	inboxID := row.InboxItem
	if req.promise != nil {
		digest := sha256.Sum256([]byte("owner-promise-todo\n" + inboxID))
		row.ID = fmt.Sprintf("todo_%x", digest[:8])
		if existing, ok := b.ensureResident(ctx, row.ID); ok && existing.InboxItem == inboxID {
			return existing, false, nil
		}
		if req.covered != nil && req.covered() {
			return Todo{}, false, ErrOwnerPromiseCovered
		}
	}

	if req.personal != nil {
		if req.prepareRow != nil {
			req.prepareRow(ctx, &row)
		}
		if err := req.personal.CreatePersonalTodo(ctx, row, req.fields); err != nil {
			return Todo{}, false, err
		}
		return b.AddRow(ctx, row), true, nil
	}

	stored, err := b.createSharedRowLocked(ctx, row, req.prepareRow)
	if err != nil {
		return Todo{}, false, err
	}
	return b.AddRow(ctx, stored), true, nil
}

// createSharedRowLocked mirrors Book.Create's store sequence for a row that already owns W and carries no topology
// links (an inbox personal to-do). The write lock and idle fence stay with the caller; the row is validated, given
// lifecycle defaults and stored through the shared store.
func (b *Book) createSharedRowLocked(ctx context.Context, row db.TodoRow, prepareRow func(context.Context, *db.TodoRow)) (db.TodoRow, error) {
	if err := db.ValidateTodoAudience(row.Audience); err != nil {
		return row, err
	}
	if err := db.ValidateTodoItemType(row.ItemType); err != nil {
		return row, err
	}
	st := b.storeAny()
	row = lifecycle.CreationDefaults(ctx, settingsReader(b.storeParts()), row, row.LifecycleProtected)
	if prepareRow != nil {
		prepareRow(ctx, &row)
	}
	if store, ok := st.(todoCreateStore); ok {
		if err := store.CreateTodo(ctx, row); err != nil {
			return row, err
		}
	}
	return row, nil
}

// ---- terminal cleanup authorization ----

// TerminalTarget is the pane identity a terminal cleanup request names.
type TerminalTarget struct {
	machine  string
	terminal devicewire.TaskTerminal
}

// TerminalPlanTask is the plan-task facts revalidated inside the plan edit transaction.
type TerminalPlanTask struct {
	id               string
	closeTabOnAccept bool
	cleanup          string
	target           TerminalTarget
	authorized       bool
}

// NewTerminalTarget builds the observed pane identity for terminal authorization.
func NewTerminalTarget(machine string, terminal devicewire.TaskTerminal) TerminalTarget {
	return TerminalTarget{machine: machine, terminal: terminal}
}

// NewTerminalPlanTask builds the freshly stored plan facts the authorization predicate revalidates.
func NewTerminalPlanTask(id string, closeTabOnAccept bool, cleanup string, target TerminalTarget, authorized bool) TerminalPlanTask {
	return TerminalPlanTask{id: id, closeTabOnAccept: closeTabOnAccept, cleanup: cleanup, target: target, authorized: authorized}
}

// TerminalPlanEditor runs the root-owned plan edit with the plan's existing edit key. The authorize predicate is
// evaluated against the freshly stored task inside Plans.EditTask's change closure; returning true consumes the
// authorization on that task.
type TerminalPlanEditor func(ctx context.Context, planID string, index int, authorize func(TerminalPlanTask) bool) error

// TerminalAuthorizeRequest carries the request and the root-owned plan/activity collaborators for one terminal
// authorization write.
type TerminalAuthorizeRequest struct {
	machine        string
	close          devicewire.TaskTerminalCloseRequest
	planID         string
	index          int
	editPlan       TerminalPlanEditor
	activityReason func(machine, session string, now time.Time) string
}

// AuthorizeTerminal consumes the terminal cleanup authorization under W. The plan edit runs with the same plan edit
// key as every other task patch and revalidates the task, the book's accepted row ownership and the live activity
// snapshot inside the edit closure. It returns err == nil && authorized, exactly as the previous root implementation.
func (b *Book) AuthorizeTerminal(ctx context.Context, req TerminalAuthorizeRequest) bool {
	b.writing.Lock()
	defer b.writing.Unlock()
	target := TerminalTarget{machine: req.machine, terminal: req.close.Terminal}
	authorized := false
	err := req.editPlan(ctx, req.planID, req.index, func(pt TerminalPlanTask) bool {
		if pt.id != req.close.TodoID || !pt.closeTabOnAccept || pt.cleanup != devicewire.TaskTerminalPending ||
			pt.target != target || pt.authorized {
			return false
		}
		if !b.TerminalOwned(req.close.TodoID, req.close.AcceptedAt, req.machine, req.close.Terminal.SessionID) {
			return false
		}
		if req.activityReason(req.machine, req.close.Terminal.SessionID, time.Now()) != "" {
			return false
		}
		authorized = true
		return true
	})
	return err == nil && authorized
}

// ---- topic follow-up checkpoint ----

// TopicFollowupPending is the latest unhandled Lark topic message checkpoint.
type TopicFollowupPending struct {
	message        connectorwire.LarkReplyMessage
	agentSent      bool
	supervisorTold bool
}

func NewTopicFollowupPending(message connectorwire.LarkReplyMessage) *TopicFollowupPending {
	return &TopicFollowupPending{message: message}
}
func (p *TopicFollowupPending) Message() connectorwire.LarkReplyMessage { return p.message }
func (p *TopicFollowupPending) AgentSent() bool                         { return p.agentSent }
func (p *TopicFollowupPending) SupervisorTold() bool                    { return p.supervisorTold }
func (p *TopicFollowupPending) MarkAgentSent()                          { p.agentSent = true }
func (p *TopicFollowupPending) MarkSupervisorTold()                     { p.supervisorTold = true }
func (p *TopicFollowupPending) ResetSupervisorTold()                    { p.supervisorTold = false }

type topicFollowupPendingWire struct {
	Message        connectorwire.LarkReplyMessage `json:"message"`
	AgentSent      bool                           `json:"agent_sent,omitempty"`
	SupervisorTold bool                           `json:"supervisor_told,omitempty"`
}

func (p TopicFollowupPending) MarshalJSON() ([]byte, error) {
	return json.Marshal(topicFollowupPendingWire{Message: p.message, AgentSent: p.agentSent, SupervisorTold: p.supervisorTold})
}
func (p *TopicFollowupPending) UnmarshalJSON(data []byte) error {
	var w topicFollowupPendingWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	p.message, p.agentSent, p.supervisorTold = w.Message, w.AgentSent, w.SupervisorTold
	return nil
}

// TopicFollowupState is the bounded checkpoint stored on a topic-bound to-do thread.
type TopicFollowupState struct {
	since    time.Time
	identity connectorwire.LarkTopicIdentity
	// seen is nil until a successful read has established the message IDs at since.
	seen    []string
	pending *TopicFollowupPending
}

func (s TopicFollowupState) Since() time.Time                               { return s.since }
func (s TopicFollowupState) Identity() connectorwire.LarkTopicIdentity      { return s.identity }
func (s TopicFollowupState) Seen() []string                                 { return s.seen }
func (s TopicFollowupState) HasSeen() bool                                  { return s.seen != nil }
func (s TopicFollowupState) Pending() *TopicFollowupPending                 { return s.pending }
func (s *TopicFollowupState) ResetAt(at time.Time)                          { s.since, s.seen, s.pending = at, nil, nil }
func (s *TopicFollowupState) SetIdentity(v connectorwire.LarkTopicIdentity) { s.identity = v }
func (s *TopicFollowupState) SetSince(v time.Time)                          { s.since = v }
func (s *TopicFollowupState) SetSeen(v []string)                            { s.seen = v }
func (s *TopicFollowupState) AppendSeen(id string)                          { s.seen = append(s.seen, id) }
func (s *TopicFollowupState) SetPending(p *TopicFollowupPending)            { s.pending = p }
func (s *TopicFollowupState) ClearPending()                                 { s.pending = nil }

type topicFollowupStateWire struct {
	Since    time.Time                       `json:"since"`
	Identity connectorwire.LarkTopicIdentity `json:"identity"`
	Seen     []string                        `json:"seen"`
	Pending  *TopicFollowupPending           `json:"pending,omitempty"`
}

func (s TopicFollowupState) MarshalJSON() ([]byte, error) {
	return json.Marshal(topicFollowupStateWire{Since: s.since, Identity: s.identity, Seen: s.seen, Pending: s.pending})
}
func (s *TopicFollowupState) UnmarshalJSON(data []byte) error {
	var w topicFollowupStateWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	s.since, s.identity, s.seen, s.pending = w.Since, w.Identity, w.Seen, w.Pending
	return nil
}

type topicFollowupSaver interface {
	SaveTodoThreadFollowups(ctx context.Context, id string, before, next json.RawMessage) (json.RawMessage, bool, error)
}

// SaveTopicFollowups persists the checkpoint while the to-do is still the same open, same thread and same reopen
// generation. The state is marshaled under W after the recheck; the store's CAS result is returned unchanged.
func (b *Book) SaveTopicFollowups(ctx context.Context, t Todo, raw json.RawMessage, state TopicFollowupState, store topicFollowupSaver) (json.RawMessage, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if !b.topicStillOpen(ctx, t) {
		return nil, false, nil
	}
	next, err := json.Marshal(state)
	if err != nil {
		return nil, false, err
	}
	if store == nil {
		return nil, false, errors.New("topic follow-ups need the hub's database")
	}
	return store.SaveTodoThreadFollowups(ctx, t.ID, raw, next)
}

func (b *Book) topicStillOpen(ctx context.Context, t Todo) bool {
	cur, ok := b.ensureResident(ctx, t.ID)
	if !ok || cur.DoneAt != nil || cur.Cancelled() || cur.Thread == nil || t.Thread == nil ||
		!sameThread(*cur.Thread, *t.Thread) {
		return false
	}
	if cur.ReopenedAt == nil && t.ReopenedAt == nil {
		return true
	}
	if cur.ReopenedAt == nil || t.ReopenedAt == nil {
		return false
	}
	return cur.ReopenedAt.Equal(*t.ReopenedAt)
}

// ---- plan takeover run ----

// TakeTodoRun takes a to-do the just-started plan has taken over: the store write queues/claims its run and clears
// Someday/external wait in one transaction; without a store the row is edited in memory. The published effects and the
// run the store returned are given back to the root, which assigns the plan task's run and announces the change after
// the lock.
func (b *Book) TakeTodoRun(ctx context.Context, id string, restart bool, expected *db.TodoRun, store any) (RowEffects, *db.TodoRun, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if _, ok := b.ensureResident(ctx, id); !ok {
		return RowEffects{}, nil, false, db.ErrTodoNotFound
	}
	var row *db.TodoRow
	var run *db.TodoRun
	if store != nil {
		r, rr, err := taskapp.TakeTodoRun(ctx, store, id, restart, expected)
		if err != nil {
			return RowEffects{}, nil, false, err
		}
		row, run = r, rr
	} else {
		cur, _ := b.Now(id)
		r := RowFromTodo(cur)
		r.SomedayUntil = nil
		r.EndExternalWait()
		row = &r
	}
	effects, applied := b.publishMark(id, *row)
	if !applied {
		return RowEffects{}, run, false, db.ErrTodoNotFound
	}
	return effects, run, true, nil
}

// ensureResident warms the read window for id and returns its detached resident row. A warm failure is
// ignored: the row may still be resident.
func (b *Book) ensureResident(ctx context.Context, id string) (Todo, bool) {
	_ = b.Ensure(ctx, id)
	return b.Resident(id)
}

// WithActivityReason sets ActivityReason on a new TerminalAuthorizeRequest.
func WithTerminalAuthorizeRequestActivityReason(v func(machine, session string, now time.Time) string) func(*TerminalAuthorizeRequest) {
	return func(o *TerminalAuthorizeRequest) { o.activityReason = v }
}

// WithClose sets Close on a new TerminalAuthorizeRequest.
func WithTerminalAuthorizeRequestClose(v devicewire.TaskTerminalCloseRequest) func(*TerminalAuthorizeRequest) {
	return func(o *TerminalAuthorizeRequest) { o.close = v }
}

// WithEditPlan sets EditPlan on a new TerminalAuthorizeRequest.
func WithTerminalAuthorizeRequestEditPlan(v TerminalPlanEditor) func(*TerminalAuthorizeRequest) {
	return func(o *TerminalAuthorizeRequest) { o.editPlan = v }
}

// WithIndex sets Index on a new TerminalAuthorizeRequest.
func WithTerminalAuthorizeRequestIndex(v int) func(*TerminalAuthorizeRequest) {
	return func(o *TerminalAuthorizeRequest) { o.index = v }
}

// WithMachine sets Machine on a new TerminalAuthorizeRequest.
func WithTerminalAuthorizeRequestMachine(v string) func(*TerminalAuthorizeRequest) {
	return func(o *TerminalAuthorizeRequest) { o.machine = v }
}

// WithPlanID sets PlanID on a new TerminalAuthorizeRequest.
func WithTerminalAuthorizeRequestPlanID(v string) func(*TerminalAuthorizeRequest) {
	return func(o *TerminalAuthorizeRequest) { o.planID = v }
}

// NewTerminalAuthorizeRequest builds a TerminalAuthorizeRequest request with explicit options.
func NewTerminalAuthorizeRequest(opts ...func(*TerminalAuthorizeRequest)) TerminalAuthorizeRequest {
	var v TerminalAuthorizeRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithCovered sets Covered on a new CreateFromInboxRequest.
func WithCreateFromInboxRequestCovered(v func() bool) func(*CreateFromInboxRequest) {
	return func(o *CreateFromInboxRequest) { o.covered = v }
}

// WithFields sets Fields on a new CreateFromInboxRequest.
func WithCreateFromInboxRequestFields(v *db.PersonalTodoFieldsEdit) func(*CreateFromInboxRequest) {
	return func(o *CreateFromInboxRequest) { o.fields = v }
}

// WithMessage sets Message on a new CreateFromInboxRequest.
func WithCreateFromInboxRequestMessage(v string) func(*CreateFromInboxRequest) {
	return func(o *CreateFromInboxRequest) { o.message = v }
}

// WithPersonal sets Personal on a new CreateFromInboxRequest.
func WithCreateFromInboxRequestPersonal(v personalTodoCreator) func(*CreateFromInboxRequest) {
	return func(o *CreateFromInboxRequest) { o.personal = v }
}

// WithPrepareRow sets PrepareRow on a new CreateFromInboxRequest.
func WithCreateFromInboxRequestPrepareRow(v func(context.Context, *db.TodoRow)) func(*CreateFromInboxRequest) {
	return func(o *CreateFromInboxRequest) { o.prepareRow = v }
}

// WithPromise sets Promise on a new CreateFromInboxRequest.
func WithCreateFromInboxRequestPromise(v *connectorwire.OwnerPromise) func(*CreateFromInboxRequest) {
	return func(o *CreateFromInboxRequest) { o.promise = v }
}

// WithRow sets Row on a new CreateFromInboxRequest.
func WithCreateFromInboxRequestRow(v db.TodoRow) func(*CreateFromInboxRequest) {
	return func(o *CreateFromInboxRequest) { o.row = v }
}

// NewCreateFromInboxRequest builds a CreateFromInboxRequest request with explicit options.
func NewCreateFromInboxRequest(opts ...func(*CreateFromInboxRequest)) CreateFromInboxRequest {
	var v CreateFromInboxRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}
