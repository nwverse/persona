package convworkapply

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork"
	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// recentWindow is how long a finished todo, workflow or subagent stays in done_recent.
const recentWindow = 24 * time.Hour

// todoFact is the part of a manager todo the summary reads.
type todoFact struct {
	origin      string
	doneAt      *time.Time
	startError  string
	waitState   *assistantwire.TaskWaitState
	doneBy      string
	cancelledAt *time.Time
}

// Decorate fills the rows at the manager's current time.
func Decorate(sessions []proto.Session, todos func(func(string, *time.Time, string, *assistantwire.TaskWaitState, string, *time.Time))) {
	DecorateAt(sessions, time.Now(), todos)
}

// DecorateAt is Decorate with an explicit clock for tests and deterministic callers.
func DecorateAt(sessions []proto.Session, now time.Time,
	todos func(func(string, *time.Time, string, *assistantwire.TaskWaitState, string, *time.Time))) {
	byOrigin := map[string]convwork.Totals{}
	if todos != nil {
		todos(func(origin string, doneAt *time.Time, startError string, waitState *assistantwire.TaskWaitState,
			doneBy string, cancelledAt *time.Time) {
			t := todoFact{origin: origin, doneAt: doneAt, startError: startError, waitState: waitState,
				doneBy: doneBy, cancelledAt: cancelledAt}
			if t.origin == "" {
				return
			}
			if b, ok := todoBucket(t, now); ok {
				byOrigin[t.origin] = byOrigin[t.origin].Add(b)
			}
		})
	}
	// Complete lists reach this before the manager's fold attaches SessionChildren. The direct parent ids then cover
	// Codex/A2A child sessions; a stored rollup wins for subset rows and for lists folded earlier.
	direct := childTotals(sessions)
	for i := range sessions {
		s := &sessions[i]
		totals := byOrigin[s.SessionID]
		for _, agent := range s.Subagents {
			if b, ok := subagentBucket(agent, now); ok {
				totals = totals.Add(b)
			}
		}
		for _, flow := range s.Workflows {
			if b, ok := workflowBucket(flow, now); ok {
				totals = totals.Add(b)
			}
		}
		for _, task := range s.Background {
			if b, ok := backgroundBucket(task, s); ok {
				totals = totals.Add(b)
			}
		}
		children := direct[s.SessionID]
		if s.Hierarchy != nil && s.Hierarchy.Children != nil {
			children = *s.Hierarchy.Children
		}
		totals = addChildren(totals, children)
		wire := &convworkadapt.Work{}
		totals.Accept(wire)
		counts := wire.Counts()
		if s.Work == nil && counts.Running == 0 && counts.NeedsYou == 0 && counts.Failed == 0 && counts.DoneRecent == 0 {
			continue
		}
		next := proto.WorkState{}
		if s.Work != nil {
			next = *s.Work
		}
		next.Running, next.NeedsYou, next.Failed, next.DoneRecent = counts.Running, counts.NeedsYou, counts.Failed, counts.DoneRecent
		s.Work = &next
	}
}

// noBucket reports a unit the summary leaves out.
func noBucket() (convwork.Bucket, bool) {
	var b convwork.Bucket
	return b, false
}

// todoBucket classifies one todo, or returns false for work that contributes no count (cancelled, parked externally
// or older than the recent window).
func todoBucket(t todoFact, now time.Time) (convwork.Bucket, bool) {
	if t.cancelledAt != nil || t.doneBy == "cancelled" {
		return noBucket()
	}
	if t.doneAt != nil {
		if !recent(*t.doneAt, now) {
			return noBucket()
		}
		if t.startError != "" {
			return convwork.BucketFailed(), true
		}
		return convwork.BucketDoneRecent(), true
	}
	if t.startError != "" {
		return convwork.BucketFailed(), true
	}
	if t.waitState != nil {
		switch t.waitState.WaitingOn {
		case assistantwire.WaitUser:
			return convwork.BucketNeedsYou(), true
		case assistantwire.WaitExternal, assistantwire.WaitDependency, assistantwire.WaitDate:
			return noBucket() // a known non-user wait is not running
		}
	}
	return convwork.BucketRunning(), true
}

// subagentBucket counts a running agent or one that finished inside the recent window. The node already drops stale
// and long-finished agents from the list.
func subagentBucket(a proto.Subagent, now time.Time) (convwork.Bucket, bool) {
	if a.Running {
		return convwork.BucketRunning(), true
	}
	at := a.UpdatedAt
	if at.IsZero() {
		at = a.StartedAt
	}
	if !recent(at, now) {
		return noBucket()
	}
	return convwork.BucketDoneRecent(), true
}

// workflowBucket counts a running workflow and a failed or completed run inside the recent window.
func workflowBucket(w proto.Workflow, now time.Time) (convwork.Bucket, bool) {
	if w.Running || w.Status == proto.WorkflowRunning {
		return convwork.BucketRunning(), true
	}
	at := w.EndedAt
	if at.IsZero() {
		at = w.UpdatedAt
	}
	if at.IsZero() {
		at = w.StartedAt
	}
	if !recent(at, now) {
		return noBucket()
	}
	switch w.Status {
	case proto.WorkflowFailed, proto.WorkflowKilled:
		return convwork.BucketFailed(), true
	case proto.WorkflowCompleted:
		return convwork.BucketDoneRecent(), true
	default:
		return noBucket()
	}
}

// backgroundBucket covers background shells and monitors. Agent and workflow entries are skipped when their typed
// lists carry the same unit; the fallback matches the hub's legacy summary for runtimes that report only Background.
func backgroundBucket(t proto.BackgroundTask, s *proto.Session) (convwork.Bucket, bool) {
	switch t.Kind {
	case proto.BackgroundTaskKindAgent:
		if len(s.Subagents) > 0 {
			return noBucket()
		}
	case proto.BackgroundTaskKindWorkflow:
		if len(s.Workflows) > 0 {
			return noBucket()
		}
	}
	return convwork.BucketRunning(), true
}

// childTotals rolls direct child rows up by ParentSessionID for a list that has not been folded yet.
func childTotals(sessions []proto.Session) map[string]proto.SessionChildren {
	out := map[string]proto.SessionChildren{}
	for _, child := range sessions {
		parent := child.ParentSessionID
		if parent == "" || parent == child.SessionID {
			continue
		}
		counts := out[parent]
		switch {
		case child.State == proto.StateNeedsYou || child.PendingInteractions > 0:
			counts.NeedsYou++
		case child.State == proto.StateWorking || child.BackgroundWorking:
			counts.Working++
		default:
			continue
		}
		out[parent] = counts
	}
	return out
}

// addChildren adds the manager's folded child rollup.
func addChildren(totals convwork.Totals, c proto.SessionChildren) convwork.Totals {
	for range c.Working {
		totals = totals.Add(convwork.BucketRunning())
	}
	for range c.NeedsYou {
		totals = totals.Add(convwork.BucketNeedsYou())
	}
	return totals
}

// recent reports whether at is inside the trailing window. A zero timestamp is not evidence of recent completion; a
// timestamp slightly in the future (clock skew) is accepted until the window has passed.
func recent(at, now time.Time) bool {
	if at.IsZero() {
		return false
	}
	return now.Sub(at) <= recentWindow
}
