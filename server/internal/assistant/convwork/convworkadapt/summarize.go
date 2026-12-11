package convworkadapt

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RecentWindow is how long a finished todo, workflow or subagent stays in done_recent.
const RecentWindow = 24 * time.Hour

// TodoFact is the part of a manager todo the summary reads. Origin is the conversation that opened it. DoneAt nil is
// an open todo. WaitState classifies a user versus external/dependency/timed wait. CancelledAt/DoneBy mark cancelled
// work, and StartError a failed start.
type TodoFact struct {
	Origin      string
	DoneAt      *time.Time
	StartError  string
	WaitState   *assistantwire.TaskWaitState
	DoneBy      string
	CancelledAt *time.Time
}

// TodoYield is called once for every todo while the manager's todo lock is held by the caller.
type TodoYield func(TodoFact)

// Decorate fills each session's Work counts from the todos whose origin is that session and from the session's own
// subagents, workflows, background tasks and children. Todos are read synchronously through todos; the callback may be
// nil when only session-native sources should be recounted. The row's existing triage WorkState is copied, never shared.
func Decorate(sessions []proto.Session, now time.Time, todos func(TodoYield)) {
	byOrigin := map[string]convwork.Totals{}
	if todos != nil {
		todos(func(t TodoFact) {
			if t.Origin == "" {
				return
			}
			if b, ok := todoBucket(t, now); ok {
				byOrigin[t.Origin] = byOrigin[t.Origin].Add(b)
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
		if s.Hierarchy != nil && s.Hierarchy.Children != nil {
			totals = addChildren(totals, *s.Hierarchy.Children)
		} else {
			totals = addTotals(totals, direct[s.SessionID])
		}
		apply(s, totals)
	}
}

// todoBucket classifies one todo, or returns false for work that contributes no count (cancelled, parked externally
// or older than the recent window).
func todoBucket(t TodoFact, now time.Time) (convwork.Bucket, bool) {
	if t.CancelledAt != nil || t.DoneBy == "cancelled" {
		return convwork.Bucket{}, false
	}
	if t.DoneAt != nil {
		if !recent(*t.DoneAt, now) {
			return convwork.Bucket{}, false
		}
		if t.StartError != "" {
			return convwork.BucketFailed(), true
		}
		return convwork.BucketDoneRecent(), true
	}
	if t.StartError != "" {
		return convwork.BucketFailed(), true
	}
	if t.WaitState != nil {
		switch t.WaitState.WaitingOn {
		case assistantwire.WaitUser:
			return convwork.BucketNeedsYou(), true
		case assistantwire.WaitExternal, assistantwire.WaitDependency, assistantwire.WaitDate:
			return convwork.Bucket{}, false // a known non-user wait is not running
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
		return convwork.Bucket{}, false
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
		return convwork.Bucket{}, false
	}
	switch w.Status {
	case proto.WorkflowFailed, proto.WorkflowKilled:
		return convwork.BucketFailed(), true
	case proto.WorkflowCompleted:
		return convwork.BucketDoneRecent(), true
	default:
		return convwork.Bucket{}, false
	}
}

// backgroundBucket covers background shells and monitors. Agent and workflow entries are skipped when their typed
// lists carry the same unit; the fallback matches the hub's legacy summary for runtimes that report only Background.
func backgroundBucket(t proto.BackgroundTask, s *proto.Session) (convwork.Bucket, bool) {
	switch t.Kind {
	case proto.BackgroundTaskKindAgent:
		if len(s.Subagents) > 0 {
			return convwork.Bucket{}, false
		}
	case proto.BackgroundTaskKindWorkflow:
		if len(s.Workflows) > 0 {
			return convwork.Bucket{}, false
		}
	}
	return convwork.BucketRunning(), true
}

// childTotals rolls direct child rows up by ParentSessionID for a list that has not been folded yet.
func childTotals(sessions []proto.Session) map[string]convwork.Totals {
	out := map[string]convwork.Totals{}
	for _, child := range sessions {
		parent := child.ParentSessionID
		if parent == "" || parent == child.SessionID {
			continue
		}
		var b convwork.Bucket
		switch {
		case child.State == proto.StateNeedsYou || child.PendingInteractions > 0:
			b = convwork.BucketNeedsYou()
		case child.State == proto.StateWorking || child.BackgroundWorking:
			b = convwork.BucketRunning()
		default:
			continue
		}
		out[parent] = out[parent].Add(b)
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

// addTotals adds a direct-child rollup one bucket at a time through its visitor.
func addTotals(dst, src convwork.Totals) convwork.Totals {
	v := &adder{totals: dst}
	src.Accept(v)
	return v.totals
}

// adder adds a source count to a destination total.
type adder struct{ totals convwork.Totals }

func (a *adder) VisitRunning(c convwork.Count)  { a.add(c, convwork.BucketRunning()) }
func (a *adder) VisitNeedsYou(c convwork.Count) { a.add(c, convwork.BucketNeedsYou()) }
func (a *adder) VisitFailed(c convwork.Count)   { a.add(c, convwork.BucketFailed()) }
func (a *adder) VisitDoneRecent(c convwork.Count) {
	a.add(c, convwork.BucketDoneRecent())
}
func (a *adder) add(c convwork.Count, b convwork.Bucket) {
	for range c.Wire() {
		a.totals = a.totals.Add(b)
	}
}

// totalsWire reads the four counts for the wire.
type totalsWire struct{ running, needsYou, failed, doneRecent int }

func (w *totalsWire) VisitRunning(c convwork.Count)    { w.running = c.Wire() }
func (w *totalsWire) VisitNeedsYou(c convwork.Count)   { w.needsYou = c.Wire() }
func (w *totalsWire) VisitFailed(c convwork.Count)     { w.failed = c.Wire() }
func (w *totalsWire) VisitDoneRecent(c convwork.Count) { w.doneRecent = c.Wire() }

// apply writes the counts without sharing the previous WorkState. A row with no triage state and no work stays nil.
func apply(s *proto.Session, totals convwork.Totals) {
	var w totalsWire
	totals.Accept(&w)
	if s.Work == nil && w.running == 0 && w.needsYou == 0 && w.failed == 0 && w.doneRecent == 0 {
		return
	}
	next := proto.WorkState{}
	if s.Work != nil {
		next = *s.Work
	}
	next.Running, next.NeedsYou, next.Failed, next.DoneRecent = w.running, w.needsYou, w.failed, w.doneRecent
	s.Work = &next
}

// recent reports whether at is inside the trailing window. A zero timestamp is not evidence of recent completion; a
// timestamp slightly in the future (clock skew) is accepted until the window has passed.
func recent(at, now time.Time) bool {
	if at.IsZero() {
		return false
	}
	return now.Sub(at) <= RecentWindow
}
