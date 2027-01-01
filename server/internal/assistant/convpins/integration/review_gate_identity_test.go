package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/manualreview"
)

// dispatched is what the gate does with a review task without its parent: refused when the policy is enforced.
func dispatched(t *testing.T, store manualreview.Store, seats manualreview.Seats, caller, direction string) (enforced bool, err error) {
	t.Helper()
	gate := manualreview.NewGate(store, seats, func(context.Context, string, string) (book.Todo, error) { return book.Todo{}, nil }, t.Logf).
		WithParents(func(context.Context, string) (book.Todo, bool, error) { return book.Todo{}, false, nil },
			func() []book.Todo { return nil },
			func(context.Context, []string) (map[string][]repository.TaskRepository, error) { return nil, nil },
			func([]string) (map[string]bool, error) { return nil, nil })
	_, err = gate.Enforce(t.Context(), caller, []manualreview.Task{manualreview.NewTask("review", "", "", direction)}, false)
	if err != nil && strings.Contains(err.Error(), "REVIEW_REQUIRES_PARENT_TODO") {
		return true, nil
	}
	return false, err
}

// The policy of a direction follows it to its next lead. The lead that left has the policy of what it leads now, and
// with nothing to lead, the general one: an exemption of its former direction does not stay with it.
func TestReviewGateFollowsTheDirection(t *testing.T) {
	store, observer, _ := postgres(t)
	seats := func() supervisionstore.Directory { return supervisionstore.Open(store.DB, "main-1", "", nil) }
	policy := func(raw string) {
		t.Helper()
		if err := store.PutSetting(t.Context(), manualreview.Key, json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, caller, direction string, want bool) {
		t.Helper()
		got, err := dispatched(t, store, seats(), caller, direction)
		if err != nil || got != want {
			t.Errorf("%s: %s for %q enforced %v (%v), want %v", when, caller, direction, got, err, want)
		}
	}
	ensureSeat(t, observer, "x")
	policy(`{"mode":"off","directions":{"x":"enforce"}}`)
	check("before", "x", "", true)
	check("before", "main", "", false)
	check("before", "main", "x", true)

	handOverExisting(t, observer, "x", "y", "x")
	check("handed over", "y", "", true)
	check("handed over", "x", "", false)
	check("handed over", "main", "y", true)
	policy(`{"mode":"enforce","directions":{"x":"off"}}`)
	check("handed over", "y", "", false)
	check("handed over", "x", "", true)

	policy(`{"mode":"off","directions":{"x":"enforce"}}`)
	ensureSeat(t, observer, "x")
	check("leading anew", "x", "", false)
	check("leading anew", "main", "x", false)
	check("leading anew", "y", "", true)

	if _, err := observer.Exec(t.Context(), `UPDATE assistant_direction_successions SET direction_id='o'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatched(t, store, seats(), "y", ""); err == nil || !strings.Contains(err.Error(), "succession") {
		t.Errorf("a dispatch was decided without the seats: %v", err)
	}
}

type unread struct{ t *testing.T }

func (u unread) Identities(context.Context, []string) (supervisionstore.Identities, error) {
	u.t.Error("the seats were read for a policy that names no direction")
	return supervisionstore.Identities{}, errors.New("unread")
}

func TestReviewGateWithoutDirectionsNeedsNoSeats(t *testing.T) {
	store, _, _ := postgres(t)
	if err := store.PutSetting(t.Context(), manualreview.Key, "enforce"); err != nil {
		t.Fatal(err)
	}
	if enforced, err := dispatched(t, store, unread{t}, "main", ""); err != nil || !enforced {
		t.Errorf("enforced %v, %v", enforced, err)
	}
}
