package book

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ledgerStore is the durable supervision ledger writer used by one named commit.
type ledgerStore = roundbind.SupervisionStore

// LedgerResult is the detached result of one supervision-ledger commit.
type LedgerResult struct {
	ledger              Supervision
	applied             bool
	progress            taskapp.TerminalEvent
	clearedStartFailure bool
	roundOpened         bool
	before              Todo
}

type ledgerTx struct {
	b         *Book
	ctx       context.Context
	id        string
	at        time.Time
	t         Todo
	v         *Supervision
	sg        db.TodoSupervisionGuard
	direction *string
	priorAt   time.Time
	before    string
	parkedAt  time.Time
	park      *TaskReview
	persisted bool
	revision  *int64
	store     ledgerStore
	writeHeld bool
	lent      bool // the caller holds the locks and keeps them
	committed bool
}

func (b *Book) beginLedger(ctx context.Context, id string, at time.Time, sg db.TodoSupervisionGuard, store ledgerStore, persisted, takeWrite bool) (*ledgerTx, error) {
	if takeWrite {
		b.writing.Lock()
	}
	b.reviewWriting.Lock()
	tx, err := b.beginLedgerHeld(ctx, id, at, sg, store, persisted)
	if err != nil {
		b.reviewWriting.Unlock()
		if takeWrite {
			b.writing.Unlock()
		}
		return nil, err
	}
	tx.writeHeld, tx.lent = takeWrite, false
	return tx, nil
}

// beginLedgerHeld is beginLedger for a caller that already holds the write and review locks across several commits. The
// transaction leaves both locked.
func (b *Book) beginLedgerHeld(ctx context.Context, id string, at time.Time, sg db.TodoSupervisionGuard, store ledgerStore, persisted bool) (*ledgerTx, error) {
	if err := b.Warm(ctx, id); err != nil {
		return nil, err
	}
	t, ok := b.Now(id)
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	v := t.Supervision.Clone()
	if v == nil {
		v = (&Supervision{}).Clone()
	}
	pgLedger := store != nil && persisted
	if sg.ExternalRun != nil && persisted && store == nil {
		return nil, errors.New("to-do supervision store unavailable")
	}
	var direction *string
	if !sg.DirectionIfEmpty || t.DirectionID == "" {
		direction = sg.DirectionID
	}
	tx := &ledgerTx{
		b: b, ctx: ctx, id: id, at: at, t: t, v: v, sg: sg, direction: direction,
		priorAt: v.UpdatedAt, before: v.State, store: store, persisted: pgLedger,
		lent: true,
	}
	if p := v.Parking(); p != nil {
		tx.parkedAt = p.At
		tx.park = v.Parking()
	}
	return tx, nil
}

func (tx *ledgerTx) releaseLedger(committed bool) {
	if tx.committed {
		return
	}
	tx.committed = true
	if tx.lent {
		return
	}
	tx.b.reviewWriting.Unlock()
	if tx.writeHeld {
		tx.b.writing.Unlock()
	}
}

func (tx *ledgerTx) abort() {
	tx.releaseLedger(false)
}

func (tx *ledgerTx) commitChanged() (LedgerResult, error) {
	tx.finalize()
	if err := tx.save(); err != nil {
		tx.abort()
		return LedgerResult{}, err
	}
	return tx.publish()
}

// commitResult is commitChanged for an operation that says whether the ledger changed: a refused save changed nothing.
func (tx *ledgerTx) commitResult() (LedgerResult, bool, error) {
	out, err := tx.commitChanged()
	return out, err == nil, err
}

// finalize applies the common ledger clock, parking and criterion rules before persistence.
func (tx *ledgerTx) finalize() {
	v := tx.v
	t := tx.t
	v.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	v.UpdatedAt = tx.at.UTC()
	if v.State == ReviewPending && len(v.Reviews) > 0 {
		if p := &v.Reviews[len(v.Reviews)-1]; p.AgentWait != nil && p.AgentWait.Outcome == "" && !AgentWaitConditionMet(t, p) {
			v.State = ReviewParked
			v.PendingSince = nil
		}
	}
	if p := v.Parking(); !tx.parkedAt.IsZero() && (p == nil || !p.At.Equal(tx.parkedAt)) {
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			r := &v.Reviews[i]
			if r.Verdict == ReviewParked && r.At.Equal(tx.parkedAt) {
				r.ParkEndedAt = v.UpdatedAt
				if i+1 < len(v.Reviews) {
					r.ParkEndedAt = v.Reviews[i+1].At
					if r.AgentWait != nil && taskapp.FenceSupersededAgentWait(r.AgentWait.Outcome, r.AgentWait.WakeSentAt, r.Until, r.ParkEndedAt) {
						r.WatchStopped, r.AgentWait.Outcome, r.AgentWait.WakeSentAt = true, AgentWaitCancelled, r.ParkEndedAt
					}
				}
				break
			}
		}
	}
	v.PendingSince = taskapp.PendingSince(tx.before, v.State, v.PendingSince, v.UpdatedAt)
	if tx.park != nil && v.State == ReviewPending && !tx.park.DeployObservation.CheckedAt.IsZero() {
		tx.park.DeployObservation.PendingSince = v.UpdatedAt.Truncate(time.Microsecond)
	}
	v.CardlessToldAt = taskapp.CardlessToldSince(tx.before, v.State, v.CardlessToldAt)
	if tx.park != nil && v.State == ReviewPending && tx.park.ExternalPR != nil && tx.park.ExternalPR.Wakes(tx.park) {
		tx.park.ExternalPR.PendingSince = v.UpdatedAt.Truncate(time.Microsecond)
	}
	tx.sg.ClearStartFailureAt = taskapp.ClearStartFailureForState(tx.sg.ClearStartFailureAt, v.State)
	if v.State == ReviewRework && (t.Supervision == nil || t.Supervision.Round != v.Round) {
		tx.b.cancelRework(tx.id)
	}
}

// supervisionRevision reads the committed row revision after the ledger transaction and before the book lock.
func (b *Book) supervisionRevision(ctx context.Context, id string) *int64 {
	st, ok := b.storeAny().(records.SupervisionTodos)
	if !ok {
		return nil
	}
	return records.SupervisionRevision(ctx, st, id)
}

func (tx *ledgerTx) save() error {
	if !tx.persisted {
		return nil
	}
	row := tx.v.Row(tx.id)
	row.StateGuard = tx.sg
	row.StateGuard.PriorAt, row.StateGuard.DirectionID = &tx.priorAt, tx.direction
	if err := records.SaveReviews(tx.ctx, tx.store, row, &tx.v.Reviews); err != nil {
		tx.b.noteSupervisionConflict(tx.ctx, tx.id, tx.store, err)
		return err
	}
	tx.revision = tx.b.supervisionRevision(tx.ctx, tx.id)
	return nil
}

func (tx *ledgerTx) publish() (LedgerResult, error) {
	b := tx.b
	clearedFailedStart := false
	b.mu.Lock()
	cur := b.rows[tx.id]
	if cur != nil {
		if tx.sg.CoveredByTarget != "" {
			if !tx.persisted {
				target := b.rows[tx.sg.CoveredByTarget]
				if target == nil || target.DoneAt != nil || target.Cancelled() || target.StartError != "" ||
					(tx.sg.CoveredByScope != nil && tx.sg.CoveredByScope.Fingerprint != "" && tx.sg.CoveredByScope.Fingerprint != coveredByScopeFingerprint(*target)) ||
					(tx.sg.CoveredByScope != nil && tx.sg.CoveredByScope.RequireActiveAgent && !TodoHasActiveAgent(*target)) {
					b.unlockMutated()
					tx.releaseLedger(false)
					return LedgerResult{}, db.ErrTodoCoveredByChanged
				}
			}
			cur.CoveredBy = tx.sg.CoveredByTarget
		}
		if tx.sg.ClearStartFailureAt != nil && cur.FailedStart() {
			if taskapp.SameFailureMoment(cur.DoneAt, tx.sg.ClearStartFailureAt) {
				clearedFailedStart = true
				b.applyStartFailureLocked(cur, nil, "", tx.at.UTC(), 0)
			} else if !tx.persisted {
				b.unlockMutated()
				tx.releaseLedger(false)
				return LedgerResult{}, db.ErrTodoStateConflict
			}
		}
		cur.PublishSupervision(tx.v, tx.sg, tx.direction, tx.revision, tx.at.UTC())
	}
	b.unlockMutated(tx.id)
	after := tx.t
	after.Supervision = tx.v
	roundOpened := roundbind.RoundOpened(RoundOpens(after)).After(roundbind.RoundOpened(RoundOpens(tx.t)))
	ev := supervisionProgressEvent(tx.t, tx.before, *tx.v)
	tx.releaseLedger(true)
	return LedgerResult{
		ledger: *tx.v, applied: true, progress: ev, clearedStartFailure: clearedFailedStart,
		roundOpened: roundOpened, before: tx.t,
	}, nil
}

