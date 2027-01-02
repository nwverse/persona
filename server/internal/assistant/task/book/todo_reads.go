package book

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// OpenSessionTask returns the open row bound to the session, copied for callers.
func (b *Book) OpenSessionTask(machine, sid string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenSessionTask(b.rows, b.activeBySession, machine, sid)
}

func (b *Book) InboxLinkSource(hasDB bool) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return InboxLinkSourceState(b.rows, b.loaded, hasDB)
}

func (b *Book) InboxTodoBacklinks(ids []string) []db.InboxTodoLink {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return InboxBacklinks(b.rows, ids)
}

func (b *Book) HandoffRefs() []taskapp.HandoffTaskRef {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return HandoffRefs(b.rows)
}

func (b *Book) UnresolvedTasksForTerminal(excludeTaskID string) (func(string) bool, map[string][]string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return UnresolvedTaskIndex(b.rows, excludeTaskID)
}

func (b *Book) TerminalRows() (map[string]Todo, map[string]taskapp.TerminalEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return TerminalRows(b.rows)
}

func (b *Book) LinkedTodos(machine, session string, sameMachine func(string, string) bool) (map[string]Todo, map[string]bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return LinkedTodos(b.rows, machine, session, sameMachine)
}

func (b *Book) WorkspaceHierarchyRows(id string) (string, map[string]bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	task := b.rows[id]
	if task == nil {
		return "", nil
	}
	return task.PartOf, b.todoNeighborIDsLocked(task)
}

func (b *Book) LineageStep(id string, cold map[string]Todo) (LineageStep, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	row := b.rows[id]
	if row == nil {
		coldRow, ok := cold[id]
		if !ok {
			return LineageStep{}, false
		}
		row = &coldRow
	}
	return LineageStepFromRow(id, row)
}

func (b *Book) BriefIsCold(id string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return BriefIsCold(b.history, id)
}

func (b *Book) ColdInventory() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ColdInventory(b.window.Enabled(), b.history.HasCold())
}

func (b *Book) SpaceRoots(machine, only string) *fleetinventory.TaskSpaceRoots {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SpaceRoots(b.rows, machine, only)
}

func (b *Book) SpaceAgents(root string) [][2]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SpaceAgents(b.rows, root)
}

func (b *Book) WaitsAfter(todoID string, after []string, targetID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return WaitsAfter(b.rows, todoID, after, targetID)
}

func (b *Book) StoppedHolders(machine string, sessions []proto.Session) []TodoAgent {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return StoppedHolders(b.rows, machine, sessions)
}

func (b *Book) MergeTrainRows() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return MergeTrainRows(b.rows)
}

func (b *Book) JourneyNeighbors(todo Todo) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return JourneyNeighbors(b.rows, todo)
}

// ClosedWakeIDs returns the batch todo ids that are missing or done, reading the book under its read lock. It returns
// nil when the book has not loaded so callers never prune against an empty snapshot. Each marker family calls this
// exactly once per prune batch while holding its own marker lock.
func (b *Book) ClosedWakeIDs(ids []string) map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.loaded {
		return nil
	}
	var closed map[string]bool
	for _, id := range ids {
		t := b.rows[id]
		if t == nil || t.DoneAt != nil {
			if closed == nil {
				closed = map[string]bool{}
			}
			closed[id] = true
		}
	}
	return closed
}

func (b *Book) LocalBlockerPRFacts() map[string]BlockerPRFact {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return LocalBlockerFacts(b.rows)
}

func (b *Book) PendingDecisionInputs() ([]Todo, map[string]string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PendingDecisionInputs(b.rows)
}

func (b *Book) RowSnapshot(id string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return RowSnapshot(b.rows, id)
}

func (b *Book) PieceRefs(id string, p pieceEdit) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PieceRefs(b.rows, id, p.PartOf, p.After)
}

func (b *Book) CheckPiecesNow(id string, p pieceEdit, extVerdicts map[string]uint8) (db.TodoEdit, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return CheckPiecesNow(b.rows, id, p.PartOf, p.After, extVerdicts)
}

