package book

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// CompletedAgent is an active link on a completed task.
type CompletedAgent struct {
	TodoID    string
	MachineID string
	SessionID string
	DoneAt    time.Time
}

// CompletedAgents returns non-released agents on completed tasks without an active binding.
func CompletedAgents(rows map[string]*Todo, active map[[2]string]string) []CompletedAgent {
	out := make([]CompletedAgent, 0)
	for _, row := range rows {
		if row == nil || row.Origin == "" || row.DoneAt == nil {
			continue
		}
		for _, agent := range row.Agents {
			if agent.ReleasedAt != nil || agent.DismissedAt != nil {
				continue
			}
			if _, open := active[[2]string{agent.MachineID, agent.SessionID}]; open {
				continue
			}
			out = append(out, CompletedAgent{
				TodoID: row.ID, MachineID: agent.MachineID, SessionID: agent.SessionID, DoneAt: *row.DoneAt,
			})
		}
	}
	return out
}

// CompletedLinkCurrent rechecks a completed-task agent link.
func CompletedLinkCurrent(rows map[string]*Todo, active map[[2]string]string, agent CompletedAgent) bool {
	row := rows[agent.TodoID]
	if _, open := active[[2]string{agent.MachineID, agent.SessionID}]; open ||
		row == nil || row.Origin == "" || row.DoneAt == nil ||
		!idleclose.SameTaskCompletion(*row.DoneAt, agent.DoneAt) {
		return false
	}
	return slices.ContainsFunc(row.Agents, func(link TodoAgent) bool {
		return link.MachineID == agent.MachineID && link.SessionID == agent.SessionID &&
			link.ReleasedAt == nil && link.DismissedAt == nil
	})
}

// SupersededAgent is a released predecessor replaced by a later agent.
type SupersededAgent struct {
	CompletedAgent
	Superseded bool
}

func supersededLink(rows map[string]*Todo, active map[[2]string]string, row *Todo, agent TodoAgent) bool {
	if agent.ReleasedAt == nil || agent.DismissedAt != nil || agent.Source == SourceReview || agent.SessionID == "" {
		return false
	}
	key := [2]string{agent.MachineID, agent.SessionID}
	if _, open := active[key]; open {
		return false
	}
	released := agent.ReleasedAt.Truncate(time.Microsecond)
	successor := false
	for _, other := range row.Agents {
		if other.MachineID == agent.MachineID && other.SessionID == agent.SessionID {
			continue
		}
		if other.Source != SourceReview && !other.LinkedAt.Truncate(time.Microsecond).Before(released) {
			successor = true
			break
		}
	}
	if !successor {
		return false
	}
	linked := agent.LinkedAt.Truncate(time.Microsecond)
	for id, otherRow := range rows {
		if id == row.ID || otherRow == nil {
			continue
		}
		for _, other := range otherRow.Agents {
			if other.MachineID == agent.MachineID && other.SessionID == agent.SessionID &&
				!other.LinkedAt.Truncate(time.Microsecond).Before(linked) {
				return false
			}
		}
	}
	return true
}

// SupersededAgents returns superseded links on completed tasks.
func DoneSupersededAgents(rows map[string]*Todo, active map[[2]string]string) []SupersededAgent {
	out := make([]SupersededAgent, 0)
	for _, row := range rows {
		if row == nil || row.Origin == "" || row.DoneAt == nil {
			continue
		}
		for _, agent := range row.Agents {
			if supersededLink(rows, active, row, agent) {
				out = append(out, SupersededAgent{CompletedAgent: CompletedAgent{
					TodoID: row.ID, MachineID: agent.MachineID, SessionID: agent.SessionID, DoneAt: *row.DoneAt,
				}, Superseded: true})
			}
		}
	}
	return out
}

// SupersededLinkCurrent rechecks a superseded link after external session activity.
func SupersededLinkCurrent(rows map[string]*Todo, active map[[2]string]string, agent CompletedAgent) bool {
	row := rows[agent.TodoID]
	if row == nil || row.Origin == "" || row.DoneAt == nil ||
		!idleclose.SameTaskCompletion(*row.DoneAt, agent.DoneAt) {
		return false
	}
	for _, link := range row.Agents {
		if link.MachineID == agent.MachineID && link.SessionID == agent.SessionID {
			return supersededLink(rows, active, row, link)
		}
	}
	return false
}

