package permconfirm_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/db"
)

// offerRecords is a store of what offers look up; it counts the reads of one record and the reads of several.
type offerRecords struct {
	single, batch int
	fail          error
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

// Two decisions' records are read once, together; each then finds its own, the ones that have none included. A second
// ReadOffers in the round reads nothing again, also after the first one failed. A dispatch has no round: it reads the
// store each time.
func TestReadOffersOnceForAll(t *testing.T) {
	aliases := []string{"new", "old"}
	offers := []permconfirm.OfferOf{{Todo: "todo_a", Session: "gone", Machine: "new", Aliases: aliases}, {Todo: "todo_b", Session: "here", Machine: "new", Aliases: aliases}}
	type tombstone struct {
		ID string `json:"session_id"`
	}
	for name, tc := range map[string]struct {
		ctx           func() context.Context
		fail          error
		batch, single int
	}{
		"in a round":            {func() context.Context { return permconfirm.OfferRound(t.Context()) }, nil, 5, 0},
		"a failed batch":        {func() context.Context { return permconfirm.OfferRound(t.Context()) }, errors.New("unavailable"), 5, 10},
		"no round (a dispatch)": {t.Context, nil, 0, 20},
	} {
		t.Run(name, func(t *testing.T) {
			st, ctx := &offerRecords{fail: tc.fail}, tc.ctx()
			for range 2 { // the check of a kept list, then its build
				if tc.batch > 0 {
					permconfirm.ReadOffers(ctx, st, offers)
				}
				for _, o := range offers {
					row, found, err := permconfirm.DeletedConversation[tombstone](ctx, st, o.Aliases, o.Session)
					if err != nil || found != (o.Todo == "todo_a") || found && row.ID != "gone" {
						t.Errorf("%s: deletion %+v %v %v", o.Todo, row, found, err)
					}
					launch, ok := permconfirm.StoredLaunch(ctx, st, o.Machine, o.Session)
					if ok != (o.Todo == "todo_a") || ok && (launch.Runtime != "claude" || string(launch.Todo) != "todo_a") {
						t.Errorf("%s: launch %+v %v", o.Todo, launch, ok)
					}
					last, err := permconfirm.LatestDispatch(ctx, st, o.Todo)
					if err != nil || (last != nil) != (o.Todo == "todo_a") || last != nil && last.Tier != "dev" {
						t.Errorf("%s: dispatch %+v %v", o.Todo, last, err)
					}
					plans, err := permconfirm.StartedPlans(ctx, st, o.Todo)
					if err != nil || (len(plans) == 1) != (o.Todo == "todo_a") {
						t.Errorf("%s: plans %+v %v", o.Todo, plans, err)
					}
				}
			}
			if st.batch != tc.batch || st.single != tc.single {
				t.Errorf("%d reads of several records and %d of one, want %d and %d", st.batch, st.single, tc.batch, tc.single)
			}
		})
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
