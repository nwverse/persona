package book

import (
	"context"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) {
	os.Exit(dbtest.Main(m))
}

func openWindowStore(t testing.TB) *repositorystore.Store {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	st := repositorystore.New(database)
	if err := st.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestTodoWindowPostgres(t *testing.T) {
	st := openWindowStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := now.Add(-records.ResidentAge)
	old := cutoff.Add(-time.Hour)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"open", "recent", "exact", "accepted", "cancelled", "requested", "owner", "human", "other", "pending", "failed", "dependency", "shared", "conflict", "handoff", "followup", "unconfirmed"} {
		row := db.TodoRow{ID: id, Title: "Example task", Notes: "Archived notes", CreatedAt: old, UpdatedAt: old, DoneAt: &old, DoneBy: db.DoneByReview, OwnerRequested: id == "owner", Audience: "autonomous"}
		state := "accepted"
		brief := `{"started_by":"leader"}`
		switch id {
		case "open":
			row.DoneAt = nil
			row.DoneBy = ""
			row.After = []string{"dependency"}
			state = ""
		case "recent":
			row.DoneAt = &now
		case "exact":
			row.DoneAt = &cutoff
		case "cancelled":
			state = "cancelled"
			row.DoneBy = db.DoneByCancelled
		case "requested":
			brief = `{"started_by":"leader","request":{"text":"Example"}}`
		case "human":
			row.Audience = "human"
		case "other":
			brief = `{"started_by":"assistant"}`
		case "pending":
			state = "needs_user"
		case "failed":
			row.StartError = "Try later"
			row.DoneBy = ""
			state = ""
		}
		must(st.CreateTodo(ctx, row))
		ledger := db.TodoSupervisionRow{TodoID: id, Supervisor: "example", State: state, Reviews: []byte("[]"), DoneWhen: []string{"Check results"}, UpdatedAt: old}
		if id == "open" {
			ledger.InvestigationFindings = []byte(`{"items":[{"disposition":{"follow_up_todo_ids":["followup"]}}]}`)
		}
		must(st.PutTodoSupervision(ctx, ledger))
		if state == "accepted" && id != "unconfirmed" {
			_, err := st.SeeTodo(ctx, id, &now)
			must(err)
		}
		key := "brief_" + id
		if id == "shared" {
			key = "brief_open"
		} else {
			_, err := st.CreateTaskBrief(ctx, db.TaskBriefRow{ID: key, Brief: []byte(brief), CreatedAt: old, UpdatedAt: old})
			must(err)
		}
		_, err := st.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{TodoID: id, BriefID: key, LinkedAt: old})
		must(err)
	}
	var value string
	must(st.QueryRow(ctx, `UPDATE todos SET lifecycle='open',close_reason=NULL WHERE id='conflict' RETURNING id`).Scan(&value))
	must(st.QueryRow(ctx, `INSERT INTO todo_context_handoffs(id,operation_id,todo_id) VALUES ('sample','sample','handoff') RETURNING id`).Scan(&value))
	ids, err := st.ResidentTodoIDs(ctx, cutoff)
	must(err)
	want := []string{"conflict", "dependency", "exact", "failed", "followup", "handoff", "open", "pending", "recent", "shared", "unconfirmed"}
	slicesSort(ids)
	if !equalStrings(ids, want) {
		t.Fatalf("resident %v, want %v", ids, want)
	}
	selected := db.WithTodoSelection(ctx, ids, false)
	rows, err := st.ListTodos(selected)
	must(err)
	ledgers, err := st.ListTodoSupervision(selected)
	must(err)
	briefRows, links, err := st.ListTaskBriefs(selected)
	must(err)
	if len(rows) != len(want) || len(ledgers) != len(want) || len(links) != len(want) || len(briefRows) != len(want)-1 {
		t.Fatalf("startup rows %d ledgers %d links %d briefs %d", len(rows), len(ledgers), len(links), len(briefRows))
	}
	none, err := st.ListTodos(db.WithTodoSelection(ctx, nil, false))
	must(err)
	if len(none) != 0 {
		t.Fatal("empty selection read all tasks")
	}
	cold, err := st.ColdTodoCount(ctx, ids)
	must(err)
	if cold != 6 {
		t.Fatalf("cold count %d", cold)
	}
	var all []string
	after := ""
	for {
		page, err := st.TodoHistoryPage(ctx, after, ids, 2)
		must(err)
		if len(page) == 0 {
			break
		}
		if page[0] <= after {
			t.Fatal("cursor did not advance")
		}
		all = append(all, page...)
		after = page[len(page)-1]
	}
	if len(all) != cold {
		t.Fatal(all)
	}
	archived := map[string]bool{}
	must(st.VisitColdTodos(ctx, cutoff, append(all, ids...), func(id string, _ int64, _, _ time.Time, leader bool) { archived[id] = leader }))
	if !maps.Equal(archived, map[string]bool{"accepted": true, "cancelled": true, "owner": false, "requested": false, "human": false, "other": false}) {
		t.Fatal(archived)
	}
	got, err := st.TodoGroup(ctx, "accepted")
	must(err)
	if !equalStrings(got, []string{"accepted"}) {
		t.Fatal(got)
	}

	ledgerByID := map[string]db.TodoSupervisionRow{}
	for _, ledger := range ledgers {
		ledgerByID[ledger.TodoID] = ledger
	}
	hot := map[string]*Todo{}
	for i := range rows {
		todo := todoFromRow(rows[i])
		if ledger, ok := ledgerByID[rows[i].ID]; ok {
			todo.Supervision = SupervisionFromRow(ledger)
		}
		hot[todo.ID] = todo
	}
	b := New(NewConfig(WithConfigStore(func() any { return st })))
	b.rows = hot
	b.history = records.NewTodoHistory(st, DecodeSupervision)
	b.window.Bind(st, &b.mu, &b.gen, hot, nil, nil)
	_, err = b.SweepHistory(ctx, now.Add(time.Minute), HistorySweepDeps{
		briefs: briefs.New(),
		stages: stages.New(nil),
	})
	must(err)
	if hot["exact"] != nil || len(hot) != len(want)-1 {
		t.Fatal("boundary did not advance")
	}
	row, err := st.GetTodo(ctx, "exact")
	must(err)
	if row == nil || row.Notes != "Archived notes" {
		t.Fatal("lost cold task")
	}
}

