package plancheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func bindings(t *testing.T, database *db.DB) []db.WorkEvent {
	t.Helper()
	events, err := database.WorkEvents(t.Context(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var rows []db.WorkEvent
	for _, ev := range events {
		if ev.Kind == "dispatch_binding" {
			rows = append(rows, ev)
		}
	}
	return rows
}

func Recovered(t *testing.T, database *db.DB, key string) {
	rows := bindings(t, database)
	if len(rows) != 1 || rows[0].Detail["action_key"] != key || rows[0].SessionID != "already-launched" || rows[0].Detail["match"] != "unknown" || rows[0].Detail["requested_model"] != nil || rows[0].Detail["requested_effort"] != nil {
		t.Fatal("wrong recovered binding", rows)
	}
}

func QualityBinding(t *testing.T, database *db.DB, todo string, enable func(bool), replace func(context.Context) (*assistantwire.TodoContextHandoff, error)) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if dc.RequestTarget(ctx, database, nil) != nil {
		t.Fatal("default collected")
	}
	enable(true)
	run, err := database.ReadTodoRun(ctx, todo)
	must(err)
	key := dc.Digest("proposal")
	initial := func(op, key string) error {
		return dc.RecordStart(ctx, database, todo, "box", "agent01", op, key, &run, &dc.Receipt{Model: "seed"})
	}
	must(initial("private-op", key))
	must(initial("private-op", key))
	read := func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", i + 1, time.Unix(int64(i+1), 0), []assistantwire.ReviewCheck{{Criterion: "test", Evidence: []string{"one", "two"}[i]}}
	}
	first, _, err := dc.Quality(ctx, database, todo, "", 1, read)
	must(err)
	second, _, err := dc.Quality(ctx, database, todo, "", 2, read)
	must(err)
	if dc.QualityNext(ctx, todo, "next", 1, 2) || dc.QualityNext(first, todo, "next", 1, 2) || dc.QualityNext(second, todo, "retry", 1, 2) || !dc.QualityNext(second, todo, "next", 1, 2) {
		t.Fatal("wrong quality marker")
	}
	h, err := replace(second)
	must(err)
	if h == nil || h.DeliveryStatus != "accepted" {
		t.Fatal("no accepted handoff")
	}
	must(initial("late", ""))
	replay := func() error {
		return dc.RecordReplacement(ctx, database, todo, string(h.OperationID), h, &dc.Receipt{Model: "different"})
	}
	must(replay())
	enable(false)
	if dc.RequestTarget(ctx, database, nil) != nil {
		t.Fatal("disabled collected")
	}
	must(dc.RecordStart(ctx, database, todo, string(h.TargetMachine), string(h.TargetSession), "closed", "", &run, &dc.Receipt{Model: "closed"}))
	rows := bindings(t, database)
	if len(rows) != 2 {
		t.Fatalf("bindings %d", len(rows))
	}
	a, b := rows[0].Detail, rows[1].Detail
	if a["action_key"] != key || b["action_kind"] != "quality_next" || b["action_key"] != dc.Digest("quality_next", todo, string(h.OperationID)) || b["attempt_id"] == a["attempt_id"] || b["requested_model"] != "gpt-5" || rows[1].SessionID != string(h.TargetSession) {
		t.Fatal("wrong target binding", a, b)
	}
	for _, r := range rows {
		d := r.Detail
		if d["match"] != "unknown" || d["request_id"] != nil || d["served_model"] != nil || d["served_effort"] != nil {
			t.Fatal("invented receipt")
		}
	}
}

func OwnerReplay(t *testing.T, database *db.DB, todo string, request func(string, string, string) *httptest.ResponseRecorder, restart func(), starts func() int) {
	decode := func(w *httptest.ResponseRecorder) assistantwire.TodoContextHandoff {
		var result struct {
			Handoff assistantwire.TodoContextHandoff `json:"handoff"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Handoff
	}
	w := request("POST", "/api/v1/todos/"+todo+"/handoff",
		`{"operation_id":"op_pg_1","launcher":"codex","prompt":"Continue with Postgres persistence."}`)
	if w.Code != http.StatusOK {
		t.Fatalf("handoff = %d %s", w.Code, w.Body.String())
	}
	got := decode(w)
	// Reload in a brand new Service backed by the same database: handoff survives restarts
	// and preserves idempotency for op_pg_1.
	restart()
	listW := request("GET", "/api/v1/todos/"+todo+"/handoffs", "")
	if listW.Code != http.StatusOK {
		t.Fatalf("restarted GET handoffs = %d %s", listW.Code, listW.Body.String())
	}
	var listed struct {
		Handoffs []assistantwire.TodoContextHandoff `json:"handoffs"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil || len(listed.Handoffs) != 1 {
		t.Fatalf("restarted handoffs mismatch: %+v err=%v", listed, err)
	}
	if listed.Handoffs[0].ID != got.ID || listed.Handoffs[0].DeliveryStatus != "accepted" ||
		listed.Handoffs[0].Summary != got.Summary {
		t.Fatalf("restarted handoff did not preserve exact fields: %+v", listed.Handoffs[0])
	}
	if !strings.Contains(listed.Handoffs[0].Summary, "Single-flight per token key") {
		t.Fatalf("persisted handoff summary missing recorded decision:\n%s", listed.Handoffs[0].Summary)
	}
	// Retrying op_pg_1 after restart stays strictly idempotent via the Postgres unique index.
	startsBefore := starts()
	retryW := request("POST", "/api/v1/todos/"+todo+"/handoff",
		`{"operation_id":"op_pg_1","launcher":"codex","prompt":"Continue with Postgres persistence."}`)
	if retryW.Code != http.StatusOK {
		t.Fatalf("restarted idempotent retry = %d %s", retryW.Code, retryW.Body.String())
	}
	retried := decode(retryW)
	if retried.ID != got.ID {
		t.Fatalf("restarted retry created new handoff: %+v", retried)
	}
	if starts() != startsBefore {
		t.Fatalf("restarted retry started another worker: before=%d after=%d", startsBefore, starts())
	}
	if len(bindings(t, database)) != 0 {
		t.Fatal("ordinary handoff marked")
	}
}
