package permconfirm_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/db"
)

// offerRecords is a store of what offers look up; it counts the reads of one record and the reads of several.
type offerRecords struct {
	platform.Store
	single, batch, settings int
	fail                    error
}

func (s *offerRecords) Setting(context.Context, string, any) (bool, error) {
	s.settings++
	return false, nil
}

func (s *offerRecords) deletions(machine, session string) (json.RawMessage, bool) {
	return json.RawMessage(`{"session_id":"` + session + `"}`), machine == "old" && session == "gone"
}

func (s *offerRecords) ConversationDeletion(_ context.Context, machine, session string) (json.RawMessage, bool, error) {
	s.single++
	raw, found := s.deletions(machine, session)
	return raw, found, nil
}

func (s *offerRecords) ConversationDeletions(_ context.Context, machine string, sessions []string) (map[string]json.RawMessage, error) {
	s.batch++
	out := map[string]json.RawMessage{}
	for _, id := range sessions {
		if raw, found := s.deletions(machine, id); found {
			out[id] = raw
		}
	}
	return out, s.fail
}

func (s *offerRecords) custody(machine, session string) *db.CustodyRow {
	if session != "gone" {
		return nil
	}
	return &db.CustodyRow{ChildMachine: machine, ChildSession: session, TodoID: "todo_a", ResolvedLaunch: json.RawMessage(`{"runtime":"claude"}`)}
}

func (s *offerRecords) Custody(_ context.Context, machine, session string) (*db.CustodyRow, error) {
	s.single++
	return s.custody(machine, session), nil
}

func (s *offerRecords) Custodies(_ context.Context, machines, sessions []string) ([]db.CustodyRow, error) {
	s.batch++
	var out []db.CustodyRow
	for i := range sessions {
		if row := s.custody(machines[i], sessions[i]); row != nil {
			out = append(out, *row)
		}
	}
	return out, s.fail
}

func (s *offerRecords) LatestModelRouting(_ context.Context, todo string) (*db.ModelRoutingRow, error) {
	s.single++
	if todo != "todo_a" {
		return nil, nil
	}
	return &db.ModelRoutingRow{TodoID: todo, Tier: "dev", Detail: json.RawMessage(`{"args":{"tier":"dev"}}`)}, nil
}

func (s *offerRecords) LatestModelRoutings(ctx context.Context, todos []string) (map[string]db.ModelRoutingRow, error) {
	s.batch++
	return map[string]db.ModelRoutingRow{"todo_a": {TodoID: "todo_a", Tier: "dev", Detail: json.RawMessage(`{"args":{"tier":"dev"}}`)}}, s.fail
}

func (s *offerRecords) StartedTaskPlansForTodo(_ context.Context, todo string) ([]db.TaskPlanRow, error) {
	s.single++
	if todo != "todo_a" {
		return nil, nil
	}
	return []db.TaskPlanRow{{ID: "plan_a"}}, nil
}

func (s *offerRecords) StartedTaskPlansForTodos(context.Context, []string) (map[string][]db.TaskPlanRow, error) {
	s.batch++
	return map[string][]db.TaskPlanRow{"todo_a": {{ID: "plan_a"}}}, s.fail
}

func (s *offerRecords) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.single++
	if id != "plan_a" {
		return nil, db.ErrTaskPlanNotFound
	}
	return &db.TaskPlanRow{ID: id}, nil
}

func (s *offerRecords) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.batch++
	return []db.TaskPlanRow{{ID: "plan_a"}}, s.fail
}

type tombstone struct {
	ID string `json:"session_id"`
}

type offerCase struct{ todo, plan, session string }

var (
	offerCases   = []offerCase{{"todo_a", "plan_a", "gone"}, {"todo_b", "plan_b", "here"}}
	offerAliases = []string{"new", "old"} // of the one computer, "new" now
	twoOffers    = func() (offers permconfirm.Offers) {
		for _, o := range offerCases {
			offers.AddPlan(o.plan)
			offers.AddAgent(o.todo, o.session, "new", offerAliases)
		}
		return offers
	}()
)

// lookUp makes each lookup of twoOffers in ctx; every one of them has an answer of its own, some that there is nothing.
func lookUp(t *testing.T, ctx context.Context, st *offerRecords) {
	t.Helper()
	for i, o := range offerCases {
		first := i == 0
		row, found, err := permconfirm.DeletedConversation[tombstone](ctx, st, offerAliases, o.session)
		if err != nil || found != first || found && row.ID != "gone" {
			t.Errorf("%s: deletion %+v %v %v", o.todo, row, found, err)
		}
		launch, ok := permconfirm.StoredLaunch(ctx, st, "new", o.session)
		if ok != first || ok && (launch.Runtime != "claude" || string(launch.Todo) != "todo_a") {
			t.Errorf("%s: launch %+v %v", o.todo, launch, ok)
		}
		last, err := permconfirm.LatestDispatch(ctx, st, o.todo)
		if err != nil || (last != nil) != first || last != nil && last.Tier != "dev" {
			t.Errorf("%s: dispatch %+v %v", o.todo, last, err)
		}
		plans, err := permconfirm.StartedPlans(ctx, st, o.todo)
		if err != nil || (len(plans) == 1) != first {
			t.Errorf("%s: plans %+v %v", o.todo, plans, err)
		}
		plan, err := permconfirm.StoredPlan(ctx, st, o.plan)
		if first && (err != nil || plan.ID != "plan_a") || !first && !errors.Is(err, db.ErrTaskPlanNotFound) {
			t.Errorf("%s: plan %+v %v", o.todo, plan, err)
		}
	}
}

