package book

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	sourceLeader = "leader"
	sourceWorker = "worker"
)

// OpenSupervisedTask reports whether row is an open supervised task that holds its Agents.
func OpenSupervisedTask(row *Todo) bool {
	return row != nil && row.CancelledAt == nil && !row.ClosedForGood() &&
		row.Supervision != nil && row.Supervision.Supervisor != ""
}

// TodoIndexSnapshot builds the index snapshot from the live row map while the caller holds the book lock.
func TodoIndexSnapshot(rows map[string]*Todo) fleetinventory.TodoIndexSnapshot {
	var b fleetinventory.TodoIndexBuilder
	for _, t := range rows {
		if t == nil {
			continue
		}
		openOrFailed := t.DoneAt == nil || t.StartError != ""
		b.AddTodo(t.ID, t.Origin, openOrFailed)
		for _, a := range t.Agents {
			b.AddAgent(t.ID, a.MachineID, a.SessionID, a.Source == SourceReview, a.Source == sourceLeader, !openOrFailed)
		}
	}
	return b.Build()
}

// FollowerLinks returns active Agents of open supervised tasks, canonicalized by machine.
func FollowerLinks(rows map[string]*Todo, indexedIDs []string, useIndex bool, canonical func(string) string) map[[2]string]bool {
	var agents [][2]string
	add := func(t *Todo) {
		if !OpenSupervisedTask(t) {
			return
		}
		for _, a := range t.Agents {
			if a.Active() {
				agents = append(agents, [2]string{a.MachineID, a.SessionID})
			}
		}
	}
	if useIndex {
		for _, id := range indexedIDs {
			add(rows[id])
		}
	} else {
		for _, t := range rows {
			add(t)
		}
	}
	out := make(map[[2]string]bool, len(agents))
	for _, key := range agents {
		out[[2]string{canonical(key[0]), key[1]}] = true
	}
	return out
}

// LeaderProjects tallies the project each supervisor's tasks are filed under.
func LeaderProjects(rows map[string]*Todo) map[string]string {
	return convpins.TallyLeaderProjects(func(add func(string, string, time.Time)) {
		for _, t := range rows {
			if t != nil && t.Supervision != nil {
				add(t.Supervision.Supervisor, t.Project, t.CreatedAt)
			}
		}
	})
}

// SpaceAgent records one active agent membership relevant to a task workspace.
type SpaceAgent struct {
	MachineID string
	SessionID string
	Source    string
	TaskID    string
	Via       string
	Done      bool
}

// SpaceRoots builds the task-space placement index from all rows.
func SpaceRoots(rows map[string]*Todo, machine, only string) *fleetinventory.TaskSpaceRoots {
	roots := fleetinventory.NewTaskSpaceRoots(machine, only)
	for _, todo := range rows {
		if todo == nil {
			continue
		}
		for _, agent := range todo.Agents {
			if agent.Active() {
				roots.Record(agent.MachineID, agent.SessionID, agent.Source, todo.ID, agent.Via, todo.DoneAt != nil)
			}
		}
	}
	return roots
}

// SpaceMachines returns the canonical machines with active agents under root.
func SpaceMachines(rows map[string]*Todo, root string, canonical func(string) string) map[string]bool {
	out := map[string]bool{}
	for _, todo := range rows {
		if todo == nil {
			continue
		}
		for _, agent := range todo.Agents {
			belongs := agent.Source == sourceLeader && todo.ID == root ||
				agent.Source == sourceWorker && agent.Via == root
			if belongs && agent.ReleasedAt == nil && agent.DismissedAt == nil {
				out[canonical(agent.MachineID)] = true
			}
		}
	}
	return out
}

// SpaceActivitySeen is the session activity snapshot supplied by the workspace owner.
type SpaceActivitySeen struct {
	Stopped  bool
	LastStop time.Time
}

// SpaceActivity reports whether root's agents or the supplied workspace sessions are still active.
func SpaceActivity(rows map[string]*Todo, root, workspace string, lists map[string][]proto.Session, seen map[[2]string]SpaceActivitySeen, canonical func(string) string) (busy bool, retired map[[2]string]bool) {
	rowByKey := map[[2]string]proto.Session{}
	for machine, sessions := range lists {
		for _, row := range sessions {
			rowByKey[[2]string{machine, row.SessionID}] = row
		}
	}
	retired = map[[2]string]bool{}
	for _, todo := range rows {
		if todo == nil {
			continue
		}
		for _, agent := range todo.Agents {
			belongs := agent.Source == sourceLeader && todo.ID == root ||
				agent.Source == sourceWorker && agent.Via == root
			if !belongs || agent.ReleasedAt != nil || agent.DismissedAt != nil {
				continue
			}
			key := [2]string{canonical(agent.MachineID), agent.SessionID}
			if _, listed := lists[key[0]]; !listed {
				busy = true
				continue
			}
			row, ok := rowByKey[key]
			if !ok || row.PaneID == "" || row.Status == proto.StatusOffline {
				retired[key] = true
				continue
			}
			if watched := seen[key]; watched.Stopped && !watched.LastStop.IsZero() && !row.UpdatedAt.After(watched.LastStop) {
				retired[key] = true
				continue
			}
			busy = true
		}
	}
	if busy {
		return true, retired
	}
	for key, row := range rowByKey {
		if workspace != "" && row.WorkspaceID == workspace && row.PaneID != "" &&
			row.Status != proto.StatusOffline && !retired[key] {
			return true, retired
		}
	}
	return false, retired
}

// AfterCycleReachable reports whether the supplied todo's After edges can reach a cycle in rows.
func AfterCycleReachable(rows map[string]*Todo, todo Todo) bool {
	visiting := map[string]bool{todo.ID: true}
	visited := make(map[string]bool)
	var walk func(string) bool
	walk = func(id string) bool {
		if visiting[id] {
			return true
		}
		node := rows[id]
		if visited[id] || node == nil {
			return false
		}
		visiting[id] = true
		if slices.ContainsFunc(node.After, walk) {
			return true
		}
		delete(visiting, id)
		visited[id] = true
		return false
	}
	return slices.ContainsFunc(todo.After, walk)
}
