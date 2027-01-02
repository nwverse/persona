package book

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/task/afterwake"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/sourcereport"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/tokens"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReadyRound is the readiness key for a candidate and its current dependency reopen times.
func (b *Book) ReadyRound(candidate Todo, blockerRound string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return afterwake.AfterKey(cleanIDs(candidate.After), candidate.ReopenedAt, func(id string) *time.Time {
		if dep := b.rows[id]; dep != nil {
			return dep.ReopenedAt
		}
		return nil
	}, blockerRound)
}

// Dependents returns the prereq row and open dependents that name it in their After list.
func (b *Book) Dependents(prereqID string) (Todo, bool, []Todo) {
	b.mu.RLock()
	var prereq Todo
	hasPrereq := false
	if p, ok := b.rows[prereqID]; ok {
		prereq, hasPrereq = CopyTodo(p), true
	}
	candidates := make([]Todo, 0)
	for _, t := range b.rows {
		if t.DoneAt == nil && slices.Contains(t.After, prereqID) {
			candidates = append(candidates, CopyTodo(t))
		}
	}
	b.mu.RUnlock()
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	return prereq, hasPrereq, candidates
}

// FailedDependents returns canonical blocker edges whose target dependency failed to start or was cancelled.
func (b *Book) FailedDependents(rows []db.TodoBlockerRow) map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	failed := make(map[string]bool)
	for _, row := range rows {
		if row.Kind == topology.TodoDone {
			if dep := b.rows[row.TargetRef]; dep != nil && (dep.Cancelled() || dep.StartError != "") {
				failed[row.TodoID] = true
			}
		}
	}
	return failed
}

// AdvisoryCandidates returns open rows with legacy after edges or canonical failed dependents.
func (b *Book) AdvisoryCandidates(prereqID string, failed map[string]bool) []Todo {
	b.mu.RLock()
	candidates := make([]Todo, 0)
	for _, t := range b.rows {
		legacy := len(t.After) > 0 && (prereqID == "" || slices.Contains(t.After, prereqID))
		if t.DoneAt == nil && (legacy || failed[t.ID]) {
			candidates = append(candidates, CopyTodo(t))
		}
	}
	b.mu.RUnlock()
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	return candidates
}