// supervisionProgressEvent is the detached progress event for one ledger commit.
func supervisionProgressEvent(t Todo, beforeState string, v Supervision) taskapp.TerminalEvent {
	if t.DoneAt != nil || t.Cancelled() || t.ItemType == db.ItemTypePersonal || t.IsConcern() || isAskTodo(t.ID) {
		return taskapp.TerminalEvent{}
	}
	var parkedReason, headline, reason, note, link string
	if p := v.ParkedOf(); p != nil {
		parkedReason = p.Reason
	}
	if n := len(v.Reviews); n > 0 {
		r := v.Reviews[n-1]
		headline, reason, note, link = r.Headline, r.Reason, r.Note, r.Link
	}
	summary := taskapp.SupervisionProgressSummary(v.State, parkedReason, headline, reason, note, link)
	return taskapp.SupervisionProgressEvent(t.ID, t.Title, t.InboxItem, beforeState, v.State, summary, v.UpdatedAt)
}

// RefreshSupervision replaces the in-memory ledger after a store conflict, preserving live progress.
// noteSupervisionConflict reloads the committed ledger while the caller still owns the review writer.
func (b *Book) noteSupervisionConflict(ctx context.Context, id string, store interface {
	ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error)
}, err error) {
	if !errors.Is(err, db.ErrTodoSupervisionChanged) || store == nil || !b.RefreshSupervision(ctx, id, store) {
		return
	}
	if b.cfg.onSupervisionRefreshed != nil {
		b.cfg.onSupervisionRefreshed(ctx, id)
	}
}

func (b *Book) RefreshSupervision(ctx context.Context, id string, store interface {
	ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error)
}) bool {
	rows, err := store.ListTodoSupervision(ctx)
	if err != nil {
		b.cfg.logf("task %s: reload supervision: %v", id, err)
		return false
	}
	var next *Supervision
	for _, row := range rows {
		if row.TodoID == id {
			next = SupervisionFromRow(row)
			break
		}
	}
	if next == nil {
		return false
	}
	b.mu.Lock()
	cur := b.rows[id]
	if cur != nil {
		if cur.Supervision != nil {
			next.Progress = OwnCopy(cur.Supervision.Progress)
		}
		cur.Supervision = next
		cur.ResetReopenedUserCheck(time.Time{})
	}
	b.unlockMutated(id)
	return cur != nil
}

// SetLedgerProgress stores an in-memory-only report progress without writing the ledger.
func (b *Book) SetLedgerProgress(id string, p TaskProgress) bool {
	b.mu.Lock()
	defer b.unlockMutated(id)
	cur := b.rows[id]
	if cur == nil || cur.Supervision == nil {
		return false
	}
	v := cur.Supervision.Clone()
	v.Progress = &p
	cur.Supervision = v
	return true
}

// ClearDoneProgress drops a prior done report when a new turn starts.
func (b *Book) ClearDoneProgress(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.rows[id]
	if cur == nil || cur.Supervision == nil || cur.Supervision.Progress == nil || cur.Supervision.Progress.Kind != "done" {
		return false
	}
	v := cur.Supervision.Clone()
	v.Progress = nil
	cur.Supervision = v
	return true
}

// What an Agent's wait came to.
const (
	AgentWaitHit           = "hit"
	AgentWaitTimeout       = "timeout"
	AgentWaitFailed        = "failed"
	AgentWaitCancelled     = "cancelled"
	AgentWaitDeploySkipped = "deploy_skipped"
)

const (
	ReviewClosing  = "timeout_closing"
	ReviewTimedOut = "timed_out"
)

func coveredByScopeFingerprint(target Todo) string {
	var doneWhen []string
	if target.Supervision != nil {
		doneWhen = target.Supervision.DoneWhen
	}
	return db.CoveredByScopeFingerprint(target.Title, target.Notes, doneWhen)
}

func AgentWaitConditionMet(t Todo, r *TaskReview) bool {
	if r == nil || r.Evidence == nil || r.Evidence.IsScheduledRecheck() {
		return false
	}
	e := r.Evidence
	switch e.Kind {
	case "watch":
		return r.WatchObservation != nil && r.WatchObservation.Hit
	case "external_event":
		if e.Deploy != nil {
			return !r.DeployObservation.CheckedAt.IsZero()
		}
		if e.PREvent == "" && GithubIssueURL(e.URL) != "" {
			return r.ExternalIssue != nil && r.ExternalIssue.URL == e.URL && r.ExternalIssue.State == "closed"
		}
		if e.PREvent != "" && e.URL != "" {
			if o := r.ExternalPR; o != nil && o.Wakes(r) {
				switch e.PREvent {
				case "merged", "terminal", "terminal_or_review":
					if e.PREvent == "terminal_or_review" {
						return o.State == "merged" || o.State == "closed" || o.ReviewWakes(r)
					}
					return o.State == "merged" || (e.PREvent == "terminal" && o.State == "closed")
				}
			}
			if f := PrFacts(t, e.URL); f != nil {
				switch e.PREvent {
				case "merged":
					return f.State == "merged"
				case "terminal":
					return f.State == "merged" || f.State == "closed"
				}
			}
		}
	}
	return false
}

// StartSupervisionRound clears terminal review state for a new Agent round and advances the round epoch.
func (b *Book) StartSupervisionRound(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	changed := false
	v := tx.v
	if v.State == ReviewAccepted || v.State == ReviewCancelled {
		v.State, v.Round, v.StalledReworkRounds, v.Waits, v.ResumedAt = "", 0, 0, nil, nil
		changed = true
	}
	if p := v.Parking(); p != nil {
		p.WatchStopped = true
		v.State = parkwatch.EndedParkState(v.Round)
		changed = true
	}
	if v.QuietUntil != nil || v.QuietSince != nil {
		v.QuietUntil, v.QuietSince = nil, nil
		changed = true
	}
	if b.roundEpochs == nil {
		b.roundEpochs = map[string]uint64{}
	}
	b.roundEpochs[id]++
	if !changed {
		out := LedgerResult{ledger: *v}
		tx.abort()
		return out, false, nil
	}
	return tx.commitResult()
}

// RegisterAskUserWait records the owner wait raised by an ask_user interaction.
func (b *Book) RegisterAskUserWait(ctx context.Context, id, interactionID, reason string, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	work, ok := ownerwait.RegisterDecision(tx.v.Waits != nil, tx.v.State, tx.v.UpdatedAt, now, interactionID)
	if !ok {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, nil
	}
	tx.v.Waits = &OwnerWait{Work: work, At: now, Reason: ownerwait.ClipReason(reason), InteractionID: interactionID}
	return tx.commitResult()
}

// ClearAskUserWait clears the matching owner wait.
func (b *Book) ClearAskUserWait(ctx context.Context, id string, ix proto.Interaction, resolved proto.Resolution, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, now, db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	bound := ""
	if tx.v.Waits != nil {
		bound = tx.v.Waits.InteractionID
	}
	if !ownerwait.MatchesAnswer(bound, ix, resolved) {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, false, nil
	}
	tx.v.Waits = nil
	out, err := tx.commitChanged()
	return out, true, true, err
}

// RestoreParkAfterSideTurn restores a park after an unrelated side turn ended.
func (b *Book) RestoreParkAfterSideTurn(ctx context.Context, id string, now, work time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	if len(tx.v.Reviews) == 0 {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, false, nil
	}
	r := &tx.v.Reviews[len(tx.v.Reviews)-1]
	blocked := r.Verdict != ReviewParked || r.AgentWait != nil || r.Handoff != nil || r.Decided != "" || r.Reply != nil ||
		r.ExternalPR != nil && r.ExternalPR.Wakes(r) || r.ExternalIssue != nil && r.ExternalIssue.State == "closed" ||
		r.DeployObservation.HasBuild() || r.WatchObservation != nil && r.WatchObservation.Hit ||
		r.Evidence != nil && r.Evidence.WakeOn != nil && r.Evidence.WakeOn.Woke != nil
	restored, absorb := taskapp.RestoreParkAfterSideTurn(&tx.v.State, r.Until, work, now, &r.ParkEndedAt, &r.ParkRestoredAt, blocked)
	if restored {
		tx.v.ResumedAt = nil
	}
	if !restored {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, absorb, nil
	}
	out, err := tx.commitChanged()
	return out, true, absorb, err
}

