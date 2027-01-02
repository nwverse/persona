package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/manualreview"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/wireids"
)

// In handOverDirections x is two things: the id of the direction y leads now, and the conversation that leads <own>. A
// to-do that keeps the label x is the first one's, whatever a caller who says x means.

func (h *handedOver) seats() supervisionstore.Directory {
	return supervisionstore.Open(h.store.DB, "main-0001", "", nil)
}

// A stop of one direction holds the to-dos that keep its id and those its lead supervises, and no others.
func TestStopLossOfATaskFollowsItsLabel(t *testing.T) {
	h := handOverDirections(t)
	type task struct{ kept, lead string }
	tasks := map[string]task{
		"kept as x": {kept: "x"}, "kept as own": {kept: h.own}, "supervised by x": {lead: "x"}, "supervised by y": {lead: "y"}, "of nobody": {kept: "c"},
	}
	for stopped, want := range map[string]map[string]bool{
		"x":   {"kept as x": true, "supervised by y": true},
		h.own: {"kept as own": true, "supervised by x": true},
		"d":   {},
		"c":   {"of nobody": true},
	} {
		ctrl := stoploss.NewController(nil)
		if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{ID: "stop", Scope: proto.StopLossScopeDirection, Target: stopped,
			Action: proto.StopLossActionDrain, State: proto.StopLossStateActive}, 0); err != nil {
			t.Fatal(err)
		}
		targets := taskapp.NewStopLossTargets(func() *stoploss.Controller { return ctrl },
			func(id string) (string, string, string, bool) { return "", tasks[id].kept, tasks[id].lead, true }, nil,
			func(ctx context.Context) (supervisionstore.DirectionKeys, error) {
				return h.seats().Identities(ctx, nil)
			}, nil, nil)
		for id := range tasks {
			if got := targets.Drains(t.Context(), id, "mac", "claude", "model"); got != want[id] {
				t.Errorf("a stop of %s holds the to-do %s: %v, want %v", stopped, id, got, want[id])
			}
		}
		// An Agent of no task is named by the conversation it works for.
		targetOf, err := targets.Round(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for conversation, kept := range map[string]string{"y": "x", "x": h.own, "c": "d"} {
			if got := ctrl.Evaluate(targetOf("", conversation, "mac", "claude", "model", "s")).DrainsNewOnly(); got != (kept == stopped) {
				t.Errorf("a stop of %s holds an Agent of %s: %v", stopped, conversation, got)
			}
		}
	}
}

// A review of a to-do is held to the policy of the direction the to-do is kept under, which a caller names by its lead.
func TestReviewGateReadsTheParentsLabelAsKept(t *testing.T) {
	h := handOverDirections(t)
	held := errors.New("the parent is checked")
	enforced := func(parent, named string) bool {
		t.Helper()
		gate := manualreview.NewGate(h.store, h.seats(), func(context.Context, string, string) (book.Todo, error) { return book.Todo{}, held }, t.Logf).
			WithParents(func(context.Context, string) (book.Todo, bool, error) {
				return book.Todo{ID: "parent", DirectionID: parent}, true, nil
			},
				func() []book.Todo { return nil },
				func(context.Context, []string) (map[string][]repository.TaskRepository, error) { return nil, nil },
				func([]string) (map[string]bool, error) { return nil, nil })
		_, err := gate.Enforce(t.Context(), "main-0001", []manualreview.Task{manualreview.NewTask("review", "", "parent", named)}, false)
		if err != nil && !errors.Is(err, held) {
			t.Fatal(err)
		}
		return err != nil
	}
	for policy, want := range map[string]map[[2]string]bool{
		"x":   {{"x", ""}: true, {h.own, ""}: false, {"", "y"}: true, {"", "x"}: false},
		h.own: {{"x", ""}: false, {h.own, ""}: true, {"", "y"}: false, {"", "x"}: true},
	} {
		raw := json.RawMessage(`{"mode":"off","directions":{"` + policy + `":"enforce"}}`)
		if err := h.store.PutSetting(t.Context(), manualreview.Key, raw); err != nil {
			t.Fatal(err)
		}
		for task, want := range want {
			if got := enforced(task[0], task[1]); got != want {
				t.Errorf("enforced for %s: a review of a to-do kept as %q, named for %q, is held to it: %v, want %v", policy, task[0], task[1], got, want)
			}
		}
	}
}