// CoveredBySources returns detached open-or-closed rows whose covered_by names targetID, ordered by ID.
func (b *Book) CoveredBySources(targetID string) []Todo {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Todo, 0)
	for _, t := range b.rows {
		if strings.TrimSpace(t.CoveredBy) == targetID {
			out = append(out, CopyTodo(t))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// CoveredTargets returns the distinct non-empty covered_by targets in the book.
func (b *Book) CoveredTargets() map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	targets := make(map[string]bool)
	for _, t := range b.rows {
		if id := strings.TrimSpace(t.CoveredBy); id != "" {
			targets[id] = true
		}
	}
	return targets
}

// TellDeleted records the deleted rows that extensions were told about.
func (b *Book) TellDeleted(ctx context.Context, store any, ids []string) error {
	return b.deleted.Told(ctx, store, ids)
}

// PruneParentWakes prunes parent-closeout markers against the current closed-wake set.
func (b *Book) PruneParentWakes(ctx context.Context) {
	b.markers.PruneParents(ctx, b.ClosedWakeIDs)
}

// DecisionChanged applies the store's updated_at bump to a known row only when it is newer.
func (b *Book) DecisionChanged(todoID string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.rows[todoID]; ok && at.After(t.UpdatedAt) {
		t.UpdatedAt = at
	}
}

// TodoMark is the detached change projection used by extension events.
type TodoMark struct {
	title          string
	done           bool
	failed         bool
	bound          bool
	thread         TodoThread
	supervisor     string
	kind           string
	hasResponsible bool
	responsible    db.TodoResponsible
	hasExternalRun bool
	externalRun    assistantwire.TodoExternalRun
}

// TodoMarks returns every row's event mark under one read lock.
func (b *Book) TodoMarks() map[string]TodoMark {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todoMarks(b.rows)
}

func todoMarks(rows map[string]*Todo) map[string]TodoMark {
	out := make(map[string]TodoMark, len(rows))
	for id, t := range rows {
		out[id] = MarkOf(t)
	}
	return out
}

// MarkOf is what the extensions are told of t.
func MarkOf(t *Todo) TodoMark {
	mark := TodoMark{
		title:  t.Title,
		done:   t.DoneAt != nil,
		failed: t.StartError != "",
		kind:   t.Kind,
	}
	if t.Supervision != nil {
		mark.supervisor = t.Supervision.Supervisor
	}
	if t.Thread != nil {
		mark.bound, mark.thread = true, *t.Thread
	}
	if t.Responsible != nil {
		mark.hasResponsible, mark.responsible = true, *t.Responsible
	}
	if t.ExternalRun != nil {
		mark.hasExternalRun = true
		mark.externalRun = *t.ExternalRun
	}
	return mark
}

// ExternalRunChange is the immutable fact set passed to the root-owned store commit.
type ExternalRunChange struct {
	before   *assistantwire.TodoExternalRun
	followUp Todo
}

// ExternalRunCommitResult is the row and effects produced by the root store write.
type ExternalRunCommitResult struct {
	todo     Todo
	doneKeys [][2]string
	reviewed bool
	store    bool
}

// externalRunResult is the accepted run update.
type externalRunResult struct {
	Todo     Todo
	Changed  bool
	Reviewed bool
	DoneKeys [][2]string
	Snapshot bool
}

var ErrExternalRunNotLinked = errors.New("the to-do is not linked to this external run")

func sameExternalRun(a, b *assistantwire.TodoExternalRun) bool {
	return a != nil && b != nil && a.Source == b.Source && a.RunID == b.RunID
}

// BindRun validates and serializes an external-run update, then invokes the root store commit while the write
// sequence lock is held. The book lock is released before the commit; the write sequence lock remains until the commit
// and any rejected-write refresh finish.
func (b *Book) BindRun(id string, run assistantwire.TodoExternalRun, mode string,
	commit func(ExternalRunChange) (ExternalRunCommitResult, error)) (externalRunResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()

	b.mu.RLock()
	current := b.rows[id]
	if current == nil {
		b.mu.RUnlock()
		return externalRunResult{}, db.ErrTodoNotFound
	}
	if current.DoneAt != nil {
		b.mu.RUnlock()
		return externalRunResult{}, db.ErrTodoCompleted
	}
	switch mode {
	case "link":
		if current.ExternalRun != nil && !sameExternalRun(current.ExternalRun, &run) {
			b.mu.RUnlock()
			return externalRunResult{}, db.ErrTodoExternalRunLinked
		}
	case "update":
		if !sameExternalRun(current.ExternalRun, &run) {
			b.mu.RUnlock()
			return externalRunResult{}, ErrExternalRunNotLinked
		}
	}
	for otherID, other := range b.rows {
		if otherID != id && sameExternalRun(other.ExternalRun, &run) {
			b.mu.RUnlock()
			return externalRunResult{}, db.ErrTodoExternalRunLinked
		}
	}
	before := freshness.CloneExternalRun(current.ExternalRun)
	changed, err := freshness.ExternalRunChange(before, run)
	if err != nil || !changed {
		out := CopyTodo(current)
		b.mu.RUnlock()
		return externalRunResult{Todo: out, Snapshot: true}, err
	}
	var followUp Todo
	if run.Status == assistantwire.TodoExternalRunStatusFailed || run.Status == assistantwire.TodoExternalRunStatusCancelled {
		followUp = CopyTodo(current)
	}
	b.mu.RUnlock()

	result, err := commit(ExternalRunChange{before: before, followUp: followUp})
	if err != nil {
		return externalRunResult{}, err
	}
	return externalRunResult{
		Todo:     result.todo,
		Changed:  true,
		Reviewed: result.reviewed,
		DoneKeys: result.doneKeys,
	}, nil
}

// ApplyExternalRunMemory publishes a store-less external-run update after BindRun's validation.
func (b *Book) ApplyExternalRunMemory(id string, run assistantwire.TodoExternalRun, at time.Time) (Todo, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.rows[id]
	if !ok {
		return Todo{}, false
	}
	t.ExternalRun = freshness.CloneExternalRun(&run)
	t.UpdatedAt = at
	t.StateRevision++
	return CopyTodo(t), true
}

// ClearRun validates the external run and either invokes the root store commit or clears memory when no store exists.
func (b *Book) ClearRun(id string, persist func() (Todo, [][2]string, error)) (Todo, bool, [][2]string, error) {
	b.writing.Lock()
	defer b.writing.Unlock()

	b.mu.RLock()
	current := b.rows[id]
	if current == nil {
		b.mu.RUnlock()
		return Todo{}, false, nil, db.ErrTodoNotFound
	}
	if current.ExternalRun == nil {
		out := CopyTodo(current)
		b.mu.RUnlock()
		return out, false, nil, nil
	}
	b.mu.RUnlock()

	if persist != nil {
		out, keys, err := persist()
		if err != nil {
			return Todo{}, false, nil, err
		}
		return out, true, keys, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.rows[id]
	if t == nil {
		return Todo{}, false, nil, db.ErrTodoNotFound
	}
	t.ExternalRun = nil
	if t.DoneAt == nil {
		t.UpdatedAt = time.Now().UTC()
	}
	t.StateRevision++
	return CopyTodo(t), true, nil, nil
}

// RealChildren returns detached real part_of children, excluding synthetic ask and outside-decision rows.
func (b *Book) RealChildren(parent Todo, exclude func(string) bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	children := make([]Todo, 0)
	for _, t := range b.rows {
		if t.PartOf != parent.ID || t.ID == parent.ID || exclude(t.ID) {
			continue
		}
		children = append(children, CopyTodo(t))
	}
	sort.Slice(children, func(i, j int) bool {
		if !children[i].CreatedAt.Equal(children[j].CreatedAt) {
			return children[i].CreatedAt.Before(children[j].CreatedAt)
		}
		return children[i].ID < children[j].ID
	})
	return children
}

// CloseoutParents returns open parents referenced by real child rows, ordered by ID.
func (b *Book) CloseoutParents(exclude func(string) bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	parentIDs := make(map[string]bool)
	for _, t := range b.rows {
		if t.PartOf != "" && t.PartOf != t.ID && !exclude(t.ID) {
			parentIDs[t.PartOf] = true
		}
	}
	parents := make([]Todo, 0, len(parentIDs))
	for id := range parentIDs {
		if p := b.rows[id]; p != nil && p.DoneAt == nil {
			parents = append(parents, CopyTodo(p))
		}
	}
	sort.Slice(parents, func(i, j int) bool { return parents[i].ID < parents[j].ID })
	return parents
}

// DisplayStates reads the state rows for ids through the history-aware record reader.
func (b *Book) DisplayStates(ctx context.Context, ids []string, reader records.TodoStateReader) (map[string]db.TodoStateRow, error) {
	return records.States[Supervision](ctx, &b.mu, &b.history, reader, ids)
}

// RefuseTake applies the history/window association check and extension visibility verdict.
func (b *Book) RefuseTake(ctx context.Context, machineID, sessionID string, hidden func([]string) bool) bool {
	return b.window.RefuseTake(ctx, machineID, sessionID, &b.mu, &b.rows, func(t *Todo) bool {
		return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.MachineID == machineID && a.SessionID == sessionID
		})
	}, hidden)
}