// AssignSupervisor assigns the supervisor fields and optional direction guard.
func (b *Book) AssignSupervisor(ctx context.Context, id, supervisor string, doneWhen []string, expect int, onlyIfNil bool, direction string, source string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	sg := db.TodoSupervisionGuard{}
	if direction != "" {
		sg.DirectionID = &direction
		sg.DirectionIfEmpty = true
	}
	takeWrite := onlyIfNil || sg.DirectionID != nil
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), sg, store, persisted, takeWrite)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if onlyIfNil && (tx.t.Supervision != nil || tx.t.DoneAt != nil || tx.t.Cancelled()) {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, nil
	}
	if source != "" && !tx.v.Assigned() {
		tx.v.SupervisorSource = source
	}
	tx.v.Supervisor, tx.v.DoneWhen, tx.v.ExpectMinutes = supervisor, taskapp.CleanDoneWhen(doneWhen), max(0, min(expect, 24*60))
	return tx.commitResult()
}

// ActiveAutoReviewDeadlines returns the deadline of each actively running auto-review.
func (b *Book) ActiveAutoReviewDeadlines(now time.Time, fallbackTimeout time.Duration) map[string]time.Time {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out map[string]time.Time
	for id, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Supervision == nil || t.Supervision.AutoReview == nil {
			continue
		}
		a := t.Supervision.AutoReview
		if !codereview.IsActivelyRunning(a.State, a.StartedAt, a.DeadlineAt, now, fallbackTimeout) {
			continue
		}
		until := a.DeadlineAt
		if until.IsZero() {
			until = a.StartedAt.Add(fallbackTimeout)
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[id] = until
	}
	return out
}

// PruneMergedMarkers releases merged marker state using the current closed-row batch.
func (b *Book) PruneMergedMarkers(ctx context.Context) {
	b.markers.PruneMerged(ctx, b.ClosedWakeIDs)
}

// CompletedWorkerSetKey returns the completed worker fingerprint for one parent task.
func (b *Book) CompletedWorkerSetKey(parentID string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	groups := completedWorkerSets(b.rows)
	return groups[parentID].key()
}

// TaskOfAny returns the task bound to a session even after the agent was released or dismissed.
func (b *Book) TaskOfAny(machine, session string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if t == nil || t.Origin == "" || t.DoneAt != nil {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == session {
				return CopyTodo(t), true
			}
		}
	}
	return Todo{}, false
}

// IsLeaderSession reports whether a session is linked as a task leader agent.
func (b *Book) IsLeaderSession(machine, session string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == session && a.Source == sourceLeader {
				return true
			}
		}
	}
	return false
}

// LeaderSupervisor resolves the leader agent for a supervised task under the row lock.
func (b *Book) LeaderSupervisor(t Todo, machine, supervisorRef string) (lead TodoAgent, supervised, ok bool) {
	if t.Supervision == nil || t.Supervision.Supervisor == "" {
		return TodoAgent{}, false, false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	open := func(l *Todo) bool { return l != nil && l.DoneAt == nil && !l.Cancelled() }
	_, supSession, _ := parseLeaderRef(supervisorRef)
	pick := func(l *Todo, sid string, anyMachine bool) {
		if l == nil {
			return
		}
		for _, a := range l.Agents {
			if (anyMachine || a.MachineID == machine) && a.Active() && a.Source == sourceLeader &&
				(sid == "" || a.SessionID == sid) && (!ok || a.LinkedAt.After(lead.LinkedAt)) {
				lead, ok = a, true
			}
		}
	}
	for _, l := range b.rows {
		if open(l) {
			pick(l, supSession, false)
		}
	}
	if ok {
		return lead, true, true
	}
	for _, a := range t.Agents {
		if a.Source == sourceWorker && a.Via != "" && open(b.rows[a.Via]) {
			pick(b.rows[a.Via], "", true)
		}
	}
	return lead, true, ok
}

// LeaderAbove finds the leader task and its session for a worker's leader reference.
func (b *Book) LeaderAbove(machine, session string) (Todo, string, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, l := range b.rows {
		if l == nil {
			continue
		}
		for _, a := range l.Agents {
			if a.MachineID == machine && a.SessionID == session && a.Source == sourceLeader {
				return CopyTodo(l), session, true
			}
		}
	}
	return Todo{}, session, true
}

// CheckLeaderRoom counts open workers belonging to a leader reference or parent task.
func (b *Book) CheckLeaderRoom(ref, taskID string) int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	open := 0
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || (t.Supervision == nil && !containsWorkerAgent(t.Agents)) {
			continue
		}
		belongs := t.Supervision != nil && t.Supervision.Supervisor == ref
		for _, a := range t.Agents {
			belongs = belongs || a.Source == sourceWorker && a.Via == taskID && a.Active()
		}
		if belongs {
			open++
		}
	}
	return open
}

// OpenSupervisedTodos returns detached open supervised rows for rehome sweeps.
func (b *Book) OpenSupervisedTodos() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []Todo
	for _, t := range b.rows {
		if t != nil && t.DoneAt == nil && t.Supervision != nil {
			out = append(out, CopyTodo(t))
		}
	}
	return out
}

// PublishRuntimeStage indexes and applies a reported stage under the row lock.
func (b *Book) PublishRuntimeStage(id string, st stages.TodoStage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t := b.rows[id]; t != nil {
		b.indexTodoLocked(t, false)
		applyRuntime(st, t)
		t.Stage, t.StageKind, t.Delivery, t.Check = st.Stage, st.Kind, st.Delivery, st.Check
		t.PRURL, t.PRs, t.PRStatus, t.OtherPRs = st.PR, st.PRs, st.PRStatus, st.OtherPRFacts()
		b.indexTodoLocked(t, true)
	}
}

// ActiveAgentSessionKeys returns non-released session keys for one todo.
func (b *Book) ActiveAgentSessionKeys(id string) [][2]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var keys [][2]string
	if t := b.rows[id]; t != nil {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil && a.SessionID != "" {
				keys = append(keys, [2]string{a.MachineID, a.SessionID})
			}
		}
	}
	return keys
}

// RuntimeSessionZombie reports whether an external runtime wait belongs to a stale session.
func (b *Book) RuntimeSessionZombie(machine, session string, w proto.WorkState) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.loaded {
		return false
	}
	id, mapped := b.activeBySession[[2]string{machine, session}]
	if !mapped {
		return true
	}
	t := b.rows[id]
	return agentdelivery.IsZombieRuntimeExternalWait(w, t != nil && t.DoneAt == nil && t.Phase == "waiting" && t.WaitState != nil)
}

func containsWorkerAgent(agents []TodoAgent) bool {
	for _, a := range agents {
		if a.Source == sourceWorker {
			return true
		}
	}
	return false
}

type workerCompletion struct {
	incomplete bool
	accepted   []string
}

func (w workerCompletion) key() string {
	if w.incomplete || len(w.accepted) == 0 {
		return ""
	}
	slices.Sort(w.accepted)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(w.accepted, "|"))))
}

func completedWorkerSets(rows map[string]*Todo) map[string]workerCompletion {
	groups := map[string]workerCompletion{}
	for _, t := range rows {
		if t == nil {
			continue
		}
		parent := t.PartOf
		if parent == "" {
			for _, a := range t.Agents {
				if a.Source == sourceWorker && a.Via != "" {
					parent = a.Via
					break
				}
			}
		}
		if parent == "" || rows[parent] == nil || rows[parent].DoneAt != nil {
			continue
		}
		group := groups[parent]
		if t.DoneAt == nil || t.StartError != "" || t.Supervision.StateOf(*t) != ReviewAccepted {
			group.incomplete = true
		} else {
			group.accepted = append(group.accepted, t.ID+"@"+t.DoneAt.UTC().Format(time.RFC3339Nano))
		}
		groups[parent] = group
	}
	return groups
}

