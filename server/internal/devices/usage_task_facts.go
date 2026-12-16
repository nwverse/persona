package devices

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/usageattrib"
	"github.com/nwverse/persona/server/internal/usageattribwire"
)

// taskReviewLite is the small slice of assistant.TaskReview the usage
// projection needs. devices must not import assistant (assistant imports
// devices), so the JSON is decoded here against the same field names.
type taskReviewLite struct {
	At            time.Time `json:"at"`
	Verdict       string    `json:"verdict"`
	Round         int       `json:"round"`
	ReworkKind    string    `json:"rework_kind"`
	QualityDefect bool      `json:"quality_defect"`
}

// handoffResolution is the per-hand-off first re-verification outcome.
type handoffResolution struct {
	At        time.Time
	Concluded bool
	FirstPass bool
	Ambiguous bool
}

// taskFactsBundle holds the durable task evidence the outcome rates are built
// from, loaded once per request.
type taskFactsBundle struct {
	todos       map[string]db.TodoRow
	supervision map[string]db.TodoSupervisionRow
	events      []db.WorkEvent
}

func (d *Devices) loadTaskFacts(ctx context.Context, st usageTaskStore, from, to time.Time) (taskFactsBundle, error) {
	b := taskFactsBundle{todos: map[string]db.TodoRow{}, supervision: map[string]db.TodoSupervisionRow{}}
	todos, err := st.ListTodos(ctx)
	if err != nil {
		return b, err
	}
	for _, t := range todos {
		b.todos[t.ID] = t
	}
	sup, err := st.ListTodoSupervision(ctx)
	if err != nil {
		return b, err
	}
	for _, s := range sup {
		b.supervision[s.TodoID] = s
	}
	events, err := st.WorkEventsBetween(ctx, from, to, taskEventKinds)
	if err != nil {
		return b, err
	}
	b.events = events
	return b, nil
}

// loadFirstDispatches issues exactly one batched indexed aggregate query for
// the candidate tasks. Missing rows mean "no proven dispatch", never a
// fallback to created_at or an in-window second dispatch.
func (d *Devices) loadFirstDispatches(ctx context.Context, st usageTaskStore, ids []string) map[string]time.Time {
	if len(ids) == 0 {
		return map[string]time.Time{}
	}
	m, err := st.FirstActiveDispatches(ctx, ids)
	if err != nil || m == nil {
		return map[string]time.Time{}
	}
	return m
}

// reviewFacts derives acceptance/rework counts and the accepted-review time for
// one todo from its durable supervision review ledger only. The task_reviewed
// work event is the same review emitted as an event, so counting it too would
// double count; events are used solely for counters the ledger does not own
// (escalation, handoff, reopen). It is deliberately conservative: a verdict it
// does not recognise contributes nothing rather than guessing.
//
// firstAcceptedAt is the earliest accepted review time. A rework verdict is a
// return, NOT a delivery and never a delivery timestamp.
func (b taskFactsBundle) reviewFacts(todoID string) (firstExists, firstPassed bool, qualityReworks int, acceptanceCount int, state string, firstAcceptedAt time.Time) {
	s, ok := b.supervision[todoID]
	if !ok {
		return false, false, 0, 0, "", time.Time{}
	}
	state = s.State
	var reviews []taskReviewLite
	if len(s.Reviews) > 0 {
		_ = json.Unmarshal(s.Reviews, &reviews)
	}
	for _, rv := range reviews {
		switch rv.Verdict {
		case "accepted":
			acceptanceCount++
			if !firstExists {
				firstExists, firstPassed = true, true
			}
			if !rv.At.IsZero() && (firstAcceptedAt.IsZero() || rv.At.Before(firstAcceptedAt)) {
				firstAcceptedAt = rv.At
			}
		case "rework":
			// Only in-scope quality defects count as quality rework; new
			// requirements and low-ROI stalls are different buckets.
			if isQualityRework(rv) {
				qualityReworks++
			}
			if !firstExists {
				firstExists = true
				firstPassed = false
			}
		}
	}
	return
}

// deliveryTime returns the durable first-delivery timestamp, or zero when the
// source does not prove a delivery. Persisted evidence is exactly:
//
//   - the earliest accepted supervision review (the acceptance write stamps
//     todos.done_at with the same moment and DoneBy=review);
//   - otherwise a DoneBy=review/auto completion (a review-ledger row missing or
//     unparseable still leaves the acceptance provenance on the todo);
//   - DoneBy=auto is the judge's delivered completion (AutoDoneTodo writes
//     lifecycle=delivered);
//   - DoneBy="" is an owner manual close, and cancelled/reported are not
//     deliveries: none may be read as a delivery time.
//
// A bare rework review is deliberately excluded. The agent's latest progress
// report is in-memory only and has no durable timestamp, so it is not a source.
func deliveryTime(t db.TodoRow, firstAcceptedAt time.Time) time.Time {
	if !firstAcceptedAt.IsZero() {
		return firstAcceptedAt
	}
	if t.DoneAt == nil {
		return time.Time{}
	}
	switch t.DoneBy {
	case db.DoneByReview, db.DoneByAuto:
		return *t.DoneAt
	default:
		return time.Time{}
	}
}

