package book

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/proto"
)

func (b *Book) SupervisionStatus(key [2]string) (supervised, loaded bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ActiveSupervision(b.loaded, b.activeBySession, b.rows, key)
}

func (b *Book) TurnSupervised(key [2]string, start time.Time) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return TurnSupervised(b.activeBySession, b.rows, key, start)
}

// ClosedWork: see ClosedWork.
func (b *Book) ClosedWork(key [2]string) (bound bool, state string, rounds []string, latest time.Time) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ClosedWork(b.activeBySession, b.rows, key)
}

// ActiveTodoID is the open to-do session key works for, "" when there is none.
func (b *Book) ActiveTodoID(key [2]string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.activeBySession[key]
}

// WorkOwnerID: see WorkOwner.
func (b *Book) WorkOwnerID(key [2]string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return WorkOwner(b.activeBySession, b.rows, key)
}

// ActiveTodo is the open to-do session key works for, or the one whose follow-up did not start.
func (b *Book) ActiveTodo(key [2]string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.rows[b.activeBySession[key]]
	if t == nil || t.DoneAt != nil && !t.FollowUpStartFailed() {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// LastClosedTask: see LastClosedTask.
func (b *Book) LastClosedTask(key [2]string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.copyLocked(LastClosedTask(b.rows, key))
}

// LastFinishedWork: see LastFinishedWork.
func (b *Book) LastFinishedWork(key [2]string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.copyLocked(LastFinishedWork(b.rows, key))
}

func (b *Book) copyLocked(id string) (Todo, bool) {
	t := b.rows[id]
	if t == nil {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// PaneClaims: see PaneClaims.
func (b *Book) PaneClaims(id string, key [2]string, linkedAt time.Time) (cwd string, linked bool, held []SessionRef) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PaneClaims(b.rows, id, key, linkedAt)
}

func (b *Book) KnownSessions() [][2]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return KnownSessions(b.activeBySession, b.rows)
}

// AgentLinks are every Agent link, and whether the book was loaded: one that was not may still hold rows.
func (b *Book) AgentLinks() (links []todoAgentLink, loaded bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		for _, a := range t.Agents {
			a.ReleasedAt, a.DismissedAt = OwnCopy(a.ReleasedAt), OwnCopy(a.DismissedAt)
			links = append(links, todoAgentLink{TodoAgent: a, Todo: t.ID, Direction: t.DirectionID, DirectionStored: t.DirectionStored})
		}
	}
	return links, b.loaded
}

func (b *Book) Parties() []todoParties {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]todoParties, 0, len(b.rows))
	for id, t := range b.rows {
		out = append(out, todoParties{todo: id, origin: t.Origin, supervisor: t.LedBy(), open: t.DoneAt == nil, cancelled: t.Cancelled()})
	}
	return out
}

// ResponsibleSessions are the sessions responsible for an open to-do.
func (b *Book) ResponsibleSessions() []SessionRef {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ResponsibleSessions(b.rows)
}

// ArchiveInputs are the archive's to-do facts and the sessions that work for an open to-do, of one state of the book.
func (b *Book) ArchiveInputs() ([]archiveread.TodoLinkInput, map[[2]string]bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	active := make(map[[2]string]bool, len(b.activeBySession))
	for key := range b.activeBySession {
		active[key] = true
	}
	return ArchiveInputs(b.rows), active
}

func (b *Book) WorktreeOccupied(machine, path string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return WorktreeOccupied(b.rows, machine, path)
}

func (b *Book) ReviewsIn(machine, cwd string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ReviewsIn(b.rows, machine, cwd)
}

// Highlights are the open to-dos that are not quiet, and which of them each session works for.
func (b *Book) Highlights(now time.Time) (map[string]highlightsTodoInfo, map[[2]string]string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	byID := make(map[string]highlightsTodoInfo, len(b.rows))
	for id, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Quiet {
			continue
		}
		byID[id] = highlightsTodoInfo{
			title:       strings.TrimSpace(t.Title),
			urgent:      t.Urgent(now),
			directionID: strings.TrimSpace(t.DirectionID),
		}
	}
	bySession := make(map[[2]string]string, len(b.activeBySession))
	for key, id := range b.activeBySession {
		if _, ok := byID[id]; ok {
			bySession[key] = id
		}
	}
	return byID, bySession
}

// ClubRun is the open to-do that follows personal Agent session key.
func (b *Book) ClubRun(key string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if followsClubRun(t) && string(t.ExternalRun.RunID) == key {
			return copyTodoLocked(t), true
		}
	}
	return Todo{}, false
}

// ClubRunIDs are the open to-dos that follow a personal Agent run.
func (b *Book) ClubRunIDs() (ids []string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if followsClubRun(t) {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// TodoInThread is the to-do bound to th, open or done.
func (b *Book) TodoInThread(th TodoThread) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if t.Thread != nil && sameThread(*t.Thread, th) {
			return copyTodoLocked(t), true
		}
	}
	return Todo{}, false
}

