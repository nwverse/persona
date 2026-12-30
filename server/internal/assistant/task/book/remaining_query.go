package book

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
)

// AgentLinkMatch is one todo matched by an agent session.
type AgentLinkMatch struct {
	Todo       Todo
	ActiveLink bool
}

// AgentLinkMatches returns todos linked to session/machine.
func AgentLinkMatches(rows map[string]*Todo, machine, session string, sameMachine func(string, string) bool) []AgentLinkMatch {
	matched := map[string]AgentLinkMatch{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		for _, agent := range row.Agents {
			if agent.SessionID != session || (machine != "" && agent.MachineID != "" && !sameMachine(agent.MachineID, machine)) {
				continue
			}
			active := agent.ReleasedAt == nil && agent.DismissedAt == nil
			current := matched[row.ID]
			if !current.ActiveLink || current.Todo.ID == "" {
				matched[row.ID] = AgentLinkMatch{Todo: CopyTodo(row), ActiveLink: active}
			}
		}
	}
	out := make([]AgentLinkMatch, 0, len(matched))
	for _, match := range matched {
		out = append(out, match)
	}
	return out
}

// OpenUncancelledTodos returns copied open, uncancelled rows sorted by ID.
func OpenUncancelledTodos(rows map[string]*Todo) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && !row.Cancelled() {
			out = append(out, CopyTodo(row))
		}
	}
	slices.SortFunc(out, func(a, b Todo) int { return compareStrings(a.ID, b.ID) })
	return out
}

// ParentCandidates is the row-derived input for plan parent matching.
type ParentCandidates struct {
	Book        map[string]Todo
	Parents     map[string]string
	MatchIDs    []string
	Recent      []Todo
	OpenAgents  map[[2]string]bool
	LatestDone  map[[2]string]time.Time
}

// PlanParentCandidates projects dispatch candidates for a conversation/self.
func PlanParentCandidates(rows map[string]*Todo, active map[[2]string]string, currentID, self string, isLeader bool, now time.Time) ParentCandidates {
	result := ParentCandidates{
		Book: map[string]Todo{}, Parents: map[string]string{},
		OpenAgents: map[[2]string]bool{}, LatestDone: map[[2]string]time.Time{},
	}
	for key, id := range active {
		if row := rows[id]; row != nil && (row.DoneAt == nil || row.FollowUpStartFailed()) {
			result.OpenAgents[key] = true
		}
	}
	for id, row := range rows {
		if row == nil {
			continue
		}
		if row.DoneAt != nil && !row.FailedStart() {
			for _, agent := range row.Agents {
				if agent.DismissedAt == nil && agent.StartError == "" && agent.MachineID != "" && agent.SessionID != "" {
					key := [2]string{agent.MachineID, agent.SessionID}
					if row.DoneAt.After(result.LatestDone[key]) {
						result.LatestDone[key] = *row.DoneAt
					}
				}
			}
		}
		if row.Cancelled() {
			continue
		}
		supervisor := ""
		if row.Supervision != nil {
			supervisor = row.Supervision.Supervisor
		}
		owned := id == currentID || row.Origin == self || supervisor == self ||
			(supervisor == "" && row.DirectionID == self && isLeader)
		if owned || (row.Origin == "" && supervisor == "" && row.DirectionID == "") {
			copy := CopyTodo(row)
			result.Book[id] = copy
			result.Parents[id] = row.PartOf
		}
		if owned {
			result.MatchIDs = append(result.MatchIDs, id)
			if row.DoneAt != nil && !row.FailedStart() && row.Supervision != nil &&
				row.Supervision.StateOf(*row) == ReviewAccepted && now.Sub(*row.DoneAt) <= 15*time.Minute {
				result.Recent = append(result.Recent, result.Book[id])
			}
		}
	}
	slices.Sort(result.MatchIDs)
	return result
}

// DecisionEntityOwned verifies ownership against the current row and all other rows.
func DecisionEntityOwned(rows map[string]*Todo, todoID, machine, session string, addresses []string, wantLinkedAt time.Time, temp ...time.Time) bool {
	current := rows[todoID]
	if current == nil {
		return false
	}
	return agentdelivery.VerifyDecisionEntityOwned(machine, session, addresses, wantLinkedAt,
		current.DoneAt == nil, current.Agents,
		func(visit func(bool, []TodoAgent) bool) {
			for id, other := range rows {
				if id == todoID || other == nil {
					continue
				}
				if !visit(other.DoneAt == nil, other.Agents) {
					return
				}
			}
		}, linkMeta, temp...)
}

func linkMeta(agent TodoAgent) (string, string, time.Time, *time.Time, *time.Time) {
	return agent.MachineID, agent.SessionID, agent.LinkedAt, agent.ReleasedAt, agent.DismissedAt
}

func compareStrings(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
