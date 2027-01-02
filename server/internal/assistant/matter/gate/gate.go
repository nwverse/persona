// Package gate checks task linkage and park wait boundaries.
//
//persona:layer application
package gate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/matter/contract"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// Linked preserves the existing child and prerequisite forms. Two unrelated
// roots with empty parent IDs do not constitute siblings.
func Linked(step, parent, nextParent string, after []string) bool {
	return nextParent == step || slices.Contains(after, step) || parent != "" && parent == nextParent
}

// Decisions only lists the decisions still in effect on this task.
type Decisions interface {
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}

// Park validates both the binding and the date. A supervisor's reason or a
// decision on a different task cannot authorize a long wait.
func Park(ctx context.Context, st Decisions, id, waitingOn, target string, now, until time.Time) (bool, error) {
	until = until.UTC()
	if until.Year() < 1678 || until.Year() > 2261 {
		return false, ParkDeadlineExceeded()
	}
	start, end := instant.At(now), instant.At(until)
	if contract.WaitBounded().Allows(start, end) {
		return false, nil
	}
	if waitingOn == "date" && target != "" && st != nil && contract.WaitOwnerDate().Allows(start, end) {
		rows, err := st.ListTodoDecisions(ctx, id, false)
		if err != nil {
			return false, err
		}
		for _, d := range rows {
			if d.ID != target || d.TodoID != id || d.SupersededBy != "" || !OwnerSource(d.Source) {
				continue
			}
			choice := strings.TrimSpace(d.Choice)
			at, err := time.Parse(time.RFC3339, choice)
			if err == nil && at.Equal(until) || choice == until.Format(time.DateOnly) {
				return true, nil
			}
		}
	}
	return false, ParkDeadlineExceeded()
}

// ParkDeadlineExceeded also covers requests without usable decision evidence.
func ParkDeadlineExceeded() error {
	return autonomy.Refuse("park_deadline_exceeded", false, "Use until within 14 days, or waiting_on=date with evidence.target naming a current owner decision whose choice is the requested UTC date or RFC 3339 time.", "Use verdict=needs_user to request a date.")
}

func OwnerSource(source string) bool {
	return source == db.DecisionManual || source == db.DecisionCard || source == db.DecisionThread
}

// StreakExceeded shows the evidence for the current streak, without
// replaying the history of unrelated waits into the next conversation.
func StreakExceeded[T any](count int, proposed *T, n int, at func(int) (time.Time, *T)) error {
	var readings []string
	for i := n - 1; i >= 0 && len(readings) < count-1; i-- {
		when, r := at(i)
		if r != nil {
			data, _ := json.Marshal(r)
			readings = append(readings, when.Format(time.RFC3339)+": "+string(data))
		}
	}
	slices.Reverse(readings)
	data, _ := json.Marshal(proposed)
	return autonomy.Refuse("park_streak_exceeded", true, fmt.Sprintf("Use verdict=needs_user with Change approach / Keep waiting, why_owner, reason, recommend, options and cost_of_waiting. No progress after %d consecutive identical results. Readings: %s; proposed: %s", count, strings.Join(readings, "; "), data))
}
