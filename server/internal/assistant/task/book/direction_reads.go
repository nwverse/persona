package book

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
)

func (b *Book) ResourceLockCount(machineID, lock string, canonical func(string) string) int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	count := 0
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Cancelled() || !strings.EqualFold(t.ResourceLock, lock) {
			continue
		}
		if slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.Active() && canonical(a.MachineID) == machineID
		}) {
			count++
		}
	}
	return count
}

func (b *Book) OpenSupervisorIDs() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenSupervisorIDs(b.rows)
}

func (b *Book) SupervisorGroups(ids map[string]bool) map[string][]Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return SupervisorGroups(b.rows, ids)
}

func (b *Book) OpenSupervisedTaskID(taskID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenSupervisedTask(b.rows[taskID])
}

func (b *Book) TaskFollowers(canonical func(string) string) TaskFollowers {
	b.mu.RLock()
	gen := b.gen.Load()
	var indexedIDs []string
	if gen != 0 {
		indexedIDs = b.indexCache.SnapshotLocked(gen, func() fleetinventory.TodoIndexSnapshot {
			return TodoIndexSnapshot(b.rows)
		}).OpenOrFailedIDs()
	}
	links := FollowerLinks(b.rows, indexedIDs, gen != 0)
	b.mu.RUnlock() // resolving an alias can read the store
	out := make(TaskFollowers, len(links))
	for _, link := range links {
		out[[2]string{canonical(link[0]), link[1]}] = true
	}
	return out
}

func (b *Book) DirectionTreeRows(canonical func(string) string) []Todo {
	return resolvingAliases(canonical, func(aliases map[string]string) ([]Todo, []string) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		gen := b.gen.Load()
		var snap fleetinventory.TodoIndexSnapshot
		if gen != 0 {
			snap = b.indexCache.SnapshotLocked(gen, func() fleetinventory.TodoIndexSnapshot {
				return TodoIndexSnapshot(b.rows)
			})
		}
		return DirectionTreeRows(b.rows, b.childrenByTodo, b.byWorkIdentity, b.closedByRelation, snap, gen != 0, aliases)
	})
}

func (b *Book) TreeRows() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	rows, _ := DirectionTreeRows(b.rows, b.childrenByTodo, b.byWorkIdentity, b.closedByRelation, fleetinventory.TodoIndexSnapshot{}, false, nil)
	return rows
}

func (b *Book) ClosedDirectionRows(snap fleetinventory.TodoIndexSnapshot, initial map[string]bool, canonical func(string) string) []Todo {
	return resolvingAliases(canonical, func(aliases map[string]string) ([]Todo, []string) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		return ClosedDirectionRows(b.rows, snap, initial, aliases)
	})
}

// LeaderProjects is, for each conversation that Supervises tasks, the knowledge-base project most of its tasks are
// filed under (ties: the most recent task's); "" when none is. A direction the hub files itself starts there.
func (b *Book) LeaderProjects() map[string]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return LeaderProjects(b.rows)
}

func (b *Book) SessionTodoID(machine, session string, canonical func(string) string) string {
	b.mu.RLock()
	id, elsewhere := SessionTodoID(b.activeBySession, machine, session)
	b.mu.RUnlock() // resolving an alias can read the store
	if id != "" || len(elsewhere) == 0 {
		return id
	}
	canon := canonical(machine)
	for other, id := range elsewhere {
		if canonical(other) == canon {
			return id
		}
	}
	return ""
}

func (b *Book) HasBoostedReady(dirID string, leaders []string, policy string, now time.Time) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return HasBoostedReady(b.rows, dirID, leaders, policy, now)
}

func (b *Book) PullCandidates(dirID string, leaders []string, policy string, now time.Time) (ready, notReady []Todo, resting int, pendingDecision bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PullCandidates(b.rows, dirID, leaders, policy, now)
}

func (b *Book) ActiveGroupAgents() map[string][]TodoAgent {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ActiveGroupAgents(b.rows)
}

func (b *Book) RepoTaskIDs(dirID string, leaders []string) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return RepoTaskIDs(b.rows, dirID, leaders)
}

func (b *Book) QualityRecords(dirID string, leaders []string, now time.Time) []autopull.QualityRecord {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return QualityRecords(b.rows, dirID, leaders, now)
}

func (b *Book) BacklogCandidates(self, excludeTodoID, taskDir string, leaders []string, now time.Time) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return BacklogCandidates(b.rows, self, excludeTodoID, taskDir, leaders, now)
}

func (b *Book) BusyTasks() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return BusyTasks(b.rows)
}

func (b *Book) PatrolTasks() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PatrolTasks(b.rows)
}

func (b *Book) SetDispatchIsolation(todoID, lock string, toolEnv map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.rows[todoID]
	if t == nil {
		return
	}
	if lock != "" {
		t.ResourceLock = lock
	}
	if len(toolEnv) > 0 {
		t.ToolEnv = maps.Clone(toolEnv)
	}
}

func (b *Book) PlanRequestGate(todoID, reuseTodo, partOf string, after []string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PlanRequestGate(b.rows, &b.deleted, todoID, reuseTodo, partOf, after)
}

func (b *Book) HasRequestGate(rootID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return HasRequestGate(b.rows, &b.deleted, rootID)
}

func (b *Book) PlanParentCandidates(currentID, self string, isLeader bool, recentSince time.Time) (book map[string]Todo, owned []string, recent []Todo, openAgents map[[2]string]bool, latestDone map[[2]string]time.Time) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PlanParentCandidates(b.rows, b.activeBySession, currentID, self, isLeader, recentSince)
}