// MatterSnapshot returns detached rows and the parent/done facts used by the matter truth read.
func (b *Book) MatterSnapshot() (tasks []Todo, parents map[string]string, satisfied map[string]bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	parents = map[string]string{}
	satisfied = map[string]bool{}
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		parents[t.ID] = t.PartOf
		if t.DoneAt != nil || t.Cancelled() {
			satisfied[t.ID] = true
		}
		if t.DoneAt == nil && !t.Cancelled() && !t.IsConcern() && !isAskTodo(t.ID) &&
			!strings.HasPrefix(t.ID, "todo_od_") && t.ItemType != db.ItemTypePersonal &&
			(t.PartOf != "" || SupervisorOf(*t) != "") {
			tasks = append(tasks, CopyTodo(t))
		}
	}
	return tasks, parents, satisfied
}

// RecordOwnerInstruction stores private per-agent owner instruction evidence without changing UpdatedAt.
func (b *Book) RecordOwnerInstruction(ctx context.Context, id, machine, session, source, clientMsgID, text string, at time.Time, store roundbind.SupervisionStore, persisted bool) (bool, error) {
	b.reviewWriting.Lock()
	defer b.reviewWriting.Unlock()
	if err := b.Warm(ctx, id); err != nil {
		return false, err
	}
	t, ok := b.Now(id)
	if !ok || t.Supervision == nil {
		return false, nil
	}
	v := t.Supervision.Clone()
	if !v.RecordOwnerInstruction(machine, session, source, clientMsgID, text, at) {
		return false, nil
	}
	if persisted && store != nil {
		if err := records.SaveReviews(ctx, store, v.Row(id), &v.Reviews); err != nil {
			return false, err
		}
	}
	b.mu.Lock()
	if cur := b.rows[id]; cur != nil {
		next := v.Clone()
		if cur.Supervision != nil {
			next.Progress = OwnCopy(cur.Supervision.Progress)
		}
		cur.Supervision = next
	}
	b.unlockMutated(id)
	return true, nil
}

// RecordAssignment stores private Persona assignment evidence without changing UpdatedAt.
func (b *Book) RecordAssignment(ctx context.Context, id, machine, session string, at time.Time, store roundbind.SupervisionStore, persisted bool) (bool, error) {
	b.reviewWriting.Lock()
	defer b.reviewWriting.Unlock()
	if err := b.Warm(ctx, id); err != nil {
		return false, err
	}
	t, ok := b.Now(id)
	if !ok || t.Supervision == nil {
		return false, nil
	}
	v := t.Supervision.Clone()
	if !v.RecordAssignment(machine, session, at) {
		return false, nil
	}
	if persisted && store != nil {
		if err := records.SaveReviews(ctx, store, v.Row(id), &v.Reviews); err != nil {
			return false, err
		}
	}
	b.mu.Lock()
	if cur := b.rows[id]; cur != nil {
		next := v.Clone()
		if cur.Supervision != nil {
			next.Progress = OwnCopy(cur.Supervision.Progress)
		}
		cur.Supervision = next
	}
	b.unlockMutated(id)
	return true, nil
}

// ChangeDecisionReview validates the current decision review while holding the row read lock through the dismissal write.
func (b *Book) ChangeDecisionReview(ctx context.Context, id string, at time.Time, decision bool, acceptedAt, askedAt time.Time, turn *acceptance.Turn, dismissals *acceptance.Dismissals, undo bool, receipt string) (*projection.DecisionReview, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t, ok := b.rows[id]
	if !ok {
		return nil, acceptance.ErrReviewChanged
	}
	cur := CopyTodo(t)
	v := cur.Supervision
	var review *projection.DecisionReview
	if v != nil && cur.DoneAt == nil && v.State == ReviewNeedsUser && len(v.Reviews) > 0 {
		r := v.Reviews[len(v.Reviews)-1]
		if r.Verdict == ReviewNeedsUser && !r.At.IsZero() {
			review = &projection.DecisionReview{ReviewAt: r.At}
		}
	}
	if review == nil || !review.ReviewAt.Equal(at) || decision && !acceptedAt.IsZero() && !askedAt.Before(review.ReviewAt) {
		return nil, acceptance.ErrReviewChanged
	}
	if undo {
		return dismissals.Undo(ctx, turn, *review, receipt)
	}
	return dismissals.Dismiss(ctx, turn, *review)
}

// ReassignWorker moves a leaderless worker to the conversation above and returns whether it is pending review.
func (b *Book) ReassignWorker(ctx context.Context, id, supervisor string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	v := tx.v
	v.Supervisor = supervisor
	if v.State == ReviewRework {
		v.State = ReviewPending
	}
	pending := v.StateOf(tx.t) == ReviewPending
	out, err := tx.commitChanged()
	return out, true, pending, err
}

// PreparedHandoff is the detached evidence checked before and after a node send.
type PreparedHandoff struct {
	taskHandoff TaskHandoff
	origin      string
	reviewAt    time.Time
	working     time.Time
	until       time.Time
}

func NewPreparedHandoff(handoff TaskHandoff, origin string, reviewAt, working, until time.Time) *PreparedHandoff {
	return &PreparedHandoff{taskHandoff: handoff, origin: origin, reviewAt: reviewAt, working: working, until: until}
}

func (h PreparedHandoff) Task() TaskHandoff   { return h.taskHandoff }
func (h PreparedHandoff) Origin() string      { return h.origin }
func (h PreparedHandoff) ReviewAt() time.Time { return h.reviewAt }
func (h PreparedHandoff) Working() time.Time  { return h.working }
func (h PreparedHandoff) Until() time.Time    { return h.until }

// HandoffChecks supplies root-owned acceptance and work-time facts at the original lock point.
type HandoffChecks interface {
	OwnerWait(Todo) bool
	WorkStarted(string) time.Time
}

// HandoffCurrent repeats the pre-send and locked handoff freshness checks.
func (b *Book) HandoffCurrent(h PreparedHandoff, checks HandoffChecks) bool {
	t, ok := b.Now(h.origin)
	if !ok || t.DoneAt != nil || t.Supervision == nil || !t.Supervision.UpdatedAt.Equal(h.reviewAt) {
		return false
	}
	if !h.working.Equal(checks.WorkStarted(h.origin)) || checks.OwnerWait(t) || !time.Now().Before(h.until) {
		return false
	}
	return true
}

// RecordHandoff commits the parked handoff after node confirmation. The caller holds the task completion lock C.
func (b *Book) RecordHandoff(ctx context.Context, h PreparedHandoff, reason string, checks HandoffChecks, store roundbind.SupervisionStore, persisted bool) (LedgerResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	receiving, owns := b.LoadedTaskOf(h.taskHandoff.Machine, h.taskHandoff.Session)
	if !owns || receiving.ID != h.taskHandoff.Target.TodoID || receiving.Cancelled() || receiving.AgentAborted(h.taskHandoff.Machine, h.taskHandoff.Session) {
		return LedgerResult{}, errors.New("the receiving Agent no longer belongs to the named to-do")
	}
	now := time.Now().UTC()
	tx, err := b.beginLedger(ctx, h.origin, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, err
	}
	if !b.HandoffCurrent(h, checks) {
		tx.abort()
		return LedgerResult{}, errors.New("the originating to-do or review changed")
	}
	v := tx.v
	r := TaskReview{At: now, Verdict: ReviewParked, WaitingOn: "todo_handoff", Reason: reason,
		Until: h.until, Parks: 1, Handoff: &h.taskHandoff,
		WaitReading: v.CaptureParkReading(Parked{Reason: reason, Evidence: &ParkEvidence{Kind: "todo_handoff", Target: h.taskHandoff.Target.TodoID}}, nil)}
	v.State = ReviewParked
	v.Reviews = append(v.Reviews, r)
	out, err := tx.commitChanged()
	if err != nil {
		return LedgerResult{}, err
	}
	return out, nil
}

// FinishHandoff resolves the exact active handoff park.
func (b *Book) FinishHandoff(ctx context.Context, id, handoffID, result, detail string, now time.Time, deliveryFailed bool, checks HandoffChecks, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	v := tx.v
	t := tx.t
	p := v.Parking()
	if !handoffFinishCurrent(t, v, p, handoffID, checks) {
		out := LedgerResult{ledger: *v}
		tx.abort()
		return out, false, nil
	}
	h := p.Handoff
	target, exists := b.Now(h.Target.TodoID)
	switch {
	case !exists || target.Cancelled():
		result, detail = "cancelled", ""
	case target.StartError != "":
		result, detail = "failed", target.StartError
	case !now.Before(p.Until):
		result, detail = "expired", ""
	case deliveryFailed:
	case result == "":
		out := LedgerResult{ledger: *v}
		tx.abort()
		return out, false, nil
	default:
		bound, owns := b.LoadedTaskOf(h.Machine, h.Session)
		if !owns || bound.ID != target.ID || bound.AgentAborted(h.Machine, h.Session) {
			out := LedgerResult{ledger: *v}
			tx.abort()
			return out, false, nil
		}
	}
	h.Result, h.Detail = result, detail
	v.State = ReviewPending
	return tx.commitResult()
}