func TestTodoWindowSessionEvidence(t *testing.T) {
	st := openWindowStore(t)
	ctx := t.Context()
	at := time.Now().UTC().Add(-2 * records.ResidentAge)
	for _, id := range []string{"first", "second", "other"} {
		if err := st.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Archived work", Origin: "main", CreatedAt: at, UpdatedAt: at, DoneAt: &at}); err != nil {
			t.Fatal(err)
		}
		machine := "box"
		if id == "other" {
			machine = "elsewhere"
		}
		var got string
		if err := st.QueryRow(ctx, `INSERT INTO todo_agents(todo_id,machine_id,session_id,linked_at,released_at,dismissed_at,cwd) VALUES ($1,$2,'past',$3,$3,$3,$4) RETURNING todo_id`, id, machine, at, "/example/"+id).Scan(&got); err != nil {
			t.Fatal(err)
		}
	}

	b := New(NewConfig(WithConfigStore(func() any { return st })))
	b.rows = map[string]*Todo{
		"live": {ID: "live", Agents: []TodoAgent{{MachineID: "box", SessionID: "past", Cwd: "/example/live"}}},
	}
	b.window.Bind(st, &b.mu, &b.gen, b.rows, nil, nil)
	runs, err := b.SessionRuns(ctx, map[string]bool{"past": true})
	if err != nil {
		t.Fatal(err)
	}
	if !equalStrings(runs.Todos("past"), []string{"first", "live", "other", "second"}) {
		t.Fatal(runs.Todos("past"))
	}
	if _, kept := runs.LeaderDirs("elsewhere", "past"); !kept {
		t.Fatal("lost archived directory")
	}
}

func slicesSort(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j-1] > values[j]; j-- {
			values[j-1], values[j] = values[j], values[j-1]
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