// SpawnedAgent is an active source=spawned link on an open task.
type SpawnedAgent struct {
	TodoID    string
	MachineID string
	SessionID string
}

// OpenSpawnedAgents returns active spawned links.
func OpenSpawnedAgents(rows map[string]*Todo) []SpawnedAgent {
	out := make([]SpawnedAgent, 0)
	for _, row := range rows {
		if row == nil || row.Origin == "" || row.DoneAt != nil {
			continue
		}
		for _, agent := range row.Agents {
			if agent.Source != "spawned" || agent.ReleasedAt != nil || agent.DismissedAt != nil {
				continue
			}
			out = append(out, SpawnedAgent{TodoID: row.ID, MachineID: agent.MachineID, SessionID: agent.SessionID})
		}
	}
	return out
}

// SpawnedAgentEligible rechecks an open spawned link.
func SpawnedAgentEligible(rows map[string]*Todo, agent SpawnedAgent) bool {
	row := rows[agent.TodoID]
	if row == nil || row.Origin == "" || row.DoneAt != nil {
		return false
	}
	return slices.ContainsFunc(row.Agents, func(link TodoAgent) bool {
		return link.MachineID == agent.MachineID && link.SessionID == agent.SessionID &&
			link.Source == "spawned" && link.ReleasedAt == nil && link.DismissedAt == nil
	})
}

// WaitsAfter reports whether target is reachable through After edges.
func WaitsAfter(rows map[string]*Todo, selfID, todoID string, initialAfter []string, targetID string) bool {
	queue := cleanIDs(initialAfter)
	if todoID != "" {
		if row := rows[todoID]; row != nil {
			queue = cleanIDs(slices.Concat(queue, row.After))
		}
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if id == targetID {
			return true
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if row := rows[id]; row != nil {
			queue = append(queue, row.After...)
		}
	}
	return false
}

func cleanIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// StoppedHolder is a workspace folder whose holder session stopped.
type StoppedHolder struct {
	SessionID string
	Cwd       string
}

// StoppedHolders returns active workspace agents whose listed session is stopped/archived.
func StoppedHolders(rows map[string]*Todo, machine string, sessions []proto.Session) []StoppedHolder {
	out := make([]StoppedHolder, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() {
			continue
		}
		for _, agent := range row.Agents {
			if agent.MachineID != machine || agent.Cwd == "" || agent.ReleasedAt != nil ||
				agent.DismissedAt != nil || agent.StartError != "" {
				continue
			}
			listed, live := false, false
			for _, session := range sessions {
				if proto.SessionNamesID(session, agent.SessionID) {
					listed = true
					live = live || !(outboundonce.StoppedAgent(session) ||
						session.Status == proto.StatusOffline || session.Status == proto.StatusInterrupted)
				}
			}
			if listed && !live {
				out = append(out, StoppedHolder{SessionID: agent.SessionID, Cwd: agent.Cwd})
			}
		}
	}
	return out
}

// ReleasedTaskState is the lock-section result for sessionReleasedFromTasks.
type ReleasedTaskState struct {
	Released        bool
	OpenTodoIDs     []string
	RoleSummaryHold bool
}

// ReleasedFromTasks finds explicit released links and role-pipeline summary holds.
func ReleasedFromTasks(rows map[string]*Todo, machine string, sessionIDs []string, sameMachine func(string, string) bool) ReleasedTaskState {
	state := ReleasedTaskState{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		if row.DoneAt == nil {
			if RolePipelineSummaryHoldsSession(row.RolePipeline, machine, sessionIDs, sameMachine) {
				state.RoleSummaryHold = true
				return state
			}
			state.OpenTodoIDs = append(state.OpenTodoIDs, row.ID)
		}
		for _, agent := range row.Agents {
			if agent.DismissedAt == nil && agent.ReleasedAt != nil &&
				sameMachine(agent.MachineID, machine) && slices.Contains(sessionIDs, agent.SessionID) {
				state.Released = true
			}
		}
	}
	return state
}

// RolePipelineSummaryHoldsSession reports whether a role pipeline summary holds a session.
func RolePipelineSummaryHoldsSession(pipeline *assistantwire.RolePipelineSummary, machine string, ids []string, same func(string, string) bool) bool {
	if pipeline == nil || pipeline.State == assistantwire.RolePipelineCompleted || pipeline.State == assistantwire.RolePipelineCancelled {
		return false
	}
	handler := pipeline.Handler
	if handler != nil && handler.Kind == assistantwire.RolePipelineHandlerKindStageAgent &&
		same(handler.MachineID, machine) && slices.Contains(ids, handler.SessionID) {
		return true
	}
	return false
}

// SessionProtection evaluates idle-close protection facts.
func SessionProtection(rows map[string]*Todo, active map[[2]string]string, machine string, sessionIDs []string, excludeID string, sameMachine func(string, string) bool) idleclose.TaskProtection {
	activeIDs, missingActive := map[string]bool{}, false
	for key, activeID := range active {
		if activeID != "" && activeID != excludeID && sameMachine(key[0], machine) && slices.Contains(sessionIDs, key[1]) {
			activeIDs[activeID] = true
			missingActive = missingActive || rows[activeID] == nil
		}
	}
	facts := make([]idleclose.TodoGateFact, 0)
	for id, row := range rows {
		if row == nil || row.DoneAt != nil || id == excludeID {
			continue
		}
		if !activeIDs[id] && !slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
			return agent.Active() && sameMachine(agent.MachineID, machine) && slices.Contains(sessionIDs, agent.SessionID)
		}) {
			continue
		}
		facts = append(facts, idleclose.NewTodoGateFact(row.UpdatedAt, OrphanWaitsOnDecision(*row),
			row.Supervision != nil && row.Supervision.StateOf(*row) == ReviewUserCheck))
	}
	return idleclose.EvaluateTodoGateProtection(facts, missingActive)
}