// isQualityRework classifies one rework verdict. QualityDefect is the
// authoritative marker; the rework kind is the fallback for older ledger rows
// that predate the boolean.
func isQualityRework(rv taskReviewLite) bool {
	if rv.QualityDefect {
		return true
	}
	switch rv.ReworkKind {
	case "substantive_new", "repeated_error":
		return true
	default:
		return false
	}
}

// handoffFacts is the per-task independent hand-off accounting.
type handoffFacts struct {
	// Total is the number of actually executed quality-model hand-offs
	// (rework_escalated events the writer emits only after a successful
	// continuation). Message-delivery handoff_taken events are unrelated and
	// carry no todo, so they never enter here.
	Total int
	// Concluded counts hand-offs with exactly one identifiable first
	// re-verification review inside the hand-off's exclusive interval.
	Concluded int
	// FirstPassed counts concluded hand-offs whose first re-verification
	// verdict was accepted (a rework first verdict is a failure even if a
	// later review accepts).
	FirstPassed int
	// Unresolved counts hand-offs with no identifiable first review before the
	// next hand-off / window end; they are known hand-offs but stay OUT of the
	// resolution denominator.
	Unresolved int
	// Ambiguous counts hand-offs whose pairing is not unique; also excluded.
	Ambiguous int
}

// handoffFactsFor matches each quality hand-off to its own first
// re-verification using task + round anchor and the append-only review ledger
// order with explicit time bounds.
//
// An escalation event anchors the triggering rework round in detail.round
// (the writer emits it after the continuation succeeds). Accepted ledger
// reviews do not carry a Round (only rework verdicts set it), so round is used
// as the anchor identity while the unique pairing is resolved by ordered
// reviews between this hand-off and the next one. A review after the next
// hand-off belongs to that later hand-off; a hand-off with no review in its
// interval was taken over or never re-verified and is unknown, never guessed
// from the nearest later acceptance.
func (b taskFactsBundle) handoffFactsFor(todoID string) handoffFacts {
	var hfs []db.WorkEvent
	for _, e := range b.events {
		if e.Kind == "rework_escalated" && eventTodo(e) == todoID && !e.At.IsZero() {
			hfs = append(hfs, e)
		}
	}
	if len(hfs) == 0 {
		return handoffFacts{}
	}
	sort.SliceStable(hfs, func(i, j int) bool { return hfs[i].At.Before(hfs[j].At) })

	s, ok := b.supervision[todoID]
	var reviews []taskReviewLite
	if ok && len(s.Reviews) > 0 {
		_ = json.Unmarshal(s.Reviews, &reviews)
	}
	type timedReview struct {
		at      time.Time
		verdict string
	}
	rs := make([]timedReview, 0, len(reviews))
	for _, rv := range reviews {
		if rv.At.IsZero() {
			continue
		}
		switch rv.Verdict {
		case "accepted", "rework":
			rs = append(rs, timedReview{rv.At, rv.Verdict})
		}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].at.Before(rs[j].at) })

	// Lifecycle reopen starts a fresh review round (the ledger resets its
	// round counter), so it is another explicit right boundary for an open
	// hand-off interval: a review after the reopen belongs to the new cycle.
	var reopens []time.Time
	for _, e := range b.events {
		if e.Kind == "todo_reopened" && eventTodo(e) == todoID && !e.At.IsZero() {
			reopens = append(reopens, e.At)
		}
	}
	sort.SliceStable(reopens, func(i, j int) bool { return reopens[i].Before(reopens[j]) })
	nextBoundary := func(from time.Time) time.Time {
		var right time.Time
		for _, h := range hfs {
			if h.At.After(from) && (right.IsZero() || h.At.Before(right)) {
				right = h.At
			}
		}
		for _, rt := range reopens {
			if rt.After(from) && (right.IsZero() || rt.Before(right)) {
				right = rt
			}
		}
		return right
	}

	out := handoffFacts{Total: len(hfs)}
	type match struct {
		reviewIdx int // -1 when no review in the interval
	}
	matches := make([]match, len(hfs))
	claimed := map[int]int{} // review index -> number of hand-offs claiming it
	for i, h := range hfs {
		right := nextBoundary(h.At)
		idx := -1
		for j := range rs {
			r := &rs[j]
			if !r.at.After(h.At) {
				continue
			}
			if !right.IsZero() && !r.at.Before(right) {
				break
			}
			idx = j
			break // ledger order: earliest review in the interval
		}
		matches[i] = match{reviewIdx: idx}
		if idx >= 0 {
			claimed[idx]++
		}
	}
	for i := range hfs {
		idx := matches[i].reviewIdx
		if idx < 0 {
			out.Unresolved++
			continue
		}
		// A review claimed by more than one hand-off is an ambiguous pairing
		// (e.g. same-timestamp escalations): stay unknown and out of the
		// denominator rather than assigning it by nearest time.
		if claimed[idx] > 1 {
			out.Ambiguous++
			continue
		}
		out.Concluded++
		if rs[idx].verdict == "accepted" {
			out.FirstPassed++
		}
	}
	return out
}