// RemindWakeup is the channel that wakes remindLoop (the todos changed).
func (b *Book) RemindWakeup() chan struct{} {
	b.remindOnce.Do(func() { b.remindWake = make(chan struct{}, 1) })
	return b.remindWake
}

func (b *Book) UniqueLeaderSupervisor(machine, session string) (string, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return UniqueLeaderSupervisor(b.rows, machine, session)
}

func (b *Book) PlanPrerequisites(tasks []PrerequisiteTask) (todos []Todo, idsByTask [][]wireids.TodoID, todoIDs []string, targets map[wireids.TodoID]projection.BlockerTodo, siblings map[wireids.TodoID]string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PlanPrerequisites(b.rows, tasks)
}

func (b *Book) ResolveBlockerTargets(targets map[wireids.TodoID]projection.BlockerTodo, fallback string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	ResolveBlockerTargets(b.rows, targets, fallback)
}

// indexTodoLocked records or removes the indexed facts of a to-do. The book lock is held.
func (b *Book) indexTodoLocked(t *Todo, add bool) {
	b.touched(t.ID)
	index := func(m *todoMembership, key string) {
		records.Membership((*map[string]map[string]struct{})(m), key, t.ID, add)
	}
	if t.PartOf != "" && t.PartOf != t.ID {
		index(&b.childrenByTodo, t.PartOf)
	}
	for _, key := range todoWorkIdentityKeys(t) {
		index(&b.byWorkIdentity, key)
	}
	if t.DoneAt != nil {
		for _, key := range todoRelatedKeys(t) {
			index(&b.closedByRelation, key)
		}
	}
}

// todoNeighborIDsLocked selects the row, its known parent and its immediate children.
func (b *Book) todoNeighborIDsLocked(t *Todo) map[string]bool {
	return records.Neighbors(b.rows, t.ID, t.PartOf, b.childrenByTodo[t.ID])
}

func (b *Book) SupersededRelatedGroups(candidates []Todo) [][]Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SupersededRelatedGroups(b.rows, b.byWorkIdentity, b.closedByRelation, candidates)
}

// The proposed or approved edges override the saved candidate's edges. Reject cycles anywhere reachable from it.
func (b *Book) AfterCycleReachable(todo Todo) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return AfterCycleReachable(b.rows, todo)
}

func (b *Book) KnownRow(id string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return KnownRow(b.rows, id)
}

func (b *Book) SpaceHolder(key string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SpaceHolder(b.spacesByKey, key)
}

func (b *Book) SpaceLinks(id, machine, key string) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SpaceLinkSessions(b.rows, id, machine, key)
}

func (b *Book) OpenTodoLike(title, kind, dueDate, project string, dueAt *time.Time) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenTodoLike(b.rows, title, kind, dueDate, project, dueAt)
}

func (b *Book) PartOfParents() map[string]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PartOfParents(b.rows)
}

func (b *Book) WithActiveRunsRead(fn func(map[[2]string]string, map[string]*Todo)) {
	b.mu.RLock()
	active := make(map[[2]string]string, len(b.activeBySession))
	for key, id := range b.activeBySession {
		active[key] = id
	}
	rows := make(map[string]*Todo, len(b.rows))
	for id, row := range b.rows {
		if row != nil {
			cp := CopyTodo(row)
			rows[id] = &cp
		}
	}
	b.mu.RUnlock()
	fn(active, rows)
}

func (b *Book) RunsOn(machine string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return RunsOn(b.activeBySession, machine)
}

func (b *Book) AffectedByMachines(machines map[string]bool) map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return AffectedByMachines(b.rows, b.childrenByTodo, b.activeBySession, machines)
}

func (b *Book) AroundIDs(heads map[string]bool) map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return AroundIDs(b.rows, b.childrenByTodo, heads)
}

func (b *Book) DetailNeighborhood(id string, directions bool) (map[string]bool, []Todo) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return DetailNeighborhood(b.rows, b.childrenByTodo, id, directions)
}

// touched and unlockMutated name the to-dos whose agents or lifecycle changed, or none when any may have (b.mu held).
func (b *Book) touched(ids ...string) { b.cutoffs.Touch(ids...); b.gen.Add(1) }