// OrphanWorkerSet is the accepted/incomplete worker completion set for a parent.
type OrphanWorkerSet struct {
	Accepted   []string
	Incomplete bool
}

// Key returns the deterministic accepted-worker key.
func (w OrphanWorkerSet) Key() string {
	if w.Incomplete || len(w.Accepted) == 0 {
		return ""
	}
	return strings.Join(w.Accepted, "|")
}

// OrphanInputs returns worker sets and open rows for orphan observation.
func OrphanInputs(rows map[string]*Todo) (map[string]OrphanWorkerSet, []Todo) {
	groups := map[string]OrphanWorkerSet{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		parent := row.PartOf
		if parent == "" {
			for _, agent := range row.Agents {
				if agent.Source == sourceWorker && agent.Via != "" {
					parent = agent.Via
					break
				}
			}
		}
		if parent == "" || rows[parent] == nil || rows[parent].DoneAt != nil {
			continue
		}
		group := groups[parent]
		if row.DoneAt == nil || row.StartError != "" ||
			row.Supervision == nil || row.Supervision.StateOf(*row) != ReviewAccepted {
			group.Incomplete = true
		} else {
			group.Accepted = append(group.Accepted, row.ID+"@"+row.DoneAt.UTC().Format(time.RFC3339Nano))
		}
		groups[parent] = group
	}
	open := make([]Todo, 0)
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && (len(row.Agents) > 0 || row.Origin != "") {
			open = append(open, CopyTodo(row))
		}
	}
	return groups, open
}

// OrphanWaitsOnDecision reports whether a supervised task intentionally waits.
func OrphanWaitsOnDecision(row Todo) bool {
	if row.Supervision == nil {
		return false
	}
	switch row.Supervision.StateOf(row) {
	case ReviewPending, ReviewNeedsUser, ReviewParked, "timed_out", "timeout_closing":
		return true
	}
	return false
}