func handoffFinishCurrent(t Todo, v *Supervision, p *TaskReview, handoffID string, checks HandoffChecks) bool {
	return t.DoneAt == nil && p != nil && p.Handoff != nil && p.Handoff.ID == handoffID &&
		p.Handoff.Round == v.Round && !checks.OwnerWait(t)
}

// MarkHandoffResultTold records that a handoff result signal was delivered.
func (b *Book) MarkHandoffResultTold(ctx context.Context, id, handoffID string, at time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, at, db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	h := tx.v.HandoffResult()
	if h == nil || h.ID != handoffID || !h.ToldAt.IsZero() {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, nil
	}
	h.ToldAt = at
	return tx.commitResult()
}

// LateAnswer is the immutable answer facts supplied to the single late-answer commit.
type LateAnswer struct {
	todoID string
}

// AnswerEffects contains the rows inserted by the root delivery transaction and the row publication keys.
type AnswerEffects struct {
	inserted []db.TodoDecisionRow
	row      *RowEffects
}

// AnswerPublication is the book-bound publication seam used once during the answer transaction.
type AnswerPublication interface {
	PublishAnswer(db.TodoRow)
	InvalidateAnswer()
}

type latePublication struct {
	b   *Book
	id  string
	row *RowEffects
}

func (p *latePublication) PublishAnswer(row db.TodoRow) {
	effects, ok := p.b.PublishRow(RowUpdateRequest{
		id: p.id, row: row,
	})
	if ok {
		p.row = &effects
	}
}

func (p *latePublication) InvalidateAnswer() {
	p.b.mu.Lock()
	p.b.loaded = false
	p.b.unlockMutated()
}

// AnswerDelivery performs the root-owned ask/relay transaction exactly once while Book.W is held.
type AnswerDelivery interface {
	CommitExpiredAnswer(context.Context, LateAnswer, AnswerPublication) (AnswerEffects, error)
}

// CommitLateAnswer takes W once and pairs the root delivery transaction with this book's row publication.
func (b *Book) CommitLateAnswer(ctx context.Context, answer LateAnswer, delivery AnswerDelivery) (AnswerEffects, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	pub := &latePublication{b: b, id: answer.todoID}
	effects, err := delivery.CommitExpiredAnswer(ctx, answer, pub)
	if err != nil {
		return effects, err
	}
	effects.row = pub.row
	return effects, nil
}

// activeAgentsOwned reports every active agent session is bound to this todo.
func (b *Book) activeAgentsOwned(t Todo) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, a := range t.Agents {
		if a.Active() && b.activeBySession[[2]string{a.MachineID, a.SessionID}] != t.ID {
			return false
		}
	}
	return true
}

// StallCloseHost checks and stops the Agents of a stalled task while the task's writers are held.
type StallCloseHost interface {
	// StopStalledAgent rechecks one live Agent and stops it. task is the row as the close began, closing the row now.
	// Neither result is set while the Agent's state is unknown: the closing intent stays for the next check. dropped
	// says it is not stalled any more, so the intent is taken back.
	StopStalledAgent(ctx context.Context, task, closing Todo, closingAt time.Time, agent proto.Session) (stopped, dropped bool)
	// StallCommitted runs what follows one ledger commit of the close.
	StallCommitted(ctx context.Context, id string, out LedgerResult)
}

// CloseStalled records the closing intent of a stalled task, stops its agents and records the timeout. A supervisor
// action or a link move must win over a stop already being recovered, so both writers stay out from the recheck of the
// ledger and its links to the last commit. The returned event is for the Inbox once the locks are free.
func (b *Book) CloseStalled(ctx context.Context, observed Todo, agents []proto.Session, now time.Time, host StallCloseHost, store roundbind.SupervisionStore, persisted bool) (taskapp.TerminalEvent, error) {
	var progress taskapp.TerminalEvent
	id, state := observed.ID, observed.Supervision.StateOf(observed)
	closingAt := observed.Supervision.UpdatedAt
	b.writing.Lock()
	defer b.writing.Unlock()
	b.reviewWriting.Lock()
	defer b.reviewWriting.Unlock()
	current, ok := b.Now(id)
	if !ok || current.DoneAt != nil || current.Supervision == nil || !current.Supervision.UpdatedAt.Equal(closingAt) ||
		current.Supervision.StateOf(current) != state || !b.activeAgentsOwned(current) {
		return progress, nil
	}
	commit := func(change func(*Supervision) bool) (LedgerResult, bool, error) {
		tx, err := b.beginLedgerHeld(ctx, id, now, db.TodoSupervisionGuard{}, store, persisted)
		if err != nil || !change(tx.v) {
			return LedgerResult{}, false, err
		}
		out, changed, err := tx.commitResult()
		if changed {
			host.StallCommitted(ctx, id, out)
		}
		return out, changed, err
	}
	if state != ReviewClosing {
		out, changed, err := commit(func(v *Supervision) bool {
			if v.State != observed.Supervision.State || !v.UpdatedAt.Equal(closingAt) || stallpolicy.Active(v.QuietUntil, now) {
				return false
			}
			v.State = ReviewClosing
			return true
		})
		if err != nil {
			return progress, fmt.Errorf("record timeout intent: %w", err)
		}
		if !changed {
			return progress, nil
		}
		progress, closingAt = out.progress, out.ledger.UpdatedAt
	}
	for _, c := range agents {
		closing, ok := b.Now(id)
		if !ok {
			closing = Todo{}
		}
		stopped, dropped := host.StopStalledAgent(ctx, current, closing, closingAt, c)
		if stopped {
			continue
		}
		if !dropped {
			return progress, nil
		}
		out, _, _ := commit(func(v *Supervision) bool {
			if v.State != ReviewClosing {
				return false
			}
			v.State = ""
			if v.Round > 0 {
				v.State = ReviewRework
			}
			return true
		})
		return out.progress, nil
	}
	out, _, err := commit(func(v *Supervision) bool {
		if v.State != ReviewClosing || !v.UpdatedAt.Equal(closingAt) {
			return false
		}
		v.State = ReviewTimedOut
		v.Reviews = append(v.Reviews, TaskReview{At: now.UTC(), Verdict: ReviewTimedOut, By: "system"})
		return true
	})
	if err != nil {
		return progress, fmt.Errorf("record timeout: %w", err)
	}
	if out.progress.Valid() {
		progress = out.progress
	}
	return progress, nil
}

// ClearTimedOut clears a timed-out state and returns to rework when a round exists.
func (b *Book) ClearTimedOut(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	v := tx.v
	if v.State != ReviewTimedOut {
		out := LedgerResult{ledger: *v}
		tx.abort()
		return out, false, nil
	}
	v.State = ""
	if v.Round > 0 {
		v.State = ReviewRework
	}
	return tx.commitResult()
}

// FollowUpAbandonmentHost supplies root-owned scope and permission checks at the locked write point.
type FollowUpAbandonmentHost interface {
	CheckFollowUpAbandonment(parent Todo, child Todo, self, takeoverSupervisor string, decision db.TodoDecisionRow, now time.Time) (bool, error)
}

// RecordFollowUpAbandonment records one owner cancellation decision on the matching investigation finding.
func (b *Book) RecordFollowUpAbandonment(ctx context.Context, id string, decision db.TodoDecisionRow, finding ReceivedFinding, self string, child Todo, takeoverSupervisor string, host FollowUpAbandonmentHost, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, false, err
	}
	currentChild, ok := b.Now(child.ID)
	if !ok {
		tx.abort()
		return LedgerResult{}, false, false, nil
	}
	allowed, err := host.CheckFollowUpAbandonment(tx.t, currentChild, self, takeoverSupervisor, decision, tx.at)
	if err != nil {
		tx.abort()
		return LedgerResult{}, false, false, err
	}
	if !allowed {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, false, nil
	}
	v := tx.v
	if v.Investigation == nil {
		tx.abort()
		return LedgerResult{}, false, false, nil
	}
	changed := false
	for i := range v.Investigation.Items {
		f := &v.Investigation.Items[i]
		r := finding.Finding()
		if f.ID == r.ID && f.ReportedAt.Equal(r.ReportedAt) && f.BindingVersion == r.BindingVersion &&
			f.InvestigationFinding == r.InvestigationFinding && slices.Equal(f.Disposition.FollowUpIDs(), r.Disposition.FollowUpIDs()) {
			if f.OwnerAbandonments == nil {
				f.OwnerAbandonments = map[string]db.TodoDecisionRow{}
			}
			f.OwnerAbandonments[child.ID] = decision
			delete(f.DeletedAbandonments, child.ID)
			changed = true
			break
		}
	}
	if !changed {
		out := LedgerResult{ledger: *v}
		tx.abort()
		return out, false, false, nil
	}
	out, err := tx.commitChanged()
	return out, true, true, err
}