func (b *Book) TopicTasks() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.rows, func(t *Todo) bool { return t.FollowsTopic() })
}

func (b *Book) LinkedPRTasks(now time.Time) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.rows, func(t *Todo) bool { return t.FollowsLinkedPRs(now) })
}

func (b *Book) PolledPRTasks(now time.Time) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.rows, func(t *Todo) bool { return t.PollsPRs(now) })
}

// RecoveryTasks are what a compacted conversation is reminded of: a worker's own to-do, else those in session's scope.
func (b *Book) RecoveryTasks(session string, main bool, worker string, isWorker bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.rows, func(t *Todo) bool { return isWorker && t.ID == worker || !isWorker && t.InScope(session, main) })
}

// SegmentTasks are the to-dos in session's scope that no hidden conversation is a party to.
func (b *Book) SegmentTasks(session string, hidden map[string]bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.rows, func(t *Todo) bool { return t.InSegmentScope(session, hidden) })
}

// HandoffTasks: see Todo.HandedOverWith.
func (b *Book) HandoffTasks(id string) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.rows, func(t *Todo) bool { return t.HandedOverWith(id) })
}

// UnsupervisedIn are the ids of direction's to-dos still going on that nobody Supervises.
func (b *Book) UnsupervisedIn(direction string) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []string
	for _, t := range b.rows {
		if t != nil && t.UnsupervisedIn(direction) {
			out = append(out, t.ID)
		}
	}
	return out
}

// LeaderTasks are the tasks leads supervise that were reviewed at or after from, or all of them, and the generation
// they were read at. With canSkip a book still at skipGen is skipped: a review is put in and the generation moved in
// one turn of the lock, so a generation read under it cannot miss one half put in.
func (b *Book) LeaderTasks(leads []string, all bool, from time.Time, canSkip bool, skipGen uint64) (tasks []Todo, gen uint64, skipped bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if gen = b.gen.Load(); canSkip && gen == skipGen {
		return nil, gen, true
	}
	return copyTodos(b.rows, func(t *Todo) bool { return t.ReviewedFor(leads, all, from) }), gen, false
}

func (b *Book) MergeRecords() []prfacts.MergedRecord {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return MergeRecords(b.rows)
}

func (b *Book) StalledTasks() []stalledTask {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []stalledTask
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		if since, ok := t.StalledSince(); ok {
			out = append(out, stalledTask{id: t.ID, title: t.Title, state: t.Supervision.State, since: since})
		}
	}
	return out
}

func (b *Book) ReviewsEndedIn(since, until time.Time) []AutoReview {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ReviewsEndedIn(b.rows, since, until)
}

// EfficiencySamples are the throughput samples of every to-do but the concerns; the window is [since, until).
func (b *Book) EfficiencySamples(since, until time.Time) []efficiencySample {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]efficiencySample, 0, len(b.rows))
	for _, t := range b.rows {
		if t != nil && !t.IsConcern() {
			out = append(out, efficiencySampleOf(t, since, until))
		}
	}
	return out
}

// ColdCandidates are the to-dos whose lifecycle the light count asks the store for.
func (b *Book) ColdCandidates(now time.Time) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return traytell.ColdLifecycleCandidates(len(b.rows), now, func(yield func(string, bool, *time.Time)) {
		for _, t := range b.rows {
			if t != nil {
				yield(t.ID, t.ClosedForGood(), t.DoneAt)
			}
		}
	})
}

func (b *Book) LiveTodos(now time.Time, nonClosed map[string]string) LiveTodos {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := LiveTodos{countAbsent: b.window.ColdCountLocked()}
	out.iDs, out.coldDone = traytell.SelectLiveIDs(len(b.rows), now, func(yield func(string, bool, *time.Time, string, bool, string, []string)) {
		for _, t := range b.rows {
			if t != nil {
				yield(t.ID, traytell.CanonicalClosed(nonClosed[t.ID], t.ClosedForGood()), t.DoneAt, t.Origin, len(t.Agents) > 0, t.PartOf, t.After)
			}
		}
	})
	out.rows = make([]ListedTodo, 0, len(out.iDs))
	for id := range out.iDs {
		if t := b.rows[id]; t != nil {
			out.rows = append(out.rows, ListedTodo{todo: copyTodoLocked(t), hasChildren: len(b.childrenByTodo[id]) > 0})
		}
	}
	return out
}