// BindThread stores and publishes a thread replacement. The root persists through persist while the write sequence
// lock is held; the book lock is taken only for the memory check and publication.
func (b *Book) BindThread(ctx context.Context, id string, th *TodoThread, guard func(Todo) error,
	now func() time.Time, persist func(time.Time) (bool, error)) (Todo, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()

	if err := b.Warm(ctx, id); err != nil {
		return Todo{}, false, err
	}
	b.mu.RLock()
	cur, ok := b.rows[id]
	if !ok {
		b.mu.RUnlock()
		return Todo{}, false, db.ErrTodoNotFound
	}
	snapshot := CopyTodo(cur)
	if th != nil {
		for oid, o := range b.rows {
			if oid != id && o.Thread != nil && sameThread(*o.Thread, *th) {
				b.mu.RUnlock()
				return Todo{}, false, db.ErrThreadTaken
			}
		}
	}
	b.mu.RUnlock()

	if guard != nil {
		if err := guard(snapshot); err != nil {
			return Todo{}, false, err
		}
	}
	if th != nil && snapshot.Thread != nil && *snapshot.Thread == *th {
		return snapshot, false, nil
	}

	changed := th != nil || snapshot.Thread != nil
	at := now()
	if persist != nil {
		persistedChanged, err := persist(at)
		if err != nil {
			return Todo{}, false, err
		}
		changed = persistedChanged
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.rows[id]
	if !ok {
		return Todo{}, false, db.ErrTodoNotFound
	}
	if changed {
		t.Thread = th
		if th != nil {
			c := *th
			t.Thread = &c
		}
		if at.After(t.UpdatedAt) {
			t.UpdatedAt = at
		}
	}
	return CopyTodo(t), changed, nil
}

// SessionRuns returns the directory runs kept by all agents of the requested sessions.
func (b *Book) SessionRuns(ctx context.Context, sessions map[string]bool) (spacework.Runs, error) {
	return b.window.SessionRuns(ctx, sessions, &b.mu, &b.rows, func(t *Todo, add func(string, string, string)) {
		for _, a := range t.Agents {
			add(a.SessionID, a.MachineID, a.Cwd)
		}
	})
}

// dueReminder is a detached reminder candidate.
type dueReminder struct {
	ID         string
	RemindAt   *time.Time
	RemindedAt *time.Time
	DoneAt     *time.Time
}

// ReminderSchedule returns all rows with reminder facts for the root dispatch scan.
func (b *Book) ReminderSchedule() []dueReminder {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]dueReminder, 0, len(b.rows))
	for id, t := range b.rows {
		out = append(out, dueReminder{
			ID:         id,
			RemindAt:   OwnCopy(t.RemindAt),
			RemindedAt: OwnCopy(t.RemindedAt),
			DoneAt:     OwnCopy(t.DoneAt),
		})
	}
	return out
}

// ClaimReminder marks a reminder delivered in memory after the root store claim succeeded or was skipped.
func (b *Book) ClaimReminder(id string, at, now time.Time) (Todo, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.rows[id]
	if !ok || t.RemindAt == nil || !t.RemindAt.Equal(at) || t.RemindedAt != nil {
		return Todo{}, false
	}
	stamp := now.UTC()
	t.RemindedAt = &stamp
	return CopyTodo(t), true
}