// DeletedAbandonmentHost supplies the root facts a removal needs to archive the owner's abandonment of a follow-up in
// the ledgers of its source parents. It only reads: it is asked while the removal holds both writers.
type DeletedAbandonmentHost interface {
	DeletedAbandonmentParents(childID string) []string
	DeletedAbandonmentDecisions(ctx context.Context, childID string) ([]db.TodoDecisionRow, error)
	DeletedAbandonmentAllowed(parent, child Todo, finding RecordedFinding) bool
}

// ParentLedger is one parent ledger a removal wrote. Its effects run once the book's locks are free.
type ParentLedger struct {
	id     string
	result LedgerResult
}

// TodoID is the parent.
func (p ParentLedger) TodoID() string { return p.id }

// Result is what the write changed.
func (p ParentLedger) Result() LedgerResult { return p.result }

// archiveAbandonmentsLocked marks or clears the abandonment of child in every parent, in order, while the removal holds
// both writers. It returns the ledgers it wrote, also when a later one fails.
func (b *Book) archiveAbandonmentsLocked(ctx context.Context, req RemoveRequest, child Todo, mark bool, parents []string) ([]ParentLedger, error) {
	parents = slices.Compact(slices.Sorted(slices.Values(parents)))
	now := time.Now().UTC()
	var out []ParentLedger
	for _, id := range parents {
		result, err := b.archiveAbandonmentLocked(ctx, req, child, mark, id, now)
		if err != nil {
			return out, err
		}
		if result.Applied() {
			out = append(out, ParentLedger{id: id, result: result})
		}
	}
	return out, nil
}

func (b *Book) archiveAbandonmentLocked(ctx context.Context, req RemoveRequest, child Todo, mark bool, parentID string, now time.Time) (LedgerResult, error) {
	tx, err := b.beginLedgerHeld(ctx, parentID, now, db.TodoSupervisionGuard{}, req.ledgerStore, req.persisted)
	if err != nil || tx.v.Investigation == nil {
		return LedgerResult{}, err
	}
	changed := false
	for i := range tx.v.Investigation.Items {
		f := &tx.v.Investigation.Items[i]
		if !slices.Contains(f.Disposition.FollowUpIDs(), child.ID) {
			continue
		}
		did, err := taskapp.UpdateDeletedOwnerAbandonment(&f.DeletedAbandonments, child.ID, mark,
			f.OwnerAbandonments[child.ID], f.ReportedAt, child.ReopenedAt, req.abandonments.DeletedAbandonmentAllowed(tx.t, child, *f),
			func() ([]db.TodoDecisionRow, error) {
				return req.abandonments.DeletedAbandonmentDecisions(ctx, child.ID)
			})
		if err != nil {
			return LedgerResult{}, err
		}
		changed = changed || did
	}
	if !changed {
		return LedgerResult{}, nil
	}
	return tx.commitChanged()
}

// WatchRecordInput carries the durable row and the decision made outside the lock.
type WatchRecordInput struct {
	row         db.ParkWatchRow
	observation ParkWatchObservation
	failedWait  bool
}

// RecordWatch stores a watch observation or failed-wait stop in the park ledger and returns the facts of its commit.
func (b *Book) RecordWatch(ctx context.Context, in WatchRecordInput, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, error) {
	tx, err := b.beginLedger(ctx, in.row.TodoID, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, err
	}
	v := tx.v
	p := v.Parking()
	if tx.t.DoneAt != nil || p == nil || p.WatchStopped || !sameWatchRound(p.At, in.row.ParkAt) {
		tx.abort()
		return LedgerResult{}, nil
	}
	p.WatchObservation = &in.observation
	if in.failedWait {
		p.WatchStopped = true
		p.ParkEndedAt = now.UTC()
		if p.AgentWait != nil {
			p.AgentWait.Outcome = AgentWaitFailed
			p.AgentWait.Failure = in.observation.FailureMessage()
		}
	}
	return tx.commitChanged()
}

// WakeWatch stores an observation and moves the park back to pending review.
func (b *Book) WakeWatch(ctx context.Context, row db.ParkWatchRow, observation ParkWatchObservation, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, row.TodoID, now, db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	v := tx.v
	p := v.Parking()
	if tx.t.DoneAt != nil || p == nil || p.WatchStopped || !sameWatchRound(p.At, row.ParkAt) {
		out := LedgerResult{ledger: *v}
		tx.abort()
		return out, false, nil
	}
	p.WatchObservation = &observation
	v.State = ReviewPending
	out, err := tx.commitChanged()
	return out, out.applied, err
}

// ActiveWatch is the watch t is parked on since parkAt; nil once it stopped or the park ended.
func (t Todo) ActiveWatch(parkAt time.Time) *TaskReview {
	p := t.Supervision.Parking()
	if t.DoneAt != nil || p == nil || !p.At.Equal(parkAt) || p.WatchStopped || p.Evidence == nil || p.Evidence.Watch == nil {
		return nil
	}
	return p
}

// WatchJobs is the scheduler's row of a park watch.
type WatchJobs interface {
	PutParkWatch(ctx context.Context, row db.ParkWatchRow) error
	ControlParkWatch(ctx context.Context, id string, parkAt time.Time, stop bool, now time.Time) (bool, error)
}

// watchStop says what stopping a watch came to.
type watchStop struct {
	Active        bool // the watch was still on
	CancelledWait bool // an Agent waited for it
	JobErr        error
	Ledger        LedgerResult
}

// StopWatch stops the watch of a park and its scheduled job under the write lock from the lookup to the job's row. The
// ledger revokes the watch first. A failed job-row update is repaired when the scheduler sees WatchStopped; it must
// never revive the watch.
func (b *Book) StopWatch(ctx context.Context, id string, parkAt, now time.Time, jobs WatchJobs, store roundbind.SupervisionStore, persisted bool) (watchStop, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	t, _ := b.Now(id)
	p := t.ActiveWatch(parkAt)
	if p == nil {
		return watchStop{}, nil
	}
	watch := p.Evidence.Watch
	condition, _ := json.Marshal(watch)
	if err := jobs.PutParkWatch(ctx, db.ParkWatchRow{TodoID: id, ParkAt: parkAt, Machine: watch.Machine, Command: watch.Command, Condition: condition, Until: p.Until, NextAt: now}); err != nil {
		return watchStop{}, err
	}
	stop := watchStop{Active: true}
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return watchStop{}, err
	}
	if held := tx.v.Parking(); held == nil || !held.At.Equal(parkAt) {
		tx.abort()
	} else {
		held.WatchStopped = true
		if held.AgentWait != nil && held.AgentWait.Outcome == "" {
			held.AgentWait.Outcome = AgentWaitCancelled
			held.ParkEndedAt = tx.at
			stop.CancelledWait = true
		}
		if stop.Ledger, err = tx.commitChanged(); err != nil {
			return watchStop{}, err
		}
	}
	_, stop.JobErr = jobs.ControlParkWatch(ctx, id, parkAt, true, now)
	return stop, nil
}

// ParkAgentWatch records an agent-requested watch park after admission.
func (b *Book) ParkAgentWatch(ctx context.Context, id, machine, session string, park Parked, watchStall watchstall.Settings, now time.Time, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	current, ok := b.ActiveTodo([2]string{machine, session})
	if !ok || current.ID != id || current.Origin == "" || current.DoneAt != nil || current.Supervision == nil || taskapp.OwnerDecisionHeld(current.Supervision.StateOf(current)) {
		tx.abort()
		return LedgerResult{}, false, nil
	}
	reading, admissionErr := tx.v.NextParkReading(park, nil, LatestParkReading(tx.v).WatchCanRenew(watchStall, now, park.Evidence))
	if admissionErr != nil {
		tx.abort()
		return LedgerResult{ledger: *tx.v}, false, admissionErr
	}
	park.Count, park.WaitReading = reading.Count, reading
	park.Evidence.RecordedBy = "agent:" + session
	tx.v.Reviews = append(tx.v.Reviews, TaskReview{At: now.UTC(), Verdict: ReviewParked, Reason: park.Reason,
		Until: park.Until, WaitingOn: ParkExternalEvent, Evidence: park.Evidence, Parks: reading.Count, WaitReading: reading})
	tx.v.State = ReviewParked
	return tx.commitResult()
}

