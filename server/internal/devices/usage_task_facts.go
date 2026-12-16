package devices

import (
	"context"
	"encoding/json"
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

// reviewFacts derives acceptance/rework counts and review timestamps for one
// todo from its durable supervision review ledger only. The task_reviewed work
// event is the same review emitted as an event, so counting it too would double
// count; events are used solely for counters the ledger does not own
// (escalation, handoff, reopen). It is deliberately conservative: a verdict it
// does not recognise contributes nothing rather than guessing.
//
// firstReviewAt is the earliest ledger review time (any verdict): a review
// exists only because a delivery was presented, so it is evidence of first
// delivery reaching acceptance review. firstAcceptedAt is the earliest accepted
// review time and the only sound "accepted" timestamp. DoneAt is NOT used for
// either: it may be an owner manual close (DoneBy="") or the judge's automatic
// completion (DoneBy=auto), neither of which is an acceptance conclusion.
func (b taskFactsBundle) reviewFacts(todoID string) (firstExists, firstPassed bool, qualityReworks int, acceptanceCount int, state string, firstReviewAt, firstAcceptedAt time.Time) {
	s, ok := b.supervision[todoID]
	if !ok {
		return false, false, 0, 0, "", time.Time{}, time.Time{}
	}
	state = s.State
	var reviews []taskReviewLite
	if len(s.Reviews) > 0 {
		_ = json.Unmarshal(s.Reviews, &reviews)
	}
	for _, rv := range reviews {
		if !rv.At.IsZero() {
			if firstReviewAt.IsZero() || rv.At.Before(firstReviewAt) {
				firstReviewAt = rv.At
			}
		}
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

// eventFacts counts the window-scoped escalation/handoff/reopen evidence the
// review ledger does not store. upgradeResolved is true when an accepted
// review follows an escalation for the same todo.
func (b taskFactsBundle) eventFacts(todoID string) (retries, upgrades, handoffs int, upgradeKnown, upgradeResolved bool) {
	var escalations, taken int
	var acceptedAfterEscalation bool
	for _, e := range b.events {
		if eventTodo(e) != todoID {
			continue
		}
		switch e.Kind {
		case "rework_escalated":
			escalations++
			upgrades++
		case "handoff_taken":
			taken++
			handoffs++
		case "todo_reopened":
			retries++
		case "task_reviewed":
			if v, _ := e.Detail["verdict"].(string); v == "accepted" && escalations > 0 {
				acceptedAfterEscalation = true
			}
		}
	}
	if taken > 0 || escalations > 0 {
		upgradeKnown = true
		upgradeResolved = acceptedAfterEscalation
	}
	return
}

// eventTodo extracts the todo id from a work event's detail.
func eventTodo(e db.WorkEvent) string {
	if v, ok := e.Detail["todo"].(string); ok {
		return v
	}
	return ""
}

// buildTaskFacts turns per-task aggregated attribution plus durable evidence
// into the core TaskFacts used for rates.
func buildTaskFacts(todoID string, agg taskUsageAgg, b taskFactsBundle) usageattrib.TaskFacts {
	t := b.todos[todoID]
	firstExists, firstPassed, qr, acceptanceCount, _, firstReviewAt, firstAcceptedAt := b.reviewFacts(todoID)
	retries, upgrades, handoffs, upKnown, upResolved := b.eventFacts(todoID)

	f := usageattrib.TaskFacts{
		TodoID: usageattribwire.TodoID(todoID), Title: t.Title,
		ParentTodoID: usageattribwire.TodoID(t.PartOf),
		Attempts:     agg.attempts, Requests: agg.requests,
		Tokens: agg.tokens, FamilyTokens: agg.familyTokens,
		FirstAcceptanceExists: firstExists, FirstPassed: firstPassed,
		AcceptanceCount: acceptanceCount,
		QualityReworks:  qr, Retries: retries, Upgrades: upgrades, Handoffs: handoffs,
		UpgradeResolutionKnown: upKnown, UpgradeResolved: upResolved,
	}
	if !t.CreatedAt.IsZero() {
		f.DispatchedAt = t.CreatedAt.Unix()
	}
	// First delivery reaches the acceptance review: the earliest review time
	// (accepted OR rework) is the durable evidence that a deliverable was
	// presented. A later accepted review is the acceptance timestamp.
	if !firstReviewAt.IsZero() {
		f.FirstDeliveredAt = firstReviewAt.Unix()
	}
	if !firstAcceptedAt.IsZero() {
		f.AcceptedAt = firstAcceptedAt.Unix()
	}
	// Cycle duration is dispatch→first accepted review when acceptance exists;
	// otherwise dispatch→first delivery review. A manual/auto DoneAt without
	// a review is NOT treated as delivery or acceptance: it only closes the
	// task lifecycle and must not manufacture a measured outcome.
	end := firstAcceptedAt
	if end.IsZero() {
		end = firstReviewAt
	}
	if !t.CreatedAt.IsZero() && !end.IsZero() && !end.Before(t.CreatedAt) {
		f.DurationSeconds = int64(end.Sub(t.CreatedAt).Seconds())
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