// eventTodo extracts the todo id from a work event's detail.
func eventTodo(e db.WorkEvent) string {
	if v, ok := e.Detail["todo"].(string); ok {
		return v
	}
	return ""
}

// reopenCount counts lifecycle reopen events for the task. Reopen is NOT a
// same-route retry (the detail records judge/done_by/after and the ladder's
// action=retry emits no event), so callers must not add it to the retry rate.
func (b taskFactsBundle) reopenCount(todoID string) int {
	n := 0
	for _, e := range b.events {
		if e.Kind == "todo_reopened" && eventTodo(e) == todoID {
			n++
		}
	}
	return n
}

// buildTaskFacts turns per-task aggregated attribution plus durable evidence
// into the core TaskFacts used for rates. The window [from,to) decides grouping:
// a task is "window delivered" only when its durable first-delivery time falls
// in the window. Window consumption is still aggregated independently.
//
// firstDispatch is the batch-loaded true earliest active model_routing time
// (window independent); ok=false means no durable dispatch proof, in which case
// dispatch time and cycle duration stay null rather than falling back to
// created_at or an in-window second dispatch.
func buildTaskFacts(todoID string, agg taskUsageAgg, b taskFactsBundle, from, to time.Time, firstDispatch time.Time, hasDispatch bool) usageattrib.TaskFacts {
	t := b.todos[todoID]
	firstExists, firstPassed, qr, acceptanceCount, _, firstAcceptedAt := b.reviewFacts(todoID)
	hf := b.handoffFactsFor(todoID)
	reopens := b.reopenCount(todoID)
	deliveredAt := deliveryTime(t, firstAcceptedAt)

	f := usageattrib.TaskFacts{
		TodoID: usageattribwire.TodoID(todoID), Title: t.Title,
		ParentTodoID: usageattribwire.TodoID(t.PartOf),
		Attempts:     agg.attempts, Requests: agg.requests,
		Tokens: agg.tokens, FamilyTokens: agg.familyTokens,
		FirstAcceptanceExists: firstExists, FirstPassed: firstPassed,
		AcceptanceCount: acceptanceCount,
		QualityReworks:  qr,
		// Lifecycle reopen is not a proven same-route retry; do not fabricate
		// a retry count from it. Retries remain 0 until a dedicated source.
		Retries:            0,
		UpgradeHandoffs:    hf.Total,
		UpgradeConcluded:   hf.Concluded,
		UpgradeFirstPassed: hf.FirstPassed,
	}
	_ = reopens
	if hasDispatch && !firstDispatch.IsZero() {
		f.DispatchedAt = firstDispatch.Unix()
	} else if !t.CreatedAt.IsZero() {
		// created_at is task creation, not dispatch; expose it only as the
		// best available task start but never use it as the duration start.
		f.DispatchedAt = t.CreatedAt.Unix()
	}
	if !deliveredAt.IsZero() {
		f.FirstDeliveredAt = deliveredAt.Unix()
		f.WindowDelivered = !deliveredAt.Before(from) && deliveredAt.Before(to)
	}
	if !firstAcceptedAt.IsZero() {
		f.AcceptedAt = firstAcceptedAt.Unix()
	}
	// Cycle duration needs a proven dispatch AND a durable delivery. Creation
	// time and auto/manual completion are not measured dispatch endpoints.
	if hasDispatch && !firstDispatch.IsZero() && !deliveredAt.IsZero() && !deliveredAt.Before(firstDispatch) {
		f.DurationSeconds = int64(deliveredAt.Sub(firstDispatch).Seconds())
	}
	return f
}

// taskUsageAgg is the per-task rollup of attributed results.
type taskUsageAgg struct {
	tokens       usageattrib.Tokens
	familyTokens usageattrib.Tokens
	requests     int
	attempts     int
	// models keyed by requested/served pair.
	models map[modelKey]*modelAgg
	// missing counters over attributed records.
	missing usageattrib.MissingFields
}

type modelKey struct {
	reportedModel   string
	requestedModel  string
	requestedEffort string
	servedModel     string
	servedEffort    string
	evidence        string
}

type modelAgg struct {
	key      modelKey
	requests int
	tokens   usageattrib.Tokens
}