// sameWatchRound compares a park kept in memory with the time its stored watch names, which Postgres keeps to the microsecond.
func sameWatchRound(parkAt, rowParkAt time.Time) bool {
	return !parkAt.IsZero() && parkAt.Truncate(time.Microsecond).Equal(rowParkAt.Truncate(time.Microsecond))
}

// runningAutoReview is a detached running review found on one reviewer session.
type runningAutoReview struct {
	TodoID string
	Run    AutoReview
}

// RunningReviewerRefs returns running auto-reviews bound to machine/session.
func (b *Book) RunningReviewerRefs(machine, session string) []runningAutoReview {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []runningAutoReview
	for id, t := range b.rows {
		if t == nil || t.Supervision == nil || t.Supervision.AutoReview == nil {
			continue
		}
		a := *t.Supervision.AutoReview
		if a.State == AutoRunning && a.MachineID == machine && a.SessionID == session {
			out = append(out, runningAutoReview{TodoID: id, Run: a})
		}
	}
	return out
}

// LinkReviewer records a reviewer agent in memory and through the supervision store.
func (b *Book) LinkReviewer(ctx context.Context, id, machine, session, cwd, agent, via string, now time.Time, store roundbind.SupervisionStore, persisted bool, introduce func(string, string)) error {
	if persisted && store != nil {
		if err := store.LinkTodoReviewer(ctx, id, machine, session, "review", cwd, agent, via, now); err != nil {
			return err
		}
	}
	b.mu.Lock()
	if t := b.rows[id]; t != nil {
		found := false
		for _, a := range t.Agents {
			found = found || a.MachineID == machine && a.SessionID == session
		}
		if !found {
			t.Agents = append(t.Agents, TodoAgent{MachineID: machine, SessionID: session, LinkedAt: now, ReleasedAt: &now,
				Title: "review", Cwd: cwd, Agent: agent, Source: SourceReview, Via: via})
			if introduce != nil {
				introduce(machine, session)
			}
		}
	}
	b.unlockMutated(id)
	return nil
}

// SharedActiveSessions returns active agent session keys shared by other non-terminal todos.
func (b *Book) SharedActiveSessions(excludeID string, canonical func(string) string) map[[2]string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	shared := map[[2]string]bool{}
	for _, other := range b.rows {
		if other == nil || other.ID == excludeID || other.DoneAt != nil || other.Cancelled() {
			continue
		}
		for _, a := range other.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil && a.MachineID != "" && a.SessionID != "" {
				machine := a.MachineID
				if canonical != nil {
					machine = canonical(machine)
				}
				shared[[2]string{machine, a.SessionID}] = true
			}
		}
	}
	return shared
}

// TaskCloseExempt carries the parsed close-activity exemption facts.
type TaskCloseExempt struct {
	untouched           SessionRef
	viewers             bool
	protectInteractions bool
}

func NewTaskCloseExempt(untouched SessionRef, viewers, protectInteractions bool) TaskCloseExempt {
	return TaskCloseExempt{untouched: untouched, viewers: viewers, protectInteractions: protectInteractions}
}
func (e TaskCloseExempt) Untouched() SessionRef                      { return e.untouched }
func (e TaskCloseExempt) Viewers() bool                              { return e.viewers }
func (e TaskCloseExempt) ProtectInteractions() bool                  { return e.protectInteractions }
func (e TaskCloseExempt) WithUntouched(v SessionRef) TaskCloseExempt { e.untouched = v; return e }

// OwnerResultArchivedProof is a settled session that has left the live inventory.
type OwnerResultArchivedProof struct {
	row proto.Session
	end turns.TurnClose
}

func NewOwnerResultArchivedProof(row proto.Session, end turns.TurnClose) OwnerResultArchivedProof {
	return OwnerResultArchivedProof{row: row, end: end}
}
func (p OwnerResultArchivedProof) Row() proto.Session   { return p.row }
func (p OwnerResultArchivedProof) End() turns.TurnClose { return p.end }

// OwnerResultDelivery is the frozen owner-delivery proof committed with an accepted review.
type OwnerResultDelivery struct {
	task      Todo
	work      time.Time
	after     time.Time
	agents    []turns.TurnLook
	archived  map[SessionRef]OwnerResultArchivedProof
	replyID   string
	replyText string
	notice    *assistantwire.FeedItem
}

func NewOwnerResultDelivery(task Todo, work time.Time) *OwnerResultDelivery {
	return &OwnerResultDelivery{task: task, work: work}
}
func (d *OwnerResultDelivery) Task() Todo                                            { return d.task }
func (d *OwnerResultDelivery) Work() time.Time                                       { return d.work }
func (d *OwnerResultDelivery) After() time.Time                                      { return d.after }
func (d *OwnerResultDelivery) Agents() []turns.TurnLook                              { return d.agents }
func (d *OwnerResultDelivery) Archived() map[SessionRef]OwnerResultArchivedProof     { return d.archived }
func (d *OwnerResultDelivery) ReplyID() string                                       { return d.replyID }
func (d *OwnerResultDelivery) ReplyText() string                                     { return d.replyText }
func (d *OwnerResultDelivery) ReplyTextPtr() *string                                 { return &d.replyText }
func (d *OwnerResultDelivery) Notice() *assistantwire.FeedItem                       { return d.notice }
func (d *OwnerResultDelivery) SetArchived(v map[SessionRef]OwnerResultArchivedProof) { d.archived = v }
func (d *OwnerResultDelivery) AddAgent(v turns.TurnLook)                             { d.agents = append(d.agents, v) }
func (d *OwnerResultDelivery) SetAfter(v time.Time)                                  { d.after = v }
func (d *OwnerResultDelivery) SetReply(id, text string)                              { d.replyID, d.replyText = id, text }
func (d *OwnerResultDelivery) SetNotice(v *assistantwire.FeedItem)                   { d.notice = v }

// OwnerCancelPublishResult contains detached row facts after the owner-cancel transaction.
type OwnerCancelPublishResult struct {
	gone    *Todo
	row     RowEffects
	applied bool
}

// applyOwnerCancelPublishLocked applies source ledgers and the final row while the caller holds W/reviewWriting.
func (b *Book) applyOwnerCancelPublishLocked(id string, sources []db.TodoSupervisionRow, row *db.TodoRow, remove bool) (OwnerCancelPublishResult, error) {
	mutatedIDs := make([]string, 0, len(sources))
	b.mu.Lock()
	for _, srcRow := range sources {
		parent := b.rows[srcRow.TodoID]
		if parent == nil {
			continue
		}
		next := SupervisionFromRow(srcRow)
		if prior := parent.Supervision; prior != nil && prior.Supervisor == next.Supervisor && prior.SupervisorSource == next.SupervisorSource {
			next.TransferID = prior.TransferID
		}
		if b.history.Cold(srcRow.TodoID) {
			b.history.SetHandoff(srcRow.TodoID, next.HandoffOnly())
		} else {
			if parent.Supervision != nil {
				next.Progress = OwnCopy(parent.Supervision.Progress)
			}
			parent.Supervision = next
			parent.ResetReopenedUserCheck(time.Time{})
		}
		mutatedIDs = append(mutatedIDs, srcRow.TodoID)
	}
	var gone *Todo
	if remove {
		gone = b.evictDeletedLocked(id)
		b.unlockMutated(mutatedIDs...)
		return OwnerCancelPublishResult{gone: gone}, nil
	}
	var result OwnerCancelPublishResult
	if row != nil {
		result.row, result.applied = b.applyRowLocked(RowUpdateRequest{id: id, row: *row})
	}
	b.unlockMutated(mutatedIDs...)
	return result, nil
}

// AutoReviewUpdate is the detached field set written by an auto-review lifecycle transition.
type AutoReviewUpdate struct {
	selection      bool
	launcher       string
	model          string
	effort         string
	workerLauncher string
	workerModel    string
	sameModelWarn  bool
	repoRoot       string
	otherRepos     []string
	dedupJoined    bool
	worktree       string
	sessionID      string
	setSession     bool
}

