package book

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	"github.com/nwverse/persona/server/internal/db"
)

// WindowEnabled reports whether the read window is bound to a store.
func (b *Book) WindowEnabled() bool {
	return b.window.Enabled()
}

// PipelineResident reports whether id is still resident at the inventory generation a pipeline read started at.
func (b *Book) PipelineResident(gen uint64, id string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return gen == b.gen.Load() && b.rows[id] != nil
}

// InvalidateWork drops the cached work projection; the next read recomputes it from the current rows.
func (b *Book) InvalidateWork() {
	b.workCache.Invalidate()
}

// NotifyReclaimWake wakes the workspace reclaimer through the wake object owned with the book.
func (b *Book) NotifyReclaimWake() {
	b.reclaimWake.Notify()
}

// DeletedUntold reports whether id is a deleted to-do the extensions are not to be told of yet.
func (b *Book) DeletedUntold(id string) bool {
	return b.deleted.Untold(id)
}

// stallRow is one stalled to-do projected for the self-check.
type stallRow struct {
	ID, Title, State string
	Since            time.Time
}

// StalledRows returns detached stalled rows and how many rows the stall scan saw, including the pending-review ones.
func (b *Book) StalledRows() ([]stallRow, int) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]stallRow, 0)
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		since, ok := t.StalledSince()
		if !ok {
			continue
		}
		out = append(out, stallRow{ID: t.ID, Title: t.Title, State: t.Supervision.State, Since: since})
	}
	return out, len(out)
}

// efficiencyRow is one to-do's throughput sample plus the repository fact the root enriches before computing it.
type efficiencyRow struct {
	TodoID  string
	ReadPRs bool
	Sample  selfcheck.TodoSample
}

// EfficiencyRows returns detached throughput samples for every non-concern to-do in the window.
func (b *Book) EfficiencyRows(since, until time.Time) []efficiencyRow {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]efficiencyRow, 0, len(b.rows))
	for _, t := range b.rows {
		if t == nil || t.IsConcern() {
			continue
		}
		sample := efficiencySampleOf(t, since, until)
		out = append(out, efficiencyRow{TodoID: sample.todoID, ReadPRs: sample.readPRs, Sample: sample.sample})
	}
	return out
}

// SessionRefFact is the conversation parties of one to-do, detached for the space backfill.
type SessionRefFact struct {
	id, origin, supervisor string
	open                   bool
}

// SessionRefs returns every to-do's conversation origin, supervisor and open state under the read lock.
func (b *Book) SessionRefs() []SessionRefFact {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]SessionRefFact, 0, len(b.rows))
	for id, t := range b.rows {
		if t == nil {
			continue
		}
		out = append(out, SessionRefFact{
			id: id, origin: t.Origin, supervisor: t.LedBy(), open: t.DoneAt == nil,
		})
	}
	return out
}

// ListedRows returns the rows the list view projects, with the parent-child fact read in the same book lock. keep receives
// detached rows.
func (b *Book) ListedRows(ctx context.Context, ids map[string]bool, keep func(Todo) bool) ([]ListedTodo, error) {
	rows, err := b.ReadSelected(ctx, ids, keep)
	if err != nil {
		return nil, err
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]ListedTodo, 0, len(rows))
	for _, t := range rows {
		out = append(out, ListedTodo{todo: t, hasChildren: len(b.childrenByTodo[t.ID]) > 0})
	}
	return out, nil
}

// scopeEvidenceRow is the detached privacy evidence of one to-do.
type scopeEvidenceRow struct {
	Conversations []string
	Links         []TodoAgent
	Open          bool
}

// ScopeEvidence runs the extension-visibility evidence graph under the read lock and returns the kin ids as a map so
// callers never receive the book's rows or the evidence callback closure.
func (b *Book) ScopeEvidence(ids []string, gone, copied map[string]Todo, index briefs.Index) (map[string]*scopeEvidenceRow, map[string][]string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	steps := EvidenceSteps(b.rows, gone)
	raw, kin := Evidence(ids, b.rows, gone, copied, steps, index.Of(), index.On(), index.Convs(),
		evidenceOf, mergeEvidence,
		func(e *todoEvidence, refs []string) { e.conversations = append(e.conversations, refs...) })
	out := make(map[string]*scopeEvidenceRow, len(raw))
	kinMap := make(map[string][]string, len(ids))
	for id, e := range raw {
		if e == nil {
			out[id] = nil
			continue
		}
		out[id] = &scopeEvidenceRow{
			Conversations: append([]string(nil), e.conversations...),
			Links:         append([]TodoAgent(nil), e.links...),
			Open:          e.open,
		}
	}
	for _, id := range ids {
		kin(id, func(mate string) { kinMap[id] = append(kinMap[id], mate) })
	}
	return out, kinMap
}

