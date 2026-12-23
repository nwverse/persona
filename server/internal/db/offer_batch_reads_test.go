package db

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The batch reads of what execution offers look up answer for each to-do and Agent what the read of that one alone does.
func TestOfferBatchReadsMatchTheSingleReads(t *testing.T) {
	d, ctx := open(t), t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	todos := []string{"todo_none", "", "todo_a"} // no record, no id, and one named twice
	machines, sessions := []string{"box", "", "box"}, []string{"none", "", "session_a"}
	for i, id := range []string{"todo_a", "todo_b", "todo_c"} {
		todos = append(todos, id)
		session := "session_" + id[len("todo_"):]
		machines, sessions = append(machines, "box", "other"), append(sessions, session, session)
		must(d.PutCustody(ctx, CustodyRow{ChildMachine: "box", ChildSession: session, ParentKind: CustodyParentConversation, ParentSession: "main", TodoID: id,
			ResolvedLaunch: json.RawMessage(fmt.Sprintf(`{"runtime":"claude","preset":"p%d"}`, i))}))
		for n := range 3 { // the last active one counts, the later of two at one moment
			must(d.PutModelRouting(ctx, ModelRoutingRow{At: at.Add(time.Duration(min(n, 1)) * time.Minute), TodoID: id, Active: true, Tier: fmt.Sprintf("%s-%d", id, n), Detail: json.RawMessage(`{}`)}))
		}
		must(d.PutModelRouting(ctx, ModelRoutingRow{At: at.Add(time.Hour), TodoID: id, Tier: "a trial", Detail: json.RawMessage(`{}`)}))
	}
	must(d.PutModelRouting(ctx, ModelRoutingRow{At: at, Active: true, Tier: "of no to-do", Detail: json.RawMessage(`{}`)}))
	for id, plan := range map[string][2]string{ // one plan names two to-dos, one to-do has two plans, one plan has not started
		"plan_1": {"started", `[{"todo_id":"todo_a"},{"todo_id":"todo_b"}]`}, "plan_2": {"started", `[{"todo_id":"todo_a"}]`},
		"plan_3": {"open", `[{"todo_id":"todo_c"}]`}} {
		must(d.CreateTaskPlan(ctx, TaskPlanRow{ID: id, Conversation: "main", State: plan[0], Tasks: json.RawMessage(plan[1]), CreatedAt: at, UpdatedAt: at}))
	}

	custodies, err := d.Custodies(ctx, machines, sessions)
	must(err)
	for i := range sessions {
		want, err := d.Custody(ctx, machines[i], sessions[i])
		must(err)
		at := slices.IndexFunc(custodies, func(r CustodyRow) bool { return r.ChildMachine == machines[i] && r.ChildSession == sessions[i] })
		if (want == nil) != (at < 0) || want != nil && !reflect.DeepEqual(custodies[at], *want) {
			t.Errorf("custody of %s on %s: %+v, want %+v", sessions[i], machines[i], custodies, want)
		}
	}
	if len(custodies) != 3 {
		t.Errorf("%d custody records, want 3", len(custodies))
	}
	routings, err := d.LatestModelRoutings(ctx, todos)
	must(err)
	plans, err := d.StartedTaskPlansForTodos(ctx, todos)
	must(err)
	byID := func(a, b TaskPlanRow) int { return strings.Compare(a.ID, b.ID) }
	for _, id := range todos {
		if id == "" { // no caller asks for one without an id
			continue
		}
		want, err := d.LatestModelRouting(ctx, id)
		must(err)
		if got, ok := routings[id]; ok != (want != nil) || ok && !reflect.DeepEqual(got, *want) {
			t.Errorf("latest dispatch of %s: %+v, want %+v", id, got, want)
		}
		alone, err := d.StartedTaskPlansForTodo(ctx, id)
		must(err)
		got := plans[id]
		slices.SortFunc(got, byID)
		slices.SortFunc(alone, byID)
		if !reflect.DeepEqual(got, alone) {
			t.Errorf("started plans of %s: %+v, want %+v", id, got, alone)
		}
	}
	if len(routings) != 3 || routings["todo_a"].Tier != "todo_a-2" || len(plans["todo_a"]) != 2 || len(plans["todo_b"]) != 1 || len(plans) != 2 {
		t.Errorf("read %+v and %+v", routings, plans)
	}
}
