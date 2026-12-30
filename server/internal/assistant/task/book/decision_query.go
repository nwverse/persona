package book

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// RowSnapshot returns an independent copy of the row with id.
func RowSnapshot(rows map[string]*Todo, id string) (Todo, bool) {
	row := rows[id]
	if row == nil {
		return Todo{}, false
	}
	return CopyTodo(row), true
}

// HasOpenSupervised reports whether an open row is supervised by id.
func HasOpenSupervised(rows map[string]*Todo, supervisorID string) bool {
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && row.Supervision != nil && row.Supervision.Supervisor == supervisorID {
			return true
		}
	}
	return false
}

// DecisionCandidates returns open rows supervised by supervisorID in a decision-visible state.
func DecisionCandidates(rows map[string]*Todo, supervisorID string) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Supervision == nil ||
			row.Supervision.Supervisor != supervisorID || row.Supervision.State != ReviewNeedsUser {
			continue
		}
		out = append(out, CopyTodo(row))
	}
	return out
}

// PendingDecisionInputs returns open row snapshots and titles for every row.
func PendingDecisionInputs(rows map[string]*Todo) ([]Todo, map[string]string) {
	open := make([]Todo, 0, len(rows))
	titles := make(map[string]string, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		titles[row.ID] = strings.TrimSpace(row.Title)
		if row.DoneAt == nil {
			open = append(open, CopyTodo(row))
		}
	}
	return open, titles
}

// UnattendedHandedOut returns tasks handed out without an active worker or owner-held supervision.
func UnattendedHandedOut(rows map[string]*Todo) []Todo {
	carried := map[string]bool{}
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && row.PartOf != "" {
			carried[row.PartOf] = true
		}
	}
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Origin == "" || row.StartError != "" || row.Quiet ||
			row.IsConcern() || row.SomedayUntil != nil || carried[row.ID] ||
			slices.ContainsFunc(row.Agents, TodoAgent.Active) {
			continue
		}
		candidate := Todo{
			ID:          row.ID,
			Title:       row.Title,
			Origin:      row.Origin,
			DirectionID: row.DirectionID,
			CreatedAt:   row.CreatedAt,
		}
		if row.Supervision != nil && row.Supervision.Supervisor != "" {
			candidate.Supervision = &Supervision{Supervisor: row.Supervision.Supervisor}
		}
		out = append(out, candidate)
	}
	slices.SortFunc(out, func(a, b Todo) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// CardCancellation is the matching task's open/cancellation state for card routing.
type CardCancellation struct {
	HasOpen      bool
	CancelledID  string
	CancelledAt  time.Time
	LatestClosed time.Time
}

// ReadCardCancellation reads the task matching a machine/session pair and its latest closed match.
func ReadCardCancellation(rows map[string]*Todo, machine, dispatch, interactionSession string, canonical func(string) string) CardCancellation {
	result := CardCancellation{}
	for _, row := range rows {
		if row == nil || !slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
			return agent.ReleasedAt == nil && agent.DismissedAt == nil &&
				canonical(agent.MachineID) == machine &&
				(agent.SessionID == dispatch || agent.SessionID == interactionSession)
		}) {
			continue
		}
		if row.DoneAt == nil && !row.Cancelled() {
			result.HasOpen = true
			break
		}
		if row.DoneAt != nil && row.DoneAt.After(result.LatestClosed) {
			result.LatestClosed = *row.DoneAt
			result.CancelledID = ""
			result.CancelledAt = time.Time{}
			if row.Cancelled() {
				result.CancelledID = row.ID
				result.CancelledAt = *row.DoneAt
			}
		}
	}
	return result
}
