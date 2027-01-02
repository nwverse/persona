package assistant

import (
	"strings"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The to-dos' places as the direction tree, the leaders' reports and the assistant's snapshot name them
// (docs/assistant/todo-status-sop.md, #3483). todo/projection decides where a to-do shows; todoTriageFromProjectionView
// only names its answer. What else is here are facts of a to-do that those readers share.

// The SOP's sections, in the page's order: what the owner has to act on, the unfinished work, what just finished, what
// finished and was seen but nobody closed (Check and close, #19378), then the folded ones, Done last (#5707).
const (
	triageWaiting   = "waiting"
	triageWorking   = "working"
	triageJustDone  = "just_done"
	triageCheck     = "check"
	triagePR        = "pr"
	triageOther     = "other"
	triageShelved   = "shelved"
	triageDone      = "done"
	triageCancelled = "cancelled"
)

// The SOP's rules, by name.
const (
	ruleFailedStart    = "failed_start"
	ruleCancelled      = "cancelled"
	ruleSuperseded     = "superseded"
	ruleAgentAsks      = "agent_asks"
	ruleOwnerDecides   = "owner_decides"
	ruleAgentRunning   = "agent_running"
	ruleClosed         = "closed"
	ruleAccepted       = "accepted"
	ruleFinishedUnseen = "finished_unseen"
	ruleSeen           = "seen"
	rulePROpen         = "pr_open"
	ruleStale          = "stale"
	ruleRest           = "rest"
)

// todoTriage is where a to-do shows: its section, the rule that put it there, and the last moment anything of it moved
// (zero when nothing says).
type todoTriage struct {
	Section string
	Rule    string
	Last    time.Time
}

// triageLookup finds a session as the apps get it (its state worked out); false when the hub does not list it.
type triageLookup func(machine, session string) (proto.Session, bool)

// triageAgents are the agents the apps see on a to-do: dismissed ones are not sent (formatTodo).
func triageAgents(t todobook.Todo) []todobook.TodoAgent {
	out := make([]todobook.TodoAgent, 0, len(t.Agents))
	for _, a := range t.Agents {
		if a.DismissedAt == nil {
			out = append(out, a)
		}
	}
	return out
}

// triageLatestReview is the latest review, if any.
func triageLatestReview(v *todobook.Supervision) *todobook.TaskReview {
	if v == nil || len(v.Reviews) == 0 {
		return nil
	}
	return &v.Reviews[len(v.Reviews)-1]
}

// acceptanceStands: the latest review accepted it and none came since, even when the hub reopened it (the web's
// acceptanceStands, the SOP's "Accepted tasks").
func acceptanceStands(t todobook.Todo) bool {
	r := triageLatestReview(t.Supervision)
	return t.Supervision != nil && t.Supervision.State == todobook.ReviewAccepted && r != nil && r.Verdict == todobook.ReviewAccepted
}

// triageReviewState is the current review for the task list. A decision from before reopening stays in history;
// an accepted task stays accepted while its acceptance stands.
func triageReviewState(t todobook.Todo) string {
	if t.Supervision == nil {
		return ""
	}
	if ownerDecisionReturned(t.Supervision) {
		return ""
	}
	st := t.Supervision.State
	if st == todobook.ReviewNeedsUser && t.ReopenedAt != nil {
		if r := triageLatestReview(t.Supervision); r == nil || r.At.Before(*t.ReopenedAt) {
			return "" // the previous round's decision stays in review history
		}
	}
	if st == todobook.ReviewUserCheck && t.DoneAt != nil {
		return todobook.ReviewAccepted
	}
	if t.DoneAt == nil && (st == todobook.ReviewAccepted && !acceptanceStands(t) || st == todobook.ReviewCancelled) {
		return ""
	}
	return st
}

// triageOpenAsk is the ask the to-do waits on, when a whole one is there (the web's openAsk).
func triageOpenAsk(a *todoAsk) *todoAsk {
	if a == nil || a.Verdict == "" || a.AskedAt.IsZero() {
		return nil
	}
	return a
}

func later(a time.Time, b *time.Time) time.Time {
	if b != nil && b.After(a) {
		return *b
	}
	return a
}

// triageLastActivity is the last moment the to-do or any of its agents moved (the web's lastActivity); a restore from
// Shelved counts as one.
func triageLastActivity(t listedTodo, look triageLookup, restoredAt time.Time, includeExternal bool) time.Time {
	last := later(t.UpdatedAt, &t.CreatedAt)
	last = later(last, t.ReopenedAt)
	last = later(last, t.DoneAt)
	if v := t.Supervision; v != nil {
		last = later(last, &v.UpdatedAt)
		if v.Progress != nil {
			last = later(last, &v.Progress.At)
		}
		if r := triageLatestReview(v); r != nil {
			last = later(last, &r.At)
		}
	}
	if t.Delivery != nil {
		last = later(last, &t.Delivery.At)
	}
	if t.Ask != nil {
		last = later(last, &t.Ask.AskedAt)
	}
	if includeExternal && t.ExternalRun != nil {
		last = later(last, &t.ExternalRun.UpdatedAt)
	}
	last = later(last, &restoredAt)
	for _, a := range triageAgents(t.Todo) {
		if a.ReleasedAt != nil || look == nil {
			continue
		}
		if s, ok := look(a.MachineID, a.SessionID); ok {
			last = later(last, &s.UpdatedAt)
			last = later(last, &s.StateSince)
		}
	}
	return last
}

const triagePRStatusFreshFor = 15 * time.Minute

func triageNormalizePRURL(raw string) string { return taskapp.NormalizePRURL(raw) }

// triageOpenPRs are t's PRs with a fresh observation saying open and non-draft: its current PR first, then its earlier
// ones newest first (#7935). Stale, absent or mismatched facts count for nothing.
func triageOpenPRs(t todobook.Todo, now time.Time) []stages.TodoPRStatus {
	fresh := func(f stages.TodoPRStatus) bool {
		age := now.Sub(f.CheckedAt)
		return f.State == "open" && !f.Draft && !f.CheckedAt.IsZero() && age >= 0 && age <= triagePRStatusFreshFor
	}
	var out []stages.TodoPRStatus
	if f := t.PRStatus; f != nil && t.PRURL != "" && triageNormalizePRURL(t.PRURL) == triageNormalizePRURL(f.URL) && fresh(*f) {
		out = append(out, *f)
	}
	for _, f := range t.OtherPRs {
		if triageNormalizePRURL(f.URL) != triageNormalizePRURL(t.PRURL) && fresh(f) {
			out = append(out, f)
		}
	}
	return out
}

// openPRSnapshotState maps fresh open non-draft PR facts (or a non-draft target repo gate) to a snapshot status key.
// Empty when no open non-draft PR applies.
func openPRSnapshotState(prs []stages.TodoPRStatus, gate *assistantwire.RepoGate) string {
	if len(prs) > 0 {
		for _, p := range prs {
			if p.Conflicts {
				return "pr_conflicts"
			}
		}
		for _, p := range prs {
			if p.Review == "changes_requested" {
				return "pr_changes_requested"
			}
		}
		for _, p := range prs {
			if p.Checks == "failure" || p.Checks == "failing" {
				return "pr_checks_failed"
			}
		}
		for _, p := range prs {
			if p.Review == "required" || p.Review == "review_required" {
				return "pr_in_review"
			}
		}
		for _, p := range prs {
			if p.Checks == "pending" {
				return "pr_checks_pending"
			}
		}
		return "pr_waiting_merge"
	}
	if !repoGateOpenNonDraftPR(gate) {
		return ""
	}
	switch gate.State {
	case repoGateBlockedConflict:
		return "pr_conflicts"
	case repoGateBlockedChanges:
		return "pr_changes_requested"
	case repoGateBlockedCI:
		return "pr_checks_failed"
	case repoGateAwaitingReview:
		return "pr_in_review"
	case repoGateChecksPending:
		if strings.EqualFold(strings.TrimSpace(gate.Reason), "checks_pending") {
			return "pr_checks_pending"
		}
		return "pr_waiting_merge"
	default:
		return ""
	}
}

func cond[T any](c bool, a, b T) T {
	if c {
		return a
	}
	return b
}

func projectionAgents(agents []todobook.TodoAgent) []projection.Agent {
	return projection.MapAgents(agents, func(a todobook.TodoAgent) projection.Agent {
		return projection.Agent{MachineID: a.MachineID, SessionID: a.SessionID, LinkedAt: &a.LinkedAt, ReleasedAt: a.ReleasedAt, Title: a.Title, StartError: a.StartError, DismissedAt: a.DismissedAt}
	})
}

func supersededFacts(t todobook.Todo) projection.Facts {
	return projection.Facts{
		ID: t.ID, Title: t.Title, PRURL: t.PRURL, PlanID: t.PlanID, Kind: t.Kind,
		DoneAt: t.DoneAt, UpdatedAt: t.UpdatedAt, StartError: t.StartError, SomedayUntil: t.SomedayUntil,
		CancelledAt: t.CancelledAt, DoneBy: cond(t.Cancelled(), db.DoneByCancelled, t.DoneBy), Agents: projectionAgents(t.Agents),
	}
}