// UpdateAutoReview writes one running reviewer lifecycle field update.
func (b *Book) UpdateAutoReview(ctx context.Context, id, reviewID string, in AutoReviewUpdate, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	a := tx.v.AutoReview
	if a == nil || a.ID != reviewID || a.State != AutoRunning {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, nil
	}
	if in.selection {
		a.Launcher, a.Model, a.Effort = in.launcher, in.model, in.effort
		a.WorkerLauncher, a.WorkerModel, a.SameModelWarning = in.workerLauncher, in.workerModel, in.sameModelWarn
		if in.repoRoot != "" {
			a.RepoRoot = in.repoRoot
		}
		if len(in.otherRepos) > 0 {
			a.OtherRepos = append([]string(nil), in.otherRepos...)
		}
	}
	if in.dedupJoined {
		a.DedupJoined = true
	}
	if in.worktree != "" {
		a.Worktree = in.worktree
	}
	if in.setSession {
		a.SessionID = in.sessionID
		a.Launcher, a.Model, a.Effort = cmp.Or(in.launcher, a.Launcher), cmp.Or(in.model, a.Model), cmp.Or(in.effort, a.Effort)
		a.SameModelWarning = a.SameModelWarning || in.sameModelWarn
	}
	return tx.commitResult()
}

// BeginEscalationWatch arms the owner-handoff watch on the current review rework state.
func (b *Book) BeginEscalationWatch(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.t.DoneAt != nil {
		tx.abort()
		return LedgerResult{}, false, nil
	}
	a := tx.v.AutoReview
	if a == nil {
		tx.abort()
		return LedgerResult{}, false, nil
	}
	codereview.BeginEscalationWatch(&a.ReworkState, tx.at, a.ID, a.Round, a.ReworkDispatch.AttemptToken)
	return tx.commitResult()
}

// BindEscalatedTarget binds the fresh machine/session target or clears a stale watch.
func (b *Book) BindEscalatedTarget(ctx context.Context, id, machine, session string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, true)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.t.DoneAt != nil {
		tx.abort()
		return LedgerResult{}, false, nil
	}
	a := tx.v.AutoReview
	if a == nil {
		tx.abort()
		return LedgerResult{}, false, nil
	}
	if !codereview.BindFreshEscalatedTarget(&a.ReworkState, tx.at, machine, session, a.ID, a.Round) {
		codereview.ClearEscalationWatch(&a.ReworkState)
	}
	return tx.commitResult()
}

// RecordOwnerRework moves a task to needs_user unless it already waits for the owner.
func (b *Book) RecordOwnerRework(ctx context.Context, id string, store roundbind.SupervisionStore, persisted bool) (LedgerResult, bool, error) {
	tx, err := b.beginLedger(ctx, id, time.Now().UTC(), db.TodoSupervisionGuard{}, store, persisted, false)
	if err != nil {
		return LedgerResult{}, false, err
	}
	if tx.v.State == ReviewNeedsUser {
		out := LedgerResult{ledger: *tx.v}
		tx.abort()
		return out, false, nil
	}
	tx.v.State = ReviewNeedsUser
	tx.v.Waits = nil
	return tx.commitResult()
}

// WithInserted sets Inserted on a new AnswerEffects.
func WithAnswerEffectsInserted(v []db.TodoDecisionRow) func(*AnswerEffects) {
	return func(o *AnswerEffects) { o.inserted = v }
}

// NewAnswerEffects builds a AnswerEffects request with explicit options.
func NewAnswerEffects(opts ...func(*AnswerEffects)) AnswerEffects {
	var v AnswerEffects
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// Row is what closing the answered to-do changed; nil when it has no row any more.
func (v AnswerEffects) Row() *RowEffects { return v.row }

// Inserted returns Inserted without exposing request storage.
func (v AnswerEffects) Inserted() []db.TodoDecisionRow { return v.inserted }

// WithTodoID sets TodoID on a new LateAnswer.
func WithLateAnswerTodoID(v string) func(*LateAnswer) {
	return func(o *LateAnswer) { o.todoID = v }
}

// NewLateAnswer builds a LateAnswer request with explicit options.
func NewLateAnswer(opts ...func(*LateAnswer)) LateAnswer {
	var v LateAnswer
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithFailedWait sets FailedWait on a new WatchRecordInput.
func WithWatchRecordInputFailedWait(v bool) func(*WatchRecordInput) {
	return func(o *WatchRecordInput) { o.failedWait = v }
}

// WithObservation sets Observation on a new WatchRecordInput.
func WithWatchRecordInputObservation(v ParkWatchObservation) func(*WatchRecordInput) {
	return func(o *WatchRecordInput) { o.observation = v }
}

// WithRow sets Row on a new WatchRecordInput.
func WithWatchRecordInputRow(v db.ParkWatchRow) func(*WatchRecordInput) {
	return func(o *WatchRecordInput) { o.row = v }
}

// NewWatchRecordInput builds a WatchRecordInput request with explicit options.
func NewWatchRecordInput(opts ...func(*WatchRecordInput)) WatchRecordInput {
	var v WatchRecordInput
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithDedupJoined sets DedupJoined on a new AutoReviewUpdate.
func WithAutoReviewUpdateDedupJoined(v bool) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.dedupJoined = v }
}

// WithEffort sets Effort on a new AutoReviewUpdate.
func WithAutoReviewUpdateEffort(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.effort = v }
}

// WithLauncher sets Launcher on a new AutoReviewUpdate.
func WithAutoReviewUpdateLauncher(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.launcher = v }
}

// WithModel sets Model on a new AutoReviewUpdate.
func WithAutoReviewUpdateModel(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.model = v }
}

// WithOtherRepos sets OtherRepos on a new AutoReviewUpdate.
func WithAutoReviewUpdateOtherRepos(v []string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.otherRepos = v }
}

// WithRepoRoot sets RepoRoot on a new AutoReviewUpdate.
func WithAutoReviewUpdateRepoRoot(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.repoRoot = v }
}

// WithSameModelWarn sets SameModelWarn on a new AutoReviewUpdate.
func WithAutoReviewUpdateSameModelWarn(v bool) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.sameModelWarn = v }
}

// WithSelection sets Selection on a new AutoReviewUpdate.
func WithAutoReviewUpdateSelection(v bool) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.selection = v }
}

// WithSessionID sets SessionID on a new AutoReviewUpdate.
func WithAutoReviewUpdateSessionID(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.sessionID = v }
}

// WithSetSession sets SetSession on a new AutoReviewUpdate.
func WithAutoReviewUpdateSetSession(v bool) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.setSession = v }
}

// WithWorkerLauncher sets WorkerLauncher on a new AutoReviewUpdate.
func WithAutoReviewUpdateWorkerLauncher(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.workerLauncher = v }
}

// WithWorkerModel sets WorkerModel on a new AutoReviewUpdate.
func WithAutoReviewUpdateWorkerModel(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.workerModel = v }
}

// WithWorktree sets Worktree on a new AutoReviewUpdate.
func WithAutoReviewUpdateWorktree(v string) func(*AutoReviewUpdate) {
	return func(o *AutoReviewUpdate) { o.worktree = v }
}

// NewAutoReviewUpdate builds a AutoReviewUpdate request with explicit options.
func NewAutoReviewUpdate(opts ...func(*AutoReviewUpdate)) AutoReviewUpdate {
	var v AutoReviewUpdate
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// Applied returns Applied without exposing request storage.
func (v OwnerCancelPublishResult) Applied() bool { return v.applied }

// Row is what the cancelled row's publication changed.
func (v OwnerCancelPublishResult) Row() RowEffects { return v.row }

// Gone returns Gone without exposing request storage.
func (v OwnerCancelPublishResult) Gone() *Todo { return v.gone }

// Applied returns Applied without exposing request storage.
func (v LedgerResult) Applied() bool { return v.applied }

// Before returns Before without exposing request storage.
func (v LedgerResult) Before() Todo { return v.before }

// ClearedStartFailure returns ClearedStartFailure without exposing request storage.
func (v LedgerResult) ClearedStartFailure() bool { return v.clearedStartFailure }

// Ledger returns Ledger without exposing request storage.
func (v LedgerResult) Ledger() Supervision { return v.ledger }

// LedgerPtr exposes the committed ledger for assignment to a row.
func (v *LedgerResult) LedgerPtr() *Supervision { return &v.ledger }

// Progress returns Progress without exposing request storage.
func (v LedgerResult) Progress() taskapp.TerminalEvent { return v.progress }

// RoundOpened returns RoundOpened without exposing request storage.
func (v LedgerResult) RoundOpened() bool { return v.roundOpened }
