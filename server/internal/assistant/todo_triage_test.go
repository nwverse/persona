//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The clients' SOP cases (spec/fixtures/triage, web/src/lib/todo-triage-fixture.test.ts reads the same file): the hub's
// readers place every to-do in the same section by the same rule, but where the redesign decides otherwise. The counts
// and the related keys are held in todo/readmodel.

type triageFixtureCase struct {
	Name  string `json:"name"`
	Input struct {
		Now        time.Time            `json:"now"`
		Sessions   []proto.Session      `json:"sessions"`
		Todo       readmodel.ListedTodo `json:"todo"`
		RestoredAt time.Time            `json:"restored_at"`
	} `json:"input"`
	Expected struct {
		Section string    `json:"section"`
		Rule    string    `json:"rule"`
		Last    time.Time `json:"last"`
	} `json:"expected"`
}

func readTriageCases(t *testing.T) []triageFixtureCase {
	t.Helper()
	b, err := os.ReadFile("../../../spec/fixtures/triage/triage.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Version int                 `json:"version"`
		Cases   []triageFixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Version != 1 || len(f.Cases) == 0 {
		t.Fatalf("%v (version %d, %d cases)", err, f.Version, len(f.Cases))
	}
	return f.Cases
}

// redesignedPlaces are the shared cases the redesign decides otherwise, as section and rule
// (docs/assistant/todo-status-sop.md "The hub's view").
var redesignedPlaces = map[string][2]string{
	"closed_recently":                            {"just_done", "closed"},          // SOP: done, closed
	"accepted_reopened":                          {"just_done", "accepted"},        // SOP: done, accepted
	"failed_start_old":                           {"shelved", "stale"},             // SOP: done, failed_start
	"usage_limit_waits":                          {"working", "agent_running"},     // SOP: other, rest
	"cancelled_precedes_agent_and_closed_states": {"just_done", "closed"},          // SOP: cancelled, cancelled
	"closed_seen_before_close":                   {"just_done", "closed"},          // SOP: done, closed
	"accepted_seen":                              {"just_done", "accepted"},        // SOP: done, accepted
	"finished_unseen_seen":                       {"just_done", "finished_unseen"}, // SOP: check, seen
	"finished_unseen_seen_then_inactive":         {"check", "seen"},                // SOP: shelved, stale
	"finished_unseen_seen_pr_open":               {"just_done", "finished_unseen"}, // SOP: pr, pr_open
	"parked_unread_pr_open":                      {"working", "agent_running"},     // SOP: pr, pr_open
	"pending_review_unseen_pr_open":              {"working", "agent_running"},     // SOP: just_done, finished_unseen
	"pending_review_seen_pr_open":                {"working", "agent_running"},     // SOP: just_done, finished_unseen
	"accepted_pr_open":                           {"just_done", "accepted"},        // SOP: done, accepted
	"accepted_seen_pr_open":                      {"just_done", "accepted"},        // SOP: done, accepted
	"concern_failed_start_old":                   {"shelved", "stale"},             // SOP: other, rest
	"concern_closed_failed_start_old":            {"shelved", "stale"},             // SOP: done, failed_start
	"concern_finished_seen":                      {"just_done", "finished_unseen"}, // SOP: other, rest
	"personal_verification_open_before_ask":      {"check", "seen"},                // SOP: waiting, owner_decides
	"personal_verification_open_with_ask":        {"check", "seen"},                // SOP: waiting, owner_decides
}

func TestTriageFollowsTheSharedCases(t *testing.T) {
	left := maps.Clone(redesignedPlaces)
	for _, c := range readTriageCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			td := c.Input.Todo
			if at := c.Input.RestoredAt; !at.IsZero() {
				td.RestoredAt = &at
			}
			want := [2]string{c.Expected.Section, c.Expected.Rule}
			if redesigned, ok := left[c.Name]; ok {
				if delete(left, c.Name); redesigned == want {
					t.Fatal("the shared case says so too: drop it from redesignedPlaces")
				}
				want = redesigned
			}
			got := placeForTest(td, lookupOf(c.Input.Sessions), c.Input.Now)
			if got.Section != want[0] || got.Rule != want[1] {
				t.Fatalf("got %s / %s, want %s / %s", got.Section, got.Rule, want[0], want[1])
			}
			if !c.Expected.Last.IsZero() && !got.Last.Equal(c.Expected.Last) {
				t.Fatalf("last %v, want %v", got.Last, c.Expected.Last)
			}
		})
	}
	if len(left) != 0 {
		t.Fatalf("no shared case is named %v", slices.Collect(maps.Keys(left)))
	}
}

