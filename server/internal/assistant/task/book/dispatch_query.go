package book

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/duphints"
)

// DispatchCandidates returns open reusable rows owned by self, excluding a plan and cancelled/failed rows.
func DispatchCandidates(rows map[string]*Todo, self, excludePlanID string) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.Cancelled() || row.FailedStart() ||
			(excludePlanID != "" && row.PlanID == excludePlanID) {
			continue
		}
		if row.Origin == self || (row.Supervision != nil && row.Supervision.Supervisor == self) {
			out = append(out, CopyTodo(row))
		}
	}
	return out
}

func duplicateTodo(row *Todo) duphints.Todo {
	agents := make([]duphints.Agent, 0, len(row.Agents))
	for _, agent := range row.Agents {
		agents = append(agents, duphints.NewAgent(agent.MachineID, agent.SessionID, agent.Cwd, agent.Active()))
	}
	supervisor := ""
	if row.Supervision != nil {
		supervisor = row.Supervision.Supervisor
	}
	if supervisor == "" {
		supervisor = row.Origin
	}
	return duphints.NewTodo(row.ID, row.Title, row.Notes, row.PRURL, supervisor, row.DoneAt != nil, agents...)
}

// MachineDuplicates returns open non-cancelled rows with an active agent on machine.
func MachineDuplicates(rows map[string]*Todo, machine string) []duphints.Todo {
	out := make([]duphints.Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() {
			continue
		}
		if slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
			return agent.Active() && agent.MachineID == machine
		}) {
			out = append(out, duplicateTodo(row))
		}
	}
	return out
}

// OpenDuplicates returns open rows except the tasks named in own.
func OpenDuplicates(rows map[string]*Todo, own map[string]bool) []duphints.Todo {
	out := make([]duphints.Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || own[row.ID] {
			continue
		}
		out = append(out, duplicateTodo(row))
	}
	return out
}

// ReuseCandidate is an active agent session on a row the caller opened or supervises.
type ReuseCandidate struct {
	TodoID    string
	TodoTitle string
	MachineID string
	SessionID string
	Cwd       string
}

func reuseCandidates(rows map[string]*Todo, self, cwd string, requireOverlap bool) []ReuseCandidate {
	out := make([]ReuseCandidate, 0)
	seen := map[string]bool{}
	for _, row := range rows {
		if row == nil || row.DoneAt != nil ||
			(row.Origin != self && (row.Supervision == nil || row.Supervision.Supervisor != self)) {
			continue
		}
		for _, agent := range row.Agents {
			if !agent.Active() {
				continue
			}
			if requireOverlap && !dispatchmatch.DirsOverlap(agent.Cwd, cwd) {
				continue
			}
			key := agent.MachineID + "/" + agent.SessionID
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ReuseCandidate{
				TodoID: row.ID, TodoTitle: row.Title, MachineID: agent.MachineID,
				SessionID: agent.SessionID, Cwd: agent.Cwd,
			})
		}
	}
	return out
}

// ActiveReuseCandidates returns active agents on caller-owned open rows.
func ActiveReuseCandidates(rows map[string]*Todo, self string) []ReuseCandidate {
	return reuseCandidates(rows, self, "", false)
}

// CwdReuseCandidates returns active agents whose working directory overlaps cwd.
func CwdReuseCandidates(rows map[string]*Todo, self, cwd string) []ReuseCandidate {
	return reuseCandidates(rows, self, cwd, true)
}

// SessionTodoID finds the active binding, including an alias machine key.
func SessionTodoID(active map[[2]string]string, machine, session string, canonical func(string) string) string {
	key := [2]string{machine, session}
	if id := active[key]; id != "" {
		return id
	}
	canon := canonical(machine)
	for candidate, id := range active {
		if candidate[1] == session && canonical(candidate[0]) == canon {
			return id
		}
	}
	return ""
}

// RequestGateIndex answers whether a deleted root still owns a request gate.
type RequestGateIndex interface {
	Gate(rootID string) bool
}

// HasRequestGate reports a live request root or a deleted root's gate.
func HasRequestGate(row *Todo, deleted RequestGateIndex, rootID string) bool {
	return row != nil && row.RequireAcceptedAfter || row == nil && deleted.Gate(rootID)
}

// PlanRequestGate resolves the request root for a task's current or proposed edges.
func PlanRequestGate(rows map[string]*Todo, deleted RequestGateIndex, todoID, reuseTodo, partOf string, after []string) string {
	var root string
	var currentAfter []string
	if todoID := firstNonEmpty(todoID, reuseTodo); todoID != "" {
		if row := rows[todoID]; row != nil {
			if len(row.After) != 0 && HasRequestGate(row, deleted, row.PartOf) {
				return row.PartOf
			}
			root, currentAfter = row.PartOf, row.After
		}
	}
	if partOf != "" {
		if partOf != root {
			currentAfter = nil
		}
		root = partOf
	}
	if len(after) != 0 {
		currentAfter = after
	}
	if len(currentAfter) != 0 && HasRequestGate(rows[root], deleted, root) {
		return root
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