// AttachSource writes the source pointer after the root store write completes under the write sequence lock.
func (b *Book) AttachSource(id string, src db.TodoSource, persist func() error) (bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if persist != nil {
		if err := persist(); err != nil {
			return false, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.rows[id]
	if !ok {
		return false, db.ErrTodoNotFound
	}
	changed := t.Source == nil && t.Origin == "" && t.InboxItem == ""
	t.Source = &src
	return changed, nil
}

// StopSource marks source reporting stopped after the root store write.
func (b *Book) StopSource(id string, now func() time.Time,
	persist func(at time.Time) (bool, error)) (bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()

	b.mu.RLock()
	t, ok := b.rows[id]
	has := ok && t.Source != nil && !t.Source.NoReport
	b.mu.RUnlock()
	if !ok {
		return false, db.ErrTodoNotFound
	}
	if !has {
		return false, nil
	}
	at := time.Time{}
	if now != nil {
		at = now()
	}
	changed := true
	if persist != nil {
		var err error
		changed, err = persist(at)
		if err != nil {
			return false, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.rows[id]; ok && t.Source != nil {
		t.Source.NoReport = true
		if changed && at.After(t.UpdatedAt) {
			t.UpdatedAt = at
		}
	}
	return changed, nil
}

// PlanSourceReport records a planned report after the root store write.
func (b *Book) PlanSourceReport(id string, todo Todo, text string, due time.Time, fullReply bool,
	persist func() (bool, error)) (bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()

	b.mu.RLock()
	t, ok := b.rows[id]
	can := ok && t.DoneAt != nil && t.DoneAt.Equal(*todo.DoneAt) &&
		t.Source != nil && !t.Source.NoReport && t.Source.ReportedAt == "" && t.Source.ReportDueAt == ""
	b.mu.RUnlock()
	if !can {
		return false, nil
	}

	planned := true
	if persist != nil {
		var err error
		planned, err = persist()
		if err != nil || !planned {
			return false, err
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.rows[id]; ok && t.Source != nil {
		t.Source.ReportText = text
		t.Source.ReportDueAt = due.UTC().Format(time.RFC3339Nano)
		t.Source.ReportFullReply = fullReply
	}
	return true, nil
}

// SourceClaim is the store-authoritative claim result.
type SourceClaim struct {
	attempts  int
	text      string
	fullReply bool
	claimed   bool
}

// ClaimSourceReport claims one report attempt and updates the memory row after the store claim.
func (b *Book) ClaimSourceReport(id string, now func() time.Time,
	claim func(at time.Time) (SourceClaim, error)) (db.TodoSource, int, bool) {
	b.writing.Lock()
	defer b.writing.Unlock()

	b.mu.RLock()
	t, found := b.rows[id]
	if !found || t.Source == nil || t.Source.NoReport || t.Source.ReportedAt != "" ||
		t.Source.ReportDueAt == "" || t.Source.Attempts >= sourcereport.Tries {
		b.mu.RUnlock()
		return db.TodoSource{}, 0, false
	}
	src := *t.Source
	attempts := src.Attempts + 1
	b.mu.RUnlock()

	at := time.Time{}
	if now != nil {
		at = now()
	}
	if claim != nil {
		result, err := claim(at)
		if err != nil || !result.claimed {
			return db.TodoSource{}, 0, false
		}
		attempts = result.attempts
		src.ReportText = result.text
		src.ReportFullReply = result.fullReply
	}
	src.ReportedAt = at.Format(time.RFC3339Nano)
	src.Attempts = attempts

	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.rows[id]; ok && t.Source != nil {
		t.Source.ReportedAt = src.ReportedAt
		t.Source.Attempts = attempts
	}
	return src, attempts, true
}

// DropSourcePlan clears an unreported plan after the root store clear. It does not take the write lock because a
// writer may already hold it.
func (b *Book) DropSourcePlan(id string, clear func() error) {
	b.mu.RLock()
	t, ok := b.rows[id]
	planned := ok && t.Source != nil && t.Source.ReportDueAt != "" && t.Source.ReportedAt == ""
	b.mu.RUnlock()
	if !planned {
		return
	}
	if clear != nil {
		if err := clear(); err != nil {
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.rows[id]; ok && t.Source != nil && t.Source.ReportedAt == "" {
		t.Source.ReportText = ""
		t.Source.ReportDueAt = ""
		t.Source.ReportFullReply = false
	}
}

// ReleaseSourceReport clears a claim after the root store release.
func (b *Book) ReleaseSourceReport(id string, release func() error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if release != nil {
		if err := release(); err != nil {
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.rows[id]; ok && t.Source != nil {
		t.Source.ReportedAt = ""
	}
}

// Reportable reports whether id still has a source report to make.
func (b *Book) Reportable(id string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t, ok := b.rows[id]
	return ok && t.Source != nil && !t.Source.NoReport && t.Source.ReportedAt == "" &&
		t.Source.Attempts < sourcereport.Tries
}

// ReportWaits returns the timer delay for each reportable closed row.
func (b *Book) ReportWaits(now time.Time, keep time.Duration, defaultWait time.Duration) map[string]time.Duration {
	b.mu.RLock()
	defer b.mu.RUnlock()
	waits := make(map[string]time.Duration)
	for id, t := range b.rows {
		src := t.Source
		if src == nil || src.NoReport || src.ReportedAt != "" || src.Attempts >= sourcereport.Tries ||
			t.DoneAt == nil || time.Since(*t.DoneAt) > keep {
			continue
		}
		wait := defaultWait
		if due, err := time.Parse(time.RFC3339Nano, src.ReportDueAt); err == nil && due.After(now) {
			wait = due.Sub(now)
		}
		waits[id] = wait
	}
	return waits
}

// TodoOfAnchor returns the row whose source anchor is one of ids.
func (b *Book) TodoOfAnchor(ids ...string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if t.Source == nil || t.Source.Anchor == "" {
			continue
		}
		for _, id := range ids {
			if id != "" && id == t.Source.Anchor {
				return CopyTodo(t), true
			}
		}
	}
	return Todo{}, false
}

// ScheduleSourceReport delegates timer ownership to the source-report package while keeping it on Book.
func (b *Book) ScheduleSourceReport(id string, wait time.Duration, clock func() time.Time,
	later func(time.Duration, func()), fire func(string)) {
	b.reports.Schedule(id, wait, clock, later, fire)
}

// RunSourceReport serializes one source-report step with its existing root collaborators.
func (b *Book) RunSourceReport(id string, finalOnly bool, reportable func(string) bool,
	prepare func(context.Context, string, bool) (bool, func(error)),
	claim func(context.Context, string) (db.TodoSource, int, bool),
	send func(context.Context, db.TodoSource, string) error,
	release func(context.Context, string), permanent func(error) bool, logf func(string, ...any)) {
	b.reports.Run(id, finalOnly, reportable, prepare, claim, send, release, permanent, logf)
}

// ForgetSourceReportWait drops a wait floor for id.
func (b *Book) ForgetSourceReportWait(id string) {
	b.reports.ForgetWait(id)
}

// SwitchedLink evaluates an engine switch under one read lock and returns the detached old agent.
func (b *Book) SwitchedLink(machine string, c proto.Session, sessions []proto.Session) (from, id string, link bool, old TodoAgent, found bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	row := func(todoID, sessionID string) (TodoAgent, bool) {
		t := b.rows[todoID]
		if t == nil {
			return TodoAgent{}, false
		}
		for i := range t.Agents {
			a := t.Agents[i]
			if a.MachineID == machine && a.SessionID == sessionID {
				a.ReleasedAt = OwnCopy(a.ReleasedAt)
				a.DismissedAt = OwnCopy(a.DismissedAt)
				return a, true
			}
		}
		return TodoAgent{}, false
	}
	from, id, link = taskapp.SwitchedLink(c, sessions,
		func(sessionID string) string { return b.activeBySession[[2]string{machine, sessionID}] },
		func(todoID, sessionID string) (string, string, bool) {
			a, ok := row(todoID, sessionID)
			if !ok {
				return "", "", false
			}
			return a.Source, a.Via, a.DismissedAt != nil
		})
	if from == "" {
		return "", "", false, TodoAgent{}, false
	}
	old, _ = row(id, from)
	return from, id, link, old, true
}

// SwitchedLinkStill re-evaluates the same switch decision after the write path's outer checks.
func (b *Book) SwitchedLinkStill(machine string, c proto.Session, sessions []proto.Session,
	from, id string, wantLink bool) bool {
	gotFrom, gotID, gotLink, _, found := b.SwitchedLink(machine, c, sessions)
	return found && gotFrom == from && gotID == id && gotLink == wantLink
}

// DiscoverLinkInput is the immutable session-list facts needed to discover automatic links.
type DiscoverLinkInput struct {
	machine        string
	sessions       []proto.Session
	startErrors    map[string]string
	doneCreations  map[[2]string]bool
	creationRuns   map[[2]string]*db.TodoRun
	spaceKeys      map[[2]string]string
	skipFree       map[[2]string]bool
	idleFence      func(machine, sessionID string) bool
	recordRound    func(todoID string, c proto.Session, at, was time.Time, started bool)
	localRevisions bool
}

// discoveredLink is a candidate memory link recorded before its asynchronous store write.
type discoveredLink struct {
	TodoID     string
	MachineID  string
	SessionID  string
	Title      string
	Cwd        string
	Agent      string
	StartError string
	Source     string
	Via        string
	LinkedAt   time.Time
	Run        *db.TodoRun
	Released   []string
}

// DiscoverLinks records all automatic links in one write-sequence and book lock section.
func (b *Book) DiscoverLinks(in DiscoverLinkInput) []discoveredLink {
	b.writing.Lock()
	defer b.writing.Unlock()
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()

	pending := make([]discoveredLink, 0)
	link := func(c proto.Session, target *Todo, source, via string, run *db.TodoRun) {
		key := [2]string{in.machine, c.SessionID}
		for _, a := range target.Agents {
			if a.MachineID == in.machine && a.SessionID == c.SessionID {
				return
			}
		}
		released := make([]string, 0)
		for oid, other := range b.rows {
			if other.ReleaseSession(in.machine, c.SessionID, now, now, in.localRevisions) {
				released = append(released, oid)
			}
		}
		startError := startErrorOf(in.startErrors, c)
		hadActiveAgentBefore := target.HasRunningAgent()
		target.Agents = append(target.Agents, TodoAgent{
			MachineID: in.machine, SessionID: c.SessionID, LinkedAt: now, Title: c.Title,
			Cwd: c.Cwd, Agent: c.Agent, StartError: startError, Source: source, Via: via,
		})
		b.activeBySession[key] = target.ID
		target.UpdatedAt = now
		if in.localRevisions && target.DoneAt == nil && startError == "" && !hadActiveAgentBefore {
			target.StateRevision++
		}
		if in.recordRound != nil {
			in.recordRound(target.ID, c, now, time.Time{}, source == "assistant_start")
		}
		b.touched(append(slices.Clone(released), target.ID)...)
		pending = append(pending, discoveredLink{
			TodoID: target.ID, MachineID: in.machine, SessionID: c.SessionID, Title: c.Title,
			Cwd: c.Cwd, Agent: c.Agent, StartError: startError, Source: source, Via: via,
			LinkedAt: now, Run: run, Released: released,
		})
	}

	b.seeBotmuxLocked(in.machine, in.sessions, now)
	byChat := b.chatTodosLocked(now)
	for _, c := range in.sessions {
		if c.Status == proto.StatusOffline {
			continue
		}
		key := [2]string{in.machine, c.SessionID}
		if in.skipFree[key] {
			continue
		}
		if in.doneCreations[key] || (in.idleFence != nil && in.idleFence(in.machine, c.SessionID)) {
			continue
		}

		if creationID := c.CreationID(); creationID != "" && b.activeBySession[key] == "" {
			if target, ok := b.rows[creationID]; ok && target.DoneAt == nil {
				link(c, target, "assistant_start", creationID, in.creationRuns[key])
			}
		}

		if todoID, parent, ok := strings.Cut(c.SpawnFrom, "@"); ok && b.activeBySession[key] == "" {
			if target, ok := b.rows[todoID]; ok && target.DoneAt == nil {
				link(c, target, "spawned", parent, nil)
			}
		}

		if b.activeBySession[key] == "" {
			if spKey := in.spaceKeys[key]; spKey != "" {
				if targetID, ok := b.spacesByKey[spKey]; ok {
					if target, ok := b.rows[targetID]; ok && target.DoneAt == nil {
						link(c, target, "space", spKey, nil)
					}
				}
			}
		}

		if c.Topic != "" && b.activeBySession[key] == "" {
			if parent, ok := b.dispatcherOfLocked(c.Topic); ok && parent != key {
				if target, ok := b.rows[b.activeBySession[parent]]; ok && target.DoneAt == nil {
					link(c, target, "spawned", parent[0]+"/"+parent[1], nil)
				}
			}
		}

		if c.Chat != "" && b.activeBySession[key] == "" {
			if targetID := taskapp.ChatMajority(byChat[c.Chat], key); targetID != "" {
				if target, ok := b.rows[targetID]; ok && target.DoneAt == nil {
					link(c, target, "chat", c.Chat, nil)
				}
			}
		}
	}
	return pending
}

func toPendingAutoLink(item *discoveredLink) pendingAutoLink {
	return pendingAutoLink{
		todoID: item.TodoID, machineID: item.MachineID, sessionID: item.SessionID,
		title: item.Title, cwd: item.Cwd, agent: item.Agent, startError: item.StartError,
		source: item.Source, via: item.Via, linkedAt: item.LinkedAt, run: item.Run,
		released: item.Released,
	}
}

// PersistDiscoveredLink revalidates a space link, runs the root store write under the write sequence lock, and rolls
// memory back when the insert did not happen. It returns inserted and rolledBack.
func (b *Book) PersistDiscoveredLink(ctx context.Context, item *discoveredLink,
	persist func() (bool, []string, error), linkRevisions func(context.Context, []string) map[string]int64) (inserted, rolledBack bool, err error) {
	b.writing.Lock()
	defer b.writing.Unlock()

	if item.Source == "space" {
		b.mu.RLock()
		current := false
		if target := b.rows[item.TodoID]; target != nil {
			for _, a := range target.Agents {
				if a.MachineID == item.MachineID && a.SessionID == item.SessionID &&
					a.LinkedAt.Equal(item.LinkedAt) && a.ReleasedAt == nil && a.DismissedAt == nil &&
					a.Source == "space" && b.spacesByKey[a.Via] == item.TodoID {
					item.Via = a.Via
					current = true
					break
				}
			}
		}
		b.mu.RUnlock()
		if !current {
			b.mu.Lock()
			if b.undoAutoLinkLocked(toPendingAutoLink(item), time.Now().UTC()) {
				rolledBack = true
			}
			b.unlockMutated(append(item.Released, item.TodoID)...)
			return false, rolledBack, ErrLinksChanged // the move or unlink removed this pending link before it reached the store
		}
	}

	var storeReleased []string
	inserted, storeReleased, err = persist()
	if err != nil || !inserted {
		b.mu.Lock()
		if b.undoAutoLinkLocked(toPendingAutoLink(item), time.Now().UTC()) {
			rolledBack = true
		}
		b.unlockMutated(append(item.Released, item.TodoID)...)
		return false, rolledBack, err
	}
	syncIDs := append(slices.Concat(item.Released, storeReleased), item.TodoID)
	var revisions map[string]int64
	if linkRevisions != nil {
		revisions = linkRevisions(ctx, syncIDs)
	}
	b.mu.Lock()
	ApplyLinkRevisions(b.rows, revisions)
	b.unlockMutated(syncIDs...)
	return true, false, nil
}

// lateCreationStore is the database's guarded automatic link for an exact done creation id. Stores without it must not
// fall back to the manual upsert, which could override a newer manual membership.
type lateCreationStore interface {
	AutoLinkUnlinkedTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *db.TodoRun) (bool, []string, error)
}

// lateCreationResult says what an exact done creation id came to. Handled is false when the named to-do is not done.
type lateCreationResult struct {
	Handled         bool
	Linked          bool
	RecoveredFailed bool
}

// RunLateCreation links the session of req to the done to-do its persisted creation id names, under the write lock from
// the identity check to the row update. Prior and dismissed links are left alone.
func (b *Book) RunLateCreation(req AgentLinkRequest, run *db.TodoRun) (lateCreationResult, error) {
	key := [2]string{req.machineID, req.sessionID}
	b.writing.Lock()
	defer b.writing.Unlock()

	b.mu.RLock()
	target := b.rows[req.todoID]
	done := target != nil && target.DoneAt != nil
	eligible := done && b.activeBySession[key] == ""
	if eligible {
		for _, a := range target.Agents {
			if a.MachineID == req.machineID && a.SessionID == req.sessionID {
				eligible = false // automatic links are never reactivated, including dismissed ones
				break
			}
		}
	}
	b.mu.RUnlock()
	result := lateCreationResult{Handled: done}
	if !eligible {
		return result, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st := b.storeAny()
	if st == nil {
		var linked agentLinkResult
		if err := b.linkAgentLocked(ctx, req, nil, &linked); err != nil {
			return result, err
		}
		result.Linked, result.RecoveredFailed = true, linked.RecoveredFailed
		return result, nil
	}
	safe, ok := st.(lateCreationStore)
	if !ok {
		return result, errors.New("store lacks guarded done creation-id auto-link")
	}
	linkedAt := time.Now().UTC()
	inserted, released, err := safe.AutoLinkUnlinkedTodoAgentOfDoneTask(ctx, req.todoID, req.machineID, req.sessionID, req.title, req.cwd, req.agent, req.startError, req.source, req.via, linkedAt, run)
	if err != nil || !inserted {
		return result, err
	}
	syncIDs := append(slices.Clone(released), req.todoID)
	var revisions map[string]int64
	if req.linkRevisions != nil {
		revisions = req.linkRevisions(ctx, syncIDs)
	}
	result.Linked = true
	result.RecoveredFailed = b.publishLateCreation(req, linkedAt, released, revisions, syncIDs)
	return result, nil
}

// publishLateCreation mirrors a guarded insert and its released ids, and returns whether start failure was recovered.
func (b *Book) publishLateCreation(req AgentLinkRequest, linkedAt time.Time, released []string, revisions map[string]int64, syncIDs []string) bool {
	b.mu.Lock()
	defer b.unlockMutated(syncIDs...)

	recoveredFailed := false
	for _, oid := range released {
		if other := b.rows[oid]; other != nil {
			other.ReleaseSession(req.machineID, req.sessionID, linkedAt, linkedAt, false)
		}
	}
	if target := b.rows[req.todoID]; target != nil {
		if req.startError == "" && target.FailedStart() {
			recoveredFailed = true
			b.applyStartFailureLocked(target, nil, "", linkedAt, target.StateRevision+1)
			b.activeBySession[[2]string{req.machineID, req.sessionID}] = req.todoID
		}
		// The guarded insert proved no target row existed. Keep that rule in memory too: no dismissed row is revived.
		found := slices.ContainsFunc(target.Agents, func(a TodoAgent) bool {
			return a.MachineID == req.machineID && a.SessionID == req.sessionID
		})
		if !found {
			target.Agents = append(target.Agents, TodoAgent{
				MachineID: req.machineID, SessionID: req.sessionID, LinkedAt: linkedAt, Title: req.title,
				Cwd: req.cwd, Agent: req.agent, StartError: req.startError, Source: req.source, Via: req.via,
			})
			target.UpdatedAt = linkedAt
		}
	}
	ApplyLinkRevisions(b.rows, revisions)
	return recoveredFailed
}

// agentSnapshotUpdate is a title/start-error row update to persist.
type agentSnapshotUpdate struct {
	SessionID  string
	Title      string
	StartError string
}

// startErrorOf is why c did not start: its coded refusal in the user's language, else what the node said.
func startErrorOf(coded map[string]string, c proto.Session) string {
	if text, ok := coded[c.SessionID]; ok {
		return text
	}
	return c.StartError
}

// PrepareAgentSnapshots finds changed active agents and reserves their in-flight keys.
func (b *Book) PrepareAgentSnapshots(machine string, list []proto.Session, startErrors map[string]string) []agentSnapshotUpdate {
	b.mu.Lock()
	defer b.mu.Unlock()
	updates := make([]agentSnapshotUpdate, 0)
	for _, c := range list {
		key := [2]string{machine, c.SessionID}
		if b.snapshotSyncing[key] {
			continue
		}
		t := b.rows[b.activeBySession[key]]
		if t == nil {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == c.SessionID && a.ReleasedAt == nil {
				title := taskapp.AgentTitle(c.Title)
				titleChanged := title != "" && title != a.Title
				if startError := startErrorOf(startErrors, c); titleChanged || startError != a.StartError {
					newTitle := a.Title
					if titleChanged {
						newTitle = title
					}
					b.snapshotSyncing[key] = true
					updates = append(updates, agentSnapshotUpdate{
						SessionID: c.SessionID, Title: newTitle, StartError: startError,
					})
				}
				break
			}
		}
	}
	return updates
}

// FinishAgentSnapshot clears the in-flight marker and publishes a successful update.
func (b *Book) FinishAgentSnapshot(machine string, sessionID, title, startError string, updateErr error) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := [2]string{machine, sessionID}
	delete(b.snapshotSyncing, key)
	if updateErr != nil {
		return false
	}
	if t := b.rows[b.activeBySession[key]]; t != nil {
		for i := range t.Agents {
			if t.Agents[i].MachineID == machine && t.Agents[i].SessionID == sessionID && t.Agents[i].ReleasedAt == nil {
				if title != "" {
					t.Agents[i].Title = title
				}
				t.Agents[i].StartError = startError
				break
			}
		}
		t.UpdatedAt = time.Now().UTC()
	}
	return true
}

// LinkedTokens returns the open todo title map for token sync.
func (b *Book) LinkedTokens() map[[2]string]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make(map[[2]string]string)
	for key, id := range b.activeBySession {
		if t := b.rows[id]; t != nil && t.DoneAt == nil {
			out[key] = t.ID + "\x00" + t.Title
		}
	}
	return out
}

// SyncLinkedTokens publishes the linked-token map to the token owner.
func (b *Book) SyncLinkedTokens() {
	b.tokens.LinksChanged(b.LinkedTokens())
}

// ExpectedTokens returns herdr metadata for the machine's online open-todo agents.
func (b *Book) ExpectedTokens(machine string, list []tokens.Row) map[string]map[string]string {
	byID := make(map[string]tokens.Row, len(list))
	for _, c := range list {
		byID[c.SessionID()] = c
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	expected := make(map[string]map[string]string)
	for key, todoID := range b.activeBySession {
		if key[0] != machine {
			continue
		}
		t, ok := b.rows[todoID]
		if !ok || t.DoneAt != nil {
			continue
		}
		c, ok := byID[key[1]]
		if !ok || c.Status() == proto.StatusOffline || c.PaneID() == "" {
			continue
		}
		if c.SpaceKind() != "" && c.SpaceKind() != host.Herdr ||
			host.ParsePane(c.PaneID()).Kind != host.Herdr {
			continue
		}
		expected[key[1]] = map[string]string{
			"persona_todo":     t.Title,
			"persona_todo_ref": t.ID + "@" + machine + "/" + key[1],
		}
	}
	return expected
}

// ReviewerKeys returns the external review component facts read while the report lock is held.
type ReviewerKeys func() (uint64, map[[2]string]bool)

// MainSessionKey returns the never-quiet main session key while the report lock is held.
type MainSessionKey func() ([2]string, bool)

const reportQuietKeep = 7 * 24 * time.Hour

// LoadedReport builds the session snapshot without loading.
func (b *Book) LoadedReport(now time.Time, origins map[string]proto.WorkState,
	reviewers ReviewerKeys, mainKey MainSessionKey) (*assistantwire.TodoReport, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.loaded {
		return nil, false
	}

	var builder fleetinventory.TodoReportBuilder
	for key, id := range b.activeBySession {
		if t := b.rows[id]; t != nil && t.DoneAt == nil {
			link := todoReportLink(t, key, true)
			link.Task = t.Origin != ""
			builder.Open(link)
		}
	}
	for _, t := range b.rows {
		if t.DoneAt == nil {
			continue
		}
		for _, a := range t.Agents {
			key := [2]string{a.MachineID, a.SessionID}
			if a.DismissedAt != nil || b.activeBySession[key] != "" {
				continue
			}
			link := todoReportLink(t, key, now.Sub(*t.DoneAt) <= reportQuietKeep)
			link.Task, link.Cancelled = t.Origin != "", t.Cancelled()
			builder.Closed(link, *t.DoneAt)
		}
	}

	quiet := make(map[[2]string]bool)
	for _, t := range b.rows {
		if !t.Quiet || (t.DoneAt != nil && now.Sub(*t.DoneAt) > reportQuietKeep) {
			continue
		}
		for _, a := range t.Agents {
			if a.DismissedAt == nil {
				quiet[[2]string{a.MachineID, a.SessionID}] = true
			}
		}
	}
	for key, id := range b.activeBySession {
		if t := b.rows[id]; quiet[key] && t != nil && !t.Quiet {
			delete(quiet, key)
		}
	}
	if reviewers != nil {
		reviewGen, reviewKeys := reviewers()
		for key := range b.indexCache.ReviewersLocked(b.gen.Load(), reviewGen, reviewKeys, b.buildIndexLocked) {
			quiet[key] = true
		}
	}
	if mainKey != nil {
		if key, ok := mainKey(); ok {
			delete(quiet, key)
		}
	}
	return builder.Report(origins, quiet), true
}

func todoReportLink(t *Todo, key [2]string, recent bool) assistantwire.TodoLink {
	link := assistantwire.TodoLink{
		MachineID: key[0], SessionID: key[1], TodoID: t.ID, Title: t.Title,
		Dispatched: t.Origin != "" && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.MachineID == key[0] && a.SessionID == key[1] && a.DismissedAt == nil &&
				fleetinventory.DispatchedSource(a.Source)
		}),
	}
	if recent && t.Origin != "" && t.Supervision != nil && t.Supervision.Supervisor != "" {
		link.Supervised = true
		link.LinkedAt = fleetinventory.LinkedAt(func(yield func(time.Time) bool) {
			for _, a := range t.Agents {
				if a.MachineID == key[0] && a.SessionID == key[1] && a.DismissedAt == nil && !yield(a.LinkedAt) {
					return
				}
			}
		}, t.CreatedAt)
	}
	return link
}

// Before returns Before without exposing request storage.
func (v ExternalRunChange) Before() *assistantwire.TodoExternalRun { return v.before }

// FollowUp returns FollowUp without exposing request storage.
func (v ExternalRunChange) FollowUp() Todo { return v.followUp }

// WithDoneKeys sets DoneKeys on a new ExternalRunCommitResult.
func WithExternalRunCommitResultDoneKeys(v [][2]string) func(*ExternalRunCommitResult) {
	return func(o *ExternalRunCommitResult) { o.doneKeys = v }
}

// WithReviewed sets Reviewed on a new ExternalRunCommitResult.
func WithExternalRunCommitResultReviewed(v bool) func(*ExternalRunCommitResult) {
	return func(o *ExternalRunCommitResult) { o.reviewed = v }
}

// WithStore sets Store on a new ExternalRunCommitResult.
func WithExternalRunCommitResultStore(v bool) func(*ExternalRunCommitResult) {
	return func(o *ExternalRunCommitResult) { o.store = v }
}

// WithTodo sets Todo on a new ExternalRunCommitResult.
func WithExternalRunCommitResultTodo(v Todo) func(*ExternalRunCommitResult) {
	return func(o *ExternalRunCommitResult) { o.todo = v }
}

// NewExternalRunCommitResult builds a ExternalRunCommitResult request with explicit options.
func NewExternalRunCommitResult(opts ...func(*ExternalRunCommitResult)) ExternalRunCommitResult {
	var v ExternalRunCommitResult
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithCreationRuns sets CreationRuns on a new DiscoverLinkInput.
func WithDiscoverLinkInputCreationRuns(v map[[2]string]*db.TodoRun) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.creationRuns = v }
}

// WithDoneCreations sets DoneCreations on a new DiscoverLinkInput.
func WithDiscoverLinkInputDoneCreations(v map[[2]string]bool) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.doneCreations = v }
}

// WithIdleFence sets IdleFence on a new DiscoverLinkInput.
func WithDiscoverLinkInputIdleFence(v func(machine, sessionID string) bool) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.idleFence = v }
}

// WithLocalRevisions sets LocalRevisions on a new DiscoverLinkInput.
func WithDiscoverLinkInputLocalRevisions(v bool) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.localRevisions = v }
}