func (b *Book) unlockMutated(ids ...string) { b.touched(ids...); b.mu.Unlock() }

func (b *Book) bumpGen() {
	if b.gen.Load() != 0 {
		b.gen.Add(1)
	}
}

// Warm restores details before a writer can replace a historical ledger.
func (b *Book) Warm(ctx context.Context, id string) error {
	if err := b.window.Ensure(ctx, id); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.history.WarmLocked(ctx, &b.mu, id, func(notes string, v *Supervision, restoreNotes bool) bool {
		if t := b.rows[id]; t != nil {
			if v == nil && t.Supervision != nil {
				return false
			}
			if restoreNotes {
				t.Notes = notes
			}
			if v != nil && t.Supervision != nil {
				v = OwnCopy(v)
				v.Progress = t.Supervision.Progress
			}
			t.Supervision = v
		}
		return true
	})
}

func (b *Book) read(ctx context.Context, ids map[string]bool, keep func(*Todo) bool, tx ...records.TodoReader) ([]Todo, error) {
	return projectBookRows(ctx, b, ids, keep, func(t Todo) Todo { return t }, tx...)
}

// OpenWork copies the to-dos neither done nor cancelled, by id; the owner's ask rows only when withAsks is set.
func (b *Book) OpenWork(withAsks bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenWork(b.rows, withAsks)
}

// Resident is Book.Now's in-memory projection for a to-do already in memory. It never reads the store, so a
// transaction may call it.
func (b *Book) Resident(id string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if t, ok := b.rows[id]; ok {
		return copyTodoLocked(t), true
	}
	return Todo{}, false
}

// ResidentForAnswer rereads one row at the decision-answer write boundary. The write lock orders it with other
// book row mutations.
func (b *Book) ResidentForAnswer(id string) (Todo, bool) {
	b.writing.Lock()
	defer b.writing.Unlock()
	return b.Resident(id)
}

// StopHeld runs the main taskapp stop-ownership check under the book's existing write lock.
func (b *Book) StopHeld(todoID string, names []string, linked func() bool, owner func(string) string,
	fence func([]string) func(), stop func() error) error {
	return taskapp.StopHeld(&b.writing, todoID, names, linked, owner, fence, stop)
}

// RelatedToSession copies every to-do tied to session as its origin or supervisor, or through one of its bound
// agents, open or completed. The origin visibility gate uses the copies after releasing the lock.
func (b *Book) RelatedToSession(session string) []Todo {
	var related []Todo
	b.mu.RLock()
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		matched := t.Origin == session || (t.Supervision != nil && t.Supervision.Supervisor == session)
		if !matched {
			for _, ag := range t.Agents {
				if ag.SessionID == session {
					matched = true
					break
				}
			}
		}
		if matched {
			related = append(related, copyTodoLocked(t))
		}
	}
	b.mu.RUnlock()
	return related
}

// dropSpaceLocked takes a space off t with the agent links it brought, whose sessions then work for t no more (b.mu held).
func (b *Book) dropSpaceLocked(t *Todo, machineID, space string, now time.Time) {
	var keptSpaces []TodoSpace
	for _, sp := range t.Spaces {
		if !(sp.MachineID == machineID && sp.Space == space) {
			keptSpaces = append(keptSpaces, sp)
		}
	}
	var keptAgents []TodoAgent
	for _, a := range t.Agents {
		if a.Source != "space" || a.Via != spaceKey(machineID, space) {
			keptAgents = append(keptAgents, a)
		} else if key := [2]string{a.MachineID, a.SessionID}; b.activeBySession[key] == t.ID {
			delete(b.activeBySession, key)
		}
	}
	t.Spaces, t.Agents, t.UpdatedAt = keptSpaces, keptAgents, now
	b.touched(t.ID)
}

func (b *Book) applyStartFailureLocked(t *Todo, doneAt *time.Time, startError string, updatedAt time.Time, stateRevision int64) {
	b.indexTodoLocked(t, false)
	t.ApplyCompletion(doneAt, "", "", startError)
	t.UpdatedAt, t.StateRevision = updatedAt, cmp.Or(stateRevision, t.StateRevision)
	b.indexTodoLocked(t, true)
}