// CountLightLive runs the live selection and the cold count query under one window pin, so the resident set the cold
// query excludes cannot be swept between the two reads.
func (b *Book) CountLightLive(ctx context.Context, now time.Time, nonClosed map[string]string) (LiveTodos, int, error) {
	release := b.window.Pin()
	defer release()
	live := b.LiveTodos(now, nonClosed)
	absent, err := live.countAbsent(ctx)
	if err != nil {
		return LiveTodos{}, 0, err
	}
	return live, absent, nil
}

// ---- owner marks: restore, someday, seen and resume ----

type markStore interface {
	RestoreTodo(ctx context.Context, id string, at time.Time) (*db.TodoRow, error)
	SetTodoSomeday(ctx context.Context, id string, until *time.Time) (*db.TodoRow, error)
	SeeTodo(ctx context.Context, id string, at *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(ctx context.Context, id string, doneAt time.Time, reopenedAt *time.Time, at time.Time) (*db.TodoRow, bool, error)
	RetitleTodo(ctx context.Context, id, from, to string, at time.Time) (*db.TodoRow, bool, error)
}

func (b *Book) markExists(id string) bool {
	_, ok := b.Now(id)
	return ok
}

func (b *Book) publishMark(id string, row db.TodoRow) (RowEffects, bool) {
	return b.PublishRow(RowUpdateRequest{id: id, row: row})
}

// Restore writes restored_at through the personal or shared store, or on the memory row, and publishes it.
func (b *Book) Restore(ctx context.Context, id string, personal db.PersonalTodoStore) (RowEffects, bool, error) {
	now := time.Now().UTC()
	b.writing.Lock()
	defer b.writing.Unlock()
	if !b.markExists(id) {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	var row *db.TodoRow
	if personal != nil {
		r, err := personal.RestorePersonalTodo(ctx, id, now)
		if err != nil {
			return RowEffects{}, false, err
		}
		row = r
	} else if st, ok := b.storeAny().(markStore); ok {
		r, err := st.RestoreTodo(ctx, id, now)
		if err != nil {
			return RowEffects{}, false, err
		}
		row = r
	} else {
		cur, _ := b.Now(id)
		r := RowFromTodo(cur)
		r.RestoredAt = &now
		r.StateRevision++
		row = &r
	}
	effects, applied := b.publishMark(id, *row)
	if !applied {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	return effects, true, nil
}

// Someday writes the Someday mark through the personal or shared store, or on the memory row, and publishes it.
func (b *Book) Someday(ctx context.Context, id string, until *time.Time, personal db.PersonalTodoStore) (RowEffects, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	cur, ok := b.Now(id)
	if !ok {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	var row *db.TodoRow
	if personal != nil {
		r, err := b.marks.Note(personal.SetPersonalTodoSomeday(ctx, id, until))
		if err != nil {
			return RowEffects{}, false, err
		}
		row = r
	} else if st, ok := b.storeAny().(markStore); ok {
		r, err := b.marks.Note(st.SetTodoSomeday(ctx, id, until))
		if err != nil {
			return RowEffects{}, false, err
		}
		row = r
	} else {
		r := RowFromTodo(cur)
		if until != nil && r.DoneAt != nil && r.StartError == "" {
			return RowEffects{}, false, db.ErrTodoCompleted
		}
		r.SomedayUntil = until
		r.OwnerPriorityOverride = r.OwnerPriorityOverride || (until != nil && r.OwnerRequested)
		if err := b.marks.Edited(&r); err != nil {
			return RowEffects{}, false, err
		}
		row = &r
	}
	effects, applied := b.publishMark(id, *row)
	if !applied {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	return effects, true, nil
}

// See writes seen_at through the store, or on the memory row, and publishes it.
func (b *Book) See(ctx context.Context, id string, seen bool) (RowEffects, bool, error) {
	var at *time.Time
	if seen {
		now := time.Now().UTC()
		at = &now
	}
	b.writing.Lock()
	defer b.writing.Unlock()
	if !b.markExists(id) {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	var row *db.TodoRow
	if st, ok := b.storeAny().(markStore); ok {
		r, err := st.SeeTodo(ctx, id, at)
		if err != nil {
			return RowEffects{}, false, err
		}
		row = r
	} else {
		cur, _ := b.Now(id)
		r := RowFromTodo(cur)
		r.SeenAt = at
		if at == nil {
			r.AutoSeenUndone = true
		}
		r.StateRevision++
		row = &r
	}
	effects, applied := b.publishMark(id, *row)
	if !applied {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	return effects, true, nil
}

// TodoCompletion is the completion round an automatic-seen settlement belongs to.
type TodoCompletion struct {
	id                 string
	doneAt, reopenedAt *time.Time
}

func sameCompletionTime(a, c *time.Time) bool {
	if a == nil || c == nil {
		return a == c
	}
	_, ao := a.Zone()
	_, co := c.Zone()
	return a.Equal(*c) && ao == co
}

// AutoSee settles only the completion round the caller observed. It keeps the check, commit and cache update under the
// same write boundary as reopen and manual Undo.
func (b *Book) AutoSee(ctx context.Context, completed TodoCompletion) (RowEffects, bool, error) {
	now := time.Now().UTC()
	b.writing.Lock()
	defer b.writing.Unlock()
	cur, ok := b.Now(completed.id)
	if !ok || cur.AutoSeenUndone || cur.DoneAt == nil ||
		!sameCompletionTime(cur.DoneAt, completed.doneAt) ||
		!sameCompletionTime(cur.ReopenedAt, completed.reopenedAt) {
		return RowEffects{}, false, nil
	}
	var row *db.TodoRow
	if st, ok := b.storeAny().(markStore); ok {
		r, updated, err := st.AutoSeeTodo(ctx, cur.ID, *completed.doneAt, completed.reopenedAt, now)
		if err != nil || !updated {
			return RowEffects{}, false, err
		}
		row = r
	} else {
		r := RowFromTodo(cur)
		r.SeenAt = &now
		r.StateRevision++
		row = &r
	}
	effects, applied := b.publishMark(cur.ID, *row)
	if !applied {
		return RowEffects{}, false, nil
	}
	return effects, true, nil
}

// Retitle stores the title change only while the current title is from and publishes it under the write boundary.
func (b *Book) Retitle(ctx context.Context, id, from, to string) (RowEffects, bool, error) {
	now := time.Now().UTC()
	b.writing.Lock()
	defer b.writing.Unlock()
	var row db.TodoRow
	if st, ok := b.storeAny().(markStore); ok {
		r, ok, err := st.RetitleTodo(ctx, id, from, to, now)
		if err != nil || !ok {
			return RowEffects{}, false, err
		}
		row = *r
	} else {
		cur, ok := b.Now(id)
		if !ok || cur.Title != from {
			return RowEffects{}, false, nil
		}
		row = RowFromTodo(cur)
		row.Title = to
		row.UpdatedAt = now
		row.StateRevision++
	}
	effects, applied := b.PublishRow(RowUpdateRequest{
		id: id, row: row,
		guard: func(t Todo) bool { return t.Title == from },
	})
	return effects, applied, nil
}

// SomedayBasis is the owner mark revision a resume was asked under. The comparison is redone at execution under W.
type SomedayBasis struct {
	id        string
	unchanged func() bool
}

// CanTakeUp records the Someday revision before a hand-off starts.
func (b *Book) CanTakeUp(id string) SomedayBasis {
	return SomedayBasis{id: id, unchanged: b.marks.Unchanged(id)}
}

// TakeUpResumed takes the to-do off Someday when its active session is the resumed one, it still carries the mark and
// the mark is unchanged since the basis. A mark put on meanwhile stays and is reported as ErrStaysPutOff.
func (b *Book) TakeUpResumed(ctx context.Context, id, machine, session string, basis SomedayBasis) (RowEffects, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if !b.markExists(id) || basis.id != id {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	still := func() bool {
		t, ok := b.ActiveTodo([2]string{machine, session})
		return ok && t.ID == id && t.SomedayUntil != nil && basis.unchanged()
	}
	var row *db.TodoRow
	if st, ok := b.storeAny().(markStore); ok {
		r, err := b.marks.TakeOut(ctx, st, id, still)
		if err != nil {
			return RowEffects{}, false, err
		}
		row = r
	} else {
		cur, _ := b.Now(id)
		r := RowFromTodo(cur)
		if still() {
			r.SomedayUntil = nil
			r.StateRevision++
		}
		row = &r
	}
	effects, applied := b.publishMark(id, *row)
	if !applied {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	return effects, true, nil
}

// ShowCheck sets the current task check on the in-memory row under the row lock; the stage store already holds it.
func (b *Book) ShowCheck(id string, check *TodoCheck) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.rows[id]
	if t == nil {
		return false
	}
	t.Check = check
	return true
}

// ShowDelivery sets the current delivery projection on the in-memory row under the row lock.
func (b *Book) ShowDelivery(id string, delivery *stages.TodoDelivery) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.rows[id]
	if t == nil {
		return false
	}
	t.Delivery = delivery
	return true
}

// ---- idle archive fences ----

// IdleCloseFence is the root-owned close fence book the book only acquires through this narrow operation.
type IdleCloseFence interface {
	Acquire([][2]string) func()
}

func responsibleInRows(rows map[string]*Todo, targetMachine string, candidates []string, canonical func(string) string) bool {
	for _, ref := range ResponsibleSessions(rows) {
		if ref.SessionID == "" || !containsString(candidates, ref.SessionID) {
			continue
		}
		if ref.MachineID == "" || canonical(ref.MachineID) == targetMachine {
			return true
		}
	}
	return false
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// ArchiveConflict returns the open-to-do conflict message for the archive-only commit, or "" when none. It takes and
// releases the write boundary and never installs a fence.
func (b *Book) ArchiveConflict(mid string, candidates []string, canonical func(string) string) string {
	b.writing.Lock()
	defer b.writing.Unlock()
	links := b.sessionLinksForClose()
	for _, id := range candidates {
		if open, _, _, _ := links.Link(mid, id); open {
			return "session is linked to an open to-do"
		}
	}
	if b.responsibleExistsUnderWrite(canonical(mid), candidates, canonical) {
		return "session is responsible for an open to-do"
	}
	return ""
}

// ReserveIdleClose rechecks the session links under the write boundary and installs the archive fence. The returned
// cleanup releases only that fence; the write boundary is already released when it returns.
func (b *Book) ReserveIdleClose(mid string, candidates []string, canonical func(string) string, fences IdleCloseFence) (func(), string, bool) {
	b.writing.Lock()
	defer b.writing.Unlock()
	links := b.sessionLinksForClose()
	for _, id := range candidates {
		if open, _, _, _ := links.Link(mid, id); open {
			return nil, "session is linked to an open to-do", false
		}
	}
	target := canonical(mid)
	if b.responsibleExistsUnderWrite(target, candidates, canonical) {
		return nil, "session is responsible for an open to-do", false
	}
	keys := make([][2]string, 0, len(candidates))
	for _, id := range candidates {
		if id != "" {
			keys = append(keys, [2]string{target, id})
		}
	}
	return fences.Acquire(keys), "", true
}

func (b *Book) sessionLinksForClose() archiveread.SessionLinks {
	in, active := b.ArchiveInputs()
	return archiveread.BuildSessionLinks(in, active, taskapp.NormalizePRURL)
}

func (b *Book) responsibleExistsUnderWrite(targetMachine string, candidates []string, canonical func(string) string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return responsibleInRows(b.rows, targetMachine, candidates, canonical)
}

// ---- ready markers ----

func (b *Book) ResetReadyMarker(ctx context.Context, id string) {
	b.markers.ResetReady(ctx, id)
}

func (b *Book) RememberReadyMarkers(ctx context.Context, delivered []wakemarks.Delivered) {
	b.markers.RememberReady(ctx, delivered)
}

func (b *Book) ReadyRecorded(ctx context.Context, id, key string) (bool, error) {
	return b.markers.ReadyRecorded(ctx, id, key)
}

func (b *Book) PruneReadyMarkers(ctx context.Context) {
	b.markers.PruneReady(ctx, b.ClosedWakeIDs)
}

// ID returns ID without exposing request storage.
func (v SessionRefFact) ID() string { return v.id }

// Open returns Open without exposing request storage.
func (v SessionRefFact) Open() bool { return v.open }

// Origin returns Origin without exposing request storage.
func (v SessionRefFact) Origin() string { return v.origin }

// Supervisor returns Supervisor without exposing request storage.
func (v SessionRefFact) Supervisor() string { return v.supervisor }

// WithDoneAt sets DoneAt on a new TodoCompletion.
func WithTodoCompletionDoneAt(v *time.Time) func(*TodoCompletion) {
	return func(o *TodoCompletion) { o.doneAt = v }
}

// WithID sets ID on a new TodoCompletion.
func WithTodoCompletionID(v string) func(*TodoCompletion) {
	return func(o *TodoCompletion) { o.id = v }
}

// WithReopenedAt sets ReopenedAt on a new TodoCompletion.
func WithTodoCompletionReopenedAt(v *time.Time) func(*TodoCompletion) {
	return func(o *TodoCompletion) { o.reopenedAt = v }
}

// NewTodoCompletion builds a TodoCompletion request with explicit options.
func NewTodoCompletion(opts ...func(*TodoCompletion)) TodoCompletion {
	var v TodoCompletion
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// DoneAt returns DoneAt without exposing request storage.
func (v TodoCompletion) DoneAt() *time.Time { return v.doneAt }

// ID returns ID without exposing request storage.
func (v TodoCompletion) ID() string { return v.id }

// ReopenedAt returns ReopenedAt without exposing request storage.
func (v TodoCompletion) ReopenedAt() *time.Time { return v.reopenedAt }
