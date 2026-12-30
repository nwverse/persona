package book

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// MatchesSupervisorDirection reports whether row belongs to self/closed direction.
func MatchesSupervisorDirection(row Todo, self, closedDir string, leaders []string) bool {
	supervisor := ""
	if row.Supervision != nil {
		supervisor = row.Supervision.Supervisor
	}
	return tododir.MatchesSupervisorDirection(supervisor, row.DirectionID, row.Origin, self, closedDir, leaders)
}

// DirectionIdle reports whether an open task is parked or waiting on the owner/delivery.
func DirectionIdle(row *Todo) bool {
	if row == nil {
		return true
	}
	if v := row.Supervision; v != nil {
		if v.Parking() != nil || v.State == ReviewNeedsUser || v.Waits != nil {
			return true
		}
	}
	return row.Delivery != nil && row.Delivery.Held()
}

// EffectiveItemType returns explicit or inferred personal/task classification.
func EffectiveItemType(row Todo, linkedWork bool) string {
	if explicit := strings.TrimSpace(row.ItemType); explicit == db.ItemTypePersonal || explicit == db.ItemTypeTask {
		return explicit
	}
	if len(row.Agents) > 0 || row.PlanID != "" || row.PartOf != "" || len(row.After) > 0 ||
		row.WaitingKind != "" || row.Origin != "" || linkedWork || row.Kind == db.ItemTypeTask ||
		(row.Supervision != nil && (len(row.Supervision.DoneWhen) > 0 || row.Supervision.HasDoneWhen || strings.TrimSpace(row.Supervision.Supervisor) != "")) ||
		(row.Brief != nil && len(row.Brief.DoneWhen) > 0) {
		return db.ItemTypeTask
	}
	return db.ItemTypePersonal
}

// RepoTaskIDs returns direction-bound non-cancelled concern/personal rows.
func RepoTaskIDs(rows map[string]*Todo, dirID string, leaders []string) []string {
	out := make([]string, 0)
	for _, row := range rows {
		if row == nil || row.Cancelled() || row.IsConcern() || row.ItemType == db.ItemTypePersonal ||
			!MatchesSupervisorDirection(*row, dirID, dirID, leaders) {
			continue
		}
		if row.ID != "" {
			out = append(out, row.ID)
		}
	}
	return out
}

// ActiveGroupTask is one open task with its active agent references.
type ActiveGroupTask struct {
	ID     string
	Agents []TodoAgent
}

// ActiveGroupAgents returns open non-idle tasks with active agents.
func ActiveGroupAgents(rows map[string]*Todo) []ActiveGroupTask {
	out := make([]ActiveGroupTask, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() || DirectionIdle(row) {
			continue
		}
		agents := make([]TodoAgent, 0)
		for _, agent := range row.Agents {
			if agent.Active() {
				agents = append(agents, agent)
			}
		}
		if len(agents) > 0 {
			out = append(out, ActiveGroupTask{ID: row.ID, Agents: agents})
		}
	}
	return out
}

// QualityRecords projects direction rows into replenish quality records.
func QualityRecords(rows map[string]*Todo, dirID string, leaders []string, now time.Time) []autopull.QualityRecord {
	records := make([]autopull.QualityRecord, 0)
	for _, row := range rows {
		if row == nil || row.IsConcern() || !MatchesSupervisorDirection(*row, dirID, dirID, leaders) {
			continue
		}
		var supervisorUpdated time.Time
		if row.Supervision != nil {
			supervisorUpdated = row.Supervision.UpdatedAt
		}
		records = append(records, autopull.NewQualityRecord(
			row.ID,
			row.DoneAt != nil && !row.Cancelled() && row.DoneBy != db.DoneByCancelled && row.StartError == "",
			autopull.HasReplenishMarker(row.Notes),
			row.Cancelled() || row.CancelledAt != nil || row.DoneBy == db.DoneByCancelled || row.StartError != "" ||
				(row.Supervision != nil && (row.Supervision.State == ReviewCancelled || row.Supervision.State == ReviewParked)) ||
				(row.SomedayUntil != nil && row.SomedayUntil.After(now)),
			row.CancelledAt, row.DoneAt, supervisorUpdated, row.UpdatedAt, row.CreatedAt,
		))
	}
	return records
}

// PullCandidateSet is the row-level autopull classification before session eligibility.
type PullCandidateSet struct {
	OpenCount          int
	HasPendingDecision bool
	Ready              []Todo
	NonReady           []Todo
	RestOrExternal     int
}

// PullCandidates classifies direction rows for autopull.
func PullCandidates(rows map[string]*Todo, dirID string, leaders []string, policy string, now time.Time) PullCandidateSet {
	var out PullCandidateSet
	for _, row := range rows {
		if row == nil || !MatchesSupervisorDirection(*row, dirID, dirID, leaders) {
			continue
		}
		if row.DoneAt != nil || row.Cancelled() || row.IsConcern() || isAskTodo(row.ID) || strings.TrimSpace(row.MergedInto) != "" {
			continue
		}
		out.OpenCount++
		if (row.Supervision != nil && (row.Supervision.State == ReviewNeedsUser || row.Supervision.Waits != nil)) ||
			(row.WaitState != nil && row.WaitState.WaitingOn == assistantwire.WaitUser) {
			out.HasPendingDecision = true
		}
		if AutopullStructurallyReady(*row, policy, now) {
			out.Ready = append(out.Ready, CopyTodo(row))
			continue
		}
		out.NonReady = append(out.NonReady, Todo{ID: row.ID, PlanID: row.PlanID, Agents: slicesCloneAgents(row.Agents)})
		phase := strings.TrimSpace(string(row.Phase))
		if !TodoHasActiveAgent(*row) && !row.PlanPending && (phase == "" || row.Phase == assistantwire.TaskPhaseWaiting) {
			out.RestOrExternal++
		}
	}
	return out
}