// ActiveTodoForSession returns the open todo id and title bound to a machine/session, taking the todo-book read lock.
func (b *Book) ActiveTodoForSession(machineID, sessionID string) (string, string) {
	if machineID == "" || sessionID == "" {
		return "", ""
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	todoID := b.activeBySession[[2]string{machineID, sessionID}]
	if todoID == "" {
		return "", ""
	}
	if t := b.rows[todoID]; t != nil {
		return todoID, t.Title
	}
	return todoID, ""
}

func (b *Book) ImageData(todoID, imageID string) (string, string, []byte, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ImageData(b.rows, todoID, imageID)
}

// Detail is the full read of one row, including cold history. It pins the read view for the duration of the lookup.
func (b *Book) Detail(ctx context.Context, id string) (Todo, bool, error) {
	defer b.window.Pin()()
	if err := b.window.Ensure(ctx, id); err != nil {
		return Todo{}, false, err
	}
	b.mu.RLock()
	t := b.rows[id]
	if t == nil {
		b.mu.RUnlock()
		return Todo{}, false, nil
	}
	if !b.history.Cold(id) {
		out := CopyTodo(t)
		b.mu.RUnlock()
		return out, true, nil
	}
	b.mu.RUnlock()
	rows, err := b.read(ctx, map[string]bool{id: true}, nil)
	if err != nil {
		return Todo{}, false, err
	}
	if len(rows) == 0 {
		// A list may omit corrupt history. A writer must not invent a replacement.
		return Todo{}, false, errors.New("cannot load historical to-do " + id)
	}
	return rows[0], true, nil
}

// listForConversation returns the tasks opened from conversation ("*": any), applying the wildcard and origin
// filters shared by the named reads. nil keep copies every matching row. It is the private shared selection behind
// the named reads.
func (b *Book) listForConversation(ctx context.Context, conversation string, keep func(*Todo) bool) []Todo {
	if conversation == "*" && keep != nil {
		ctx = records.ForLiveWork(ctx)
	}
	list, _ := b.read(ctx, nil, func(t *Todo) bool {
		return !isAskTodo(t.ID) && (conversation == "*" && taskapp.WildcardTracked(t.Origin, t.Supervision != nil) || conversation != "*" && t.Origin == conversation) && (keep == nil || keep(t))
	})
	return list
}

// TrackedHeaders is the wildcard tracked header projection under one read lock. keep receives detached rows.
func (b *Book) TrackedHeaders(keep func(Todo) bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return records.SelectLocked(b.rows, nil, func(t *Todo) bool {
		return !isAskTodo(t.ID) && taskapp.WildcardTracked(t.Origin, t.Supervision != nil) && (keep == nil || keep(CopyTodo(t)))
	}, func(t *Todo) (Todo, bool) { return CopyTodo(t), true })
}

// Ensure warms the read view for one id without exposing the window.
func (b *Book) Ensure(ctx context.Context, id string) error {
	return b.window.Ensure(ctx, id)
}

// Now is the in-memory projection for state and linkage checks after warming one id. A failed warm keeps the old
// zero,false result; Resident itself never reads the store, so a transaction may call it.
func (b *Book) Now(id string) (Todo, bool) {
	if err := b.Ensure(context.Background(), id); err != nil {
		return Todo{}, false
	}
	return b.Resident(id)
}

// ClosedForGoodNow is Now(id).ClosedForGood() without the copy: a list build asks it for every row. ok reports whether
// Now would have found the row.
func (b *Book) ClosedForGoodNow(id string) (closed, ok bool) {
	if err := b.Ensure(context.Background(), id); err != nil {
		return false, false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	t, ok := b.rows[id]
	if !ok {
		return false, false
	}
	return t.ClosedForGood(), true
}

// WindowPin holds the read-view pin for the caller's multi-step read. It is not the row lock; callers must release it.
func (b *Book) WindowPin() func() { return b.window.Pin() }