// SupersededCutoffs maps the book to fleetstate's cutoff rule. Every reader of a generation shares the map.
func (b *Book) SupersededCutoffs(now time.Time) map[[2]string]time.Time {
	return b.cutoffs.Read(b.gen.Load(), now, func(read func(uint64, map[string]*Todo)) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		read(b.gen.Load(), b.rows)
	}, func(t *Todo) fleetstate.OwnedTask {
		agents := make([]fleetstate.OwnedAgent, len(t.Agents))
		for i, a := range t.Agents {
			agents[i] = fleetstate.NewOwnedAgentAt(a.MachineID, a.SessionID, a.ReleasedAt, a.DismissedAt)
		}
		return fleetstate.NewOwnedTaskAt(t.ClosedForGood(), t.DoneAt, agents)
	})
}

func (b *Book) OriginWork(now time.Time, holds briefingHolds, starting func(string) bool) map[string]proto.WorkState {
	return b.workCache.TodoWorkCached(now, b.gen.Load(), b.workSource(holds, starting))
}

// DecorateWork writes the to-do work each listed conversation opened; linked are the children the fold already counts.
func (b *Book) DecorateWork(list []proto.Session, now time.Time, holds briefingHolds, starting func(string) bool, linked map[string]proto.SessionChildren) {
	b.workCache.DecorateCached(list, now, b.gen.Load(), b.workSource(holds, starting), linked)
}

func (b *Book) Supervises(session string, holds briefingHolds, starting func(string) bool) bool {
	return b.workCache.Supervising(session, b.gen.Load(), b.workSource(holds, starting))
}

func (b *Book) workSource(holds briefingHolds, starting func(string) bool) func(func(uint64, convworkapply.TodoSource)) {
	return func(fill func(uint64, convworkapply.TodoSource)) {
		held := holds()
		b.mu.RLock()
		defer b.mu.RUnlock()
		fill(b.gen.Load(), func(yield convworkapply.TodoYield) {
			for _, t := range b.rows {
				if t == nil {
					continue
				}
				h, until := held(t.ID)
				phase, wait := t.EffectiveRuntime()
				yield(SupervisorOf(*t), t.Origin, t.DoneAt, t.StartError, wait, t.DoneBy, t.CancelledAt, phase, t.Supervision.WorkStateOf(*t), t.HasWorkWithoutPhase(starting), h, until)
			}
		})
	}
}

func (b *Book) SessionIndex() fleetinventory.TodoIndexSnapshot {
	return b.indexCache.Snapshot(b.gen.Load(), b.indexSource)
}

// Reviewers are the review sessions linked to the to-dos and those of keys, which are the explicit reviews at rev.
func (b *Book) Reviewers(rev uint64, keys map[[2]string]bool) map[[2]string]bool {
	return b.indexCache.Reviewers(b.gen.Load(), rev, keys, b.indexSource)
}

func (b *Book) ReviewersOn(machine string, rev uint64, keys map[[2]string]bool) map[string]bool {
	return b.indexCache.ReviewersForMachine(b.gen.Load(), rev, machine, keys, b.indexSource)
}

func (b *Book) indexSource(fill func(uint64, func() fleetinventory.TodoIndexSnapshot)) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	fill(b.gen.Load(), b.buildIndexLocked)
}

func (b *Book) buildIndexLocked() fleetinventory.TodoIndexSnapshot {
	return TodoIndexSnapshot(b.rows)
}

// SetOrigin moves to-do id to conversation origin. Every other writer that takes a stored row leaves the origin alone.
func (b *Book) SetOrigin(id, origin string) {
	b.mu.Lock()
	defer b.unlockMutated(id)
	if t := b.rows[id]; t != nil {
		t.Origin = origin
	}
}

// SetProgressLine puts line on to-do id's progress while that is still the report made at at, and says whether it was.
// The ledger is replaced, not edited: readers may hold the one before.
func (b *Book) SetProgressLine(id string, at time.Time, line string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.rows[id]
	if t == nil || t.Supervision == nil || t.Supervision.Progress == nil || !t.Supervision.Progress.At.Equal(at) {
		return false
	}
	v := t.Supervision.Clone()
	v.Progress.Line = line
	t.Supervision = v
	return true
}

// SetFollowedPRs takes the earlier PRs of the stage st, which name no session and move no lifecycle.
func (b *Book) SetFollowedPRs(id string, st stages.TodoStage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t := b.rows[id]; t != nil {
		t.PRs, t.OtherPRs = st.PRs, st.OtherPRFacts()
	}
}

func (b *Book) SetStage(id string, st stages.TodoStage) {
	b.mu.Lock()
	defer b.unlockMutated(id)
	if t := b.rows[id]; t != nil {
		t.Stage, t.PRURL, t.PRs, t.StageKind, t.StageVerified = st.Stage, st.PR, st.PRs, st.Kind, st.Verified
		t.PRStatus, t.OtherPRs = st.PRStatus, st.OtherPRFacts()
		t.Delivery = st.Delivery
		applyRuntime(st, t)
	}
}