// What a to-do is counted, routed and recorded under is its label too.
func TestTaskLabelsAreReadAsKept(t *testing.T) {
	h := handOverDirections(t)
	ids, err := h.seats().Identities(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	usage := managerhost.NewUsageMembership("main-0001", nil, map[string]bool{"x": true, "y": true, "c": true, "d": true}, ids)
	for session, label := range map[string]string{"of-x": "x", "of-own": h.own, "of-c": "c", "of-nothing": "elsewhere"} {
		usage.Link("mac", session, session, label, true, time.Now().Add(-time.Hour))
	}
	owner := usage.Lookup(func(m string) string { return m }, func(string, string) (*db.LogicalConversation, error) { return nil, nil }, func(map[string]string) map[string]string { return nil })
	for session, want := range map[string]devicewire.UsageOwner{"of-x": {DirectionID: "x", Role: devicewire.UsageWorker}, "of-own": {DirectionID: wireids.ConversationID(h.own), Role: devicewire.UsageWorker},
		"of-c": {DirectionID: "c", Role: devicewire.UsageWorker}, "of-nothing": {}} {
		if got := owner("mac", session, time.Now().Unix()); got != want {
			t.Errorf("usage of %s is %+v, want %+v", session, got, want)
		}
	}

	for label, want := range map[string]string{"x": "y", h.own: "x", "d": "c", "c": "", "elsewhere": "elsewhere", "": ""} {
		if got := h.seats().Filed(t.Context(), label, t.Logf); got != want {
			t.Errorf("a to-do kept as %q starts for %q, want %q", label, got, want)
		}
	}

	todo := w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_1"}
	for _, c := range []struct{ label, lead, want string }{{"x", "", "y"}, {h.own, "", "x"}, {"c", "", ""}, {"elsewhere", "", ""}, {"x", "x", "x"}, {"", "y", "y"}, {"", "", ""}} {
		got, ok := source.ResolveLead(ids, todo, c.label, c.lead)
		if !ok {
			got = ""
		}
		if got != c.want {
			t.Errorf("news of a to-do kept as %q, led by %q, goes to %q, want %q", c.label, c.lead, got, c.want)
		}
	}
}

// A refill that is deleted counts against the direction it was kept under.
func TestDeletedRefillCountsInItsDirection(t *testing.T) {
	h := handOverDirections(t)
	now := time.Now().UTC()
	for id, label := range map[string]string{"todo_x": "x", "todo_own": h.own} {
		if err := h.store.CreateTodo(t.Context(), db.TodoRow{ID: id, Title: id, Notes: "[autopull:replenish]", Origin: "main-0001", DirectionID: label, DirectionStored: true, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	h.open()
	for _, step := range []struct {
		id   string
		want []string
	}{{"todo_x", []string{"x"}}, {"todo_own", []string{h.own, "x"}}} {
		h.http("DELETE", "/api/v1/todos/"+step.id, "", 200)
		counted, _ := h.stored("assistant.autopull_replenish_state")["directions"].(map[string]any)
		h.want("after "+step.id, slices.Sorted(maps.Keys(counted)), step.want)
	}
}

// labelled is a book with one to-do for each label, named after it.
func labelled(t *testing.T, labels ...string) *book.Book {
	t.Helper()
	rows := map[string]*book.Todo{}
	for _, label := range labels {
		rows["of "+label] = &book.Todo{ID: "of " + label, Title: "Ship it", DirectionID: label, DirectionStored: true}
	}
	loaded := false
	b := book.New(book.NewConfig(book.WithConfigStore(func() any {
		if loaded {
			return nil
		}
		return struct{}{}
	})))
	if _, err := b.LoadInventory(t.Context(), book.NewInventoryDeps(
		book.WithInventoryDepsInventory(func(context.Context, any) (map[string]*book.Todo, map[[2]string]string, map[string]string, error) {
			return rows, map[[2]string]string{}, map[string]string{}, nil
		}),
		book.WithInventoryDepsAttachObservations(func(context.Context, map[string]*book.Todo) error { return nil }),
		book.WithInventoryDepsStages(func(context.Context) map[string]stages.TodoStage { return map[string]stages.TodoStage{} }),
		book.WithInventoryDepsLoadBriefs(func(context.Context) error { return nil }),
	)); err != nil {
		t.Fatal(err)
	}
	loaded = true
	return b
}