func slicesCloneAgents(agents []TodoAgent) []TodoAgent {
	out := make([]TodoAgent, len(agents))
	copy(out, agents)
	return out
}

// HasBoostedReady reports whether a direction has an owner-requested ready row.
func HasBoostedReady(rows map[string]*Todo, dirID string, leaders []string, policy string, now time.Time) bool {
	for _, row := range rows {
		if row != nil && row.OwnerRequested && !row.OwnerPriorityOverride &&
			MatchesSupervisorDirection(*row, dirID, dirID, leaders) &&
			AutopullStructurallyReady(*row, policy, now) {
			return true
		}
	}
	return false
}

// BacklogCandidates returns eligible backlog rows before readiness probing.
func BacklogCandidates(rows map[string]*Todo, self, excludeID, taskDir string, leaders []string, now time.Time) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.ID == excludeID || row.DoneAt != nil || row.Cancelled() || row.IsConcern() ||
			row.StartError != "" || (row.SomedayUntil != nil && row.SomedayUntil.After(now)) ||
			TodoHasActiveAgent(*row) ||
			(row.Supervision != nil && (row.Supervision.Parking() != nil ||
				row.Supervision.State == ReviewNeedsUser || row.Supervision.Waits != nil)) ||
			!MatchesSupervisorDirection(*row, self, taskDir, leaders) {
			continue
		}
		out = append(out, CopyTodo(row))
	}
	return out
}

// PatrolTasks returns the open task rows used to build work-queue patrol lines.
func PatrolTasks(rows map[string]*Todo) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() || row.IsConcern() || isAskTodo(row.ID) ||
			strings.TrimSpace(row.MergedInto) != "" || EffectiveItemType(*row, false) == db.ItemTypePersonal {
			continue
		}
		out = append(out, CopyTodo(row))
	}
	return out
}

// BusyWorkItem is an active-agent open row for the scheduled work queue.
type BusyWorkItem struct {
	ID        string
	Title     string
	CreatedAt time.Time
}

// BusyWorkItems returns active open non-idle rows.
func BusyWorkItems(rows map[string]*Todo) []BusyWorkItem {
	out := make([]BusyWorkItem, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() || DirectionIdle(row) || !TodoHasActiveAgent(*row) {
			continue
		}
		out = append(out, BusyWorkItem{ID: row.ID, Title: row.Title, CreatedAt: row.CreatedAt})
	}
	return out
}

// PipelineScanIDs returns all row ids for pipeline timeout recovery.
func PipelineScanIDs(rows map[string]*Todo) []string {
	out := make([]string, 0, len(rows))
	for id := range rows {
		out = append(out, id)
	}
	return out
}

// OpenTodoSnapshots copies every open row.
func OpenTodoSnapshots(rows map[string]*Todo) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row != nil && row.DoneAt == nil {
			out = append(out, CopyTodo(row))
		}
	}
	return out
}

// AutopullStructurallyReady reports whether a row is structurally eligible for autopull.
func AutopullStructurallyReady(row Todo, policy string, now time.Time) bool {
	if row.DoneAt != nil || row.Cancelled() || row.StartError != "" || row.IsConcern() || isAskTodo(row.ID) ||
		strings.TrimSpace(row.MergedInto) != "" || strings.TrimSpace(string(row.Phase)) != "" ||
		TodoHasActiveAgent(row) || row.PlanPending ||
		(row.SomedayUntil != nil && row.SomedayUntil.After(now)) || row.ItemType == db.ItemTypePersonal ||
		strings.TrimSpace(row.WaitingKind) != "" || strings.TrimSpace(row.WaitingOn) != "" ||
		(row.WaitState != nil && (row.WaitState.WaitingOn != "" || strings.TrimSpace(row.WaitState.Reason) != "" ||
			(!row.WaitState.Until.IsZero() && row.WaitState.Until.After(now)))) ||
		(row.Supervision != nil && (row.Supervision.Parking() != nil || row.Supervision.Waits != nil ||
			strings.TrimSpace(row.Supervision.State) != "")) ||
		(row.Delivery != nil && row.Delivery.Held()) || row.ExternalRun != nil || row.Responsible != nil ||
		row.Audience == db.AudienceHuman || row.Thread != nil || row.Source != nil || strings.TrimSpace(row.InboxItem) != "" {
		return false
	}
	return !autopullTodoCategoryOrTextBlocked(row, policy)
}

func autopullTodoCategoryOrTextBlocked(row Todo, policy string) bool {
	texts := []string{row.Title, row.Notes}
	if row.Brief != nil {
		texts = append(append(texts, row.Brief.Goal, row.Brief.Reason), row.Brief.Criteria...)
	}
	if row.Supervision != nil {
		texts = append(texts, row.Supervision.DoneWhen...)
		for _, criterion := range row.Supervision.Criteria {
			texts = append(texts, criterion.Criterion)
		}
	}
	return autopull.CategoryBlocked(string(row.CategoryID)) || autopull.MatchesRiskPhrase(policy, texts...)
}