// reads runs f and checks how many reads of several records and of one it made.
func (s *offerRecords) reads(t *testing.T, what string, several, one int, f func()) {
	t.Helper()
	s.batch, s.single = 0, 0
	f()
	if s.batch != several || s.single != one {
		t.Errorf("%s: %d reads of several records and %d of one, want %d and %d", what, s.batch, s.single, several, one)
	}
}

const (
	batches = 6  // one for each kind, deletions for each of the two ids of the computer
	alone   = 12 // the two offers' lookups, one by one
)

// What two decisions look up is read once, for both. A request that words them twice reads it once too.
func TestReadOffersOnceForAll(t *testing.T) {
	st := &offerRecords{}
	st.reads(t, "one wording", batches, 0, func() { lookUp(t, permconfirm.ReadOffers(t.Context(), st, twoOffers), st) })
	st.reads(t, "another wording", batches, 0, func() { lookUp(t, permconfirm.ReadOffers(t.Context(), st, twoOffers), st) })
	request := permconfirm.ShareOffers(t.Context())
	st.reads(t, "two wordings in a request", batches, 0, func() {
		for range 2 {
			lookUp(t, permconfirm.ReadOffers(request, st, twoOffers), st)
		}
	})
	st.reads(t, "a decision without an offer", 1, 0, func() {
		var offers permconfirm.Offers
		offers.AddPlan("plan_a")
		offers.AddPlan("plan_a")
		offers.AddPlan("")
		offers.AddAgent("todo_a", "", "", nil) // no Agent has worked on it
		if _, err := permconfirm.StoredPlan(permconfirm.ReadOffers(t.Context(), st, offers), st, "plan_a"); err != nil {
			t.Error(err)
		}
	})
}

// A read of several that fails answers nothing: each lookup is made alone, and the next wording tries again.
func TestReadOffersAfterAFailure(t *testing.T) {
	st, request := &offerRecords{fail: errors.New("unavailable")}, permconfirm.ShareOffers(t.Context())
	st.reads(t, "failing", batches, alone, func() { lookUp(t, permconfirm.ReadOffers(request, st, twoOffers), st) })
	st.fail = nil
	st.reads(t, "working again", batches, 0, func() { lookUp(t, permconfirm.ReadOffers(request, st, twoOffers), st) })
}

// A list may start an Agent, for a stage whose time is up. The request's ctx answers it nothing that was read for the
// offers, before and after they were worded, and no setting either.
func TestOnlyTheWordingReadsWhatOffersShare(t *testing.T) {
	st, request := &offerRecords{}, permconfirm.ShareOffers(t.Context())
	settings := func(ctx context.Context) (reads int) {
		before := st.settings
		for range 3 {
			if _, err := models.MemoSetting(ctx, st, models.LaunchersHiddenKey, new([]string)); err != nil {
				t.Error(err)
			}
		}
		return st.settings - before
	}
	for i := range 2 {
		st.reads(t, "beside the wording", 0, alone, func() { lookUp(t, request, st) })
		if n := settings(request); n != 3 {
			t.Errorf("the request read a setting %d times of 3 from the store", n)
		}
		if n := settings(permconfirm.ReadOffers(request, st, twoOffers)); n != 1-i {
			t.Errorf("wording %d of the request read a setting %d times", i+1, n)
		}
	}
}

// The Agent that goes on is the one linked last of those at work; with none at work, the one linked last. The first of
// two linked at one moment stays.
func TestPredecessor(t *testing.T) {
	type agent struct {
		id     int
		active bool
		at     int
	}
	state := func(a agent) (bool, time.Time) { return a.active, time.Unix(int64(a.at), 0) }
	for _, tc := range []struct {
		agents []agent
		want   int
	}{
		{nil, 0},
		{[]agent{{1, false, 5}}, 1},
		{[]agent{{1, false, 5}, {2, false, 9}, {3, false, 7}}, 2},
		{[]agent{{1, false, 9}, {2, true, 1}, {3, false, 99}}, 2},
		{[]agent{{1, true, 5}, {2, true, 9}, {3, true, 7}}, 2},
		{[]agent{{1, true, 5}, {2, true, 5}}, 1},
		{[]agent{{1, false, 5}, {2, false, 5}}, 1},
	} {
		got, found := permconfirm.Predecessor(tc.agents, state)
		if got.id != tc.want || found != (tc.want != 0) {
			t.Errorf("%+v: %+v %v, want %d", tc.agents, got, found, tc.want)
		}
	}
}