func TestTodoBookSupersededActiveReplacementAndPlanIsolation(t *testing.T) {
	s, _ := newQuietService(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	failedAt, cancelAt := now.Add(-2*time.Hour), now.Add(-time.Hour)
	failedLogin := &todobook.Todo{ID: "todo_fail_login", Title: "Fix login crash #512", PlanID: "plan_batch", CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline"}
	failedDocs := &todobook.Todo{ID: "todo_fail_docs", Title: "Update account guide", PlanID: "plan_batch", CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "box offline"}
	activeLogin := &todobook.Todo{ID: "todo_active_login", Title: "Fix login crash #512", PlanID: "plan_batch", CreatedAt: cancelAt, UpdatedAt: now.Add(-10 * time.Minute)}
	cancelledDocs := &todobook.Todo{ID: "todo_cancel_docs", Title: "Update account guide", PlanID: "plan_batch", CreatedAt: cancelAt, UpdatedAt: cancelAt, DoneAt: &cancelAt, CancelledAt: &cancelAt, DoneBy: db.DoneByCancelled}
	openConcernDocs := &todobook.Todo{ID: "todo_concern_docs", Title: "Update account guide", Kind: db.KindConcern, CreatedAt: cancelAt, UpdatedAt: now.Add(-30 * time.Minute)}
	failedClosedPlan := &todobook.Todo{ID: "todo_fail_closed_plan", Title: "Deploy billing service", PlanID: "plan_done", CreatedAt: failedAt, UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "no launcher"}
	doneClosedPlan := &todobook.Todo{ID: "todo_done_closed_plan", Title: "Verify billing rollout", PlanID: "plan_done", CreatedAt: failedAt, UpdatedAt: cancelAt, DoneAt: &cancelAt, DoneBy: db.DoneByReview}

	somedayUntil := now.Add(24 * time.Hour)
	somedayDocs := &todobook.Todo{
		ID: "todo_someday_docs", Title: "Update docs", SomedayUntil: &somedayUntil,
		CreatedAt: now.Add(-20 * time.Minute), UpdatedAt: now,
	}
	all := []*todobook.Todo{failedLogin, failedDocs, activeLogin, cancelledDocs, openConcernDocs, somedayDocs, failedClosedPlan, doneClosedPlan}
	seed := map[string]*todobook.Todo{}
	for _, td := range all {
		seed[td.ID] = td
	}
	seedTodoMap(s, seed)

	rows := make([]readmodel.ListedTodo, len(all))
	for i, td := range all {
		rows[i] = readmodel.ListedTodo{Todo: *td}
	}
	gotBook := s.todoSupersededFor(rows, now)
	if target, ok := gotBook[failedLogin.ID]; !ok || target[0] != activeLogin.ID || target[1] != activeLogin.Title {
		t.Fatalf("todoSupersededFor[failedLogin] = %v (%v), want %s", target, ok, activeLogin.ID)
	}
	if target, ok := gotBook[failedDocs.ID]; ok {
		t.Fatalf("todoSupersededFor[failedDocs] = %v, want unsuperseded", target)
	}
	if target, ok := gotBook[failedClosedPlan.ID]; !ok || target[0] != doneClosedPlan.ID {
		t.Fatalf("todoSupersededFor[failedClosedPlan] = %v (%v), want %s", target, ok, doneClosedPlan.ID)
	}
	facts := make([]projection.Facts, len(rows))
	for i := range rows {
		facts[i] = supersededFacts(rows[i].Todo)
	}
	if whole := projection.SupersededWithSessionsAt(facts, now); !whole[failedLogin.ID] || whole[failedDocs.ID] || !whole[failedClosedPlan.ID] {
		t.Fatalf("over the whole list: %v", whole)
	}
	bookEditRow(s, activeLogin.ID, func(t *todobook.Todo) { t.Title = "Completely unrelated follow-up" })
	if target, ok := s.todoSupersededFor([]readmodel.ListedTodo{{Todo: *failedLogin}}, now)[failedLogin.ID]; ok {
		t.Fatalf("after retitling activeLogin, failedLogin should no longer be superseded; got %v", target)
	}
}