// WithMachine sets Machine on a new DiscoverLinkInput.
func WithDiscoverLinkInputMachine(v string) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.machine = v }
}

// WithRecordRound sets RecordRound on a new DiscoverLinkInput.
func WithDiscoverLinkInputRecordRound(v func(todoID string, c proto.Session, at, was time.Time, started bool)) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.recordRound = v }
}

// WithSessions sets Sessions on a new DiscoverLinkInput.
func WithDiscoverLinkInputSessions(v []proto.Session) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.sessions = v }
}

// WithSkipFree sets SkipFree on a new DiscoverLinkInput.
func WithDiscoverLinkInputSkipFree(v map[[2]string]bool) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.skipFree = v }
}

// WithSpaceKeys sets SpaceKeys on a new DiscoverLinkInput.
func WithDiscoverLinkInputSpaceKeys(v map[[2]string]string) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.spaceKeys = v }
}

// WithStartErrors sets StartErrors on a new DiscoverLinkInput.
func WithDiscoverLinkInputStartErrors(v map[string]string) func(*DiscoverLinkInput) {
	return func(o *DiscoverLinkInput) { o.startErrors = v }
}

// NewDiscoverLinkInput builds a DiscoverLinkInput request with explicit options.
func NewDiscoverLinkInput(opts ...func(*DiscoverLinkInput)) DiscoverLinkInput {
	var v DiscoverLinkInput
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithAttempts sets Attempts on a new SourceClaim.
func WithSourceClaimAttempts(v int) func(*SourceClaim) {
	return func(o *SourceClaim) { o.attempts = v }
}

// WithClaimed sets Claimed on a new SourceClaim.
func WithSourceClaimClaimed(v bool) func(*SourceClaim) {
	return func(o *SourceClaim) { o.claimed = v }
}

// WithFullReply sets FullReply on a new SourceClaim.
func WithSourceClaimFullReply(v bool) func(*SourceClaim) {
	return func(o *SourceClaim) { o.fullReply = v }
}

// WithText sets Text on a new SourceClaim.
func WithSourceClaimText(v string) func(*SourceClaim) {
	return func(o *SourceClaim) { o.text = v }
}

// NewSourceClaim builds a SourceClaim request with explicit options.
func NewSourceClaim(opts ...func(*SourceClaim)) SourceClaim {
	var v SourceClaim
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// Bound returns Bound without exposing request storage.
func (v TodoMark) Bound() bool { return v.bound }

// Done returns Done without exposing request storage.
func (v TodoMark) Done() bool { return v.done }

// ExternalRun returns ExternalRun without exposing request storage.
func (v TodoMark) ExternalRun() assistantwire.TodoExternalRun { return v.externalRun }

// Failed returns Failed without exposing request storage.
func (v TodoMark) Failed() bool { return v.failed }

// HasExternalRun returns HasExternalRun without exposing request storage.
func (v TodoMark) HasExternalRun() bool { return v.hasExternalRun }

// HasResponsible returns HasResponsible without exposing request storage.
func (v TodoMark) HasResponsible() bool { return v.hasResponsible }

// Kind returns Kind without exposing request storage.
func (v TodoMark) Kind() string { return v.kind }

// Responsible returns Responsible without exposing request storage.
func (v TodoMark) Responsible() db.TodoResponsible { return v.responsible }

// Supervisor returns Supervisor without exposing request storage.
func (v TodoMark) Supervisor() string { return v.supervisor }

// Thread returns Thread without exposing request storage.
func (v TodoMark) Thread() TodoThread { return v.thread }

// Title returns Title without exposing request storage.
func (v TodoMark) Title() string { return v.title }
