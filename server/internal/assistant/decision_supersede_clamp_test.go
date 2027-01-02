package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestPatchDecisionSupersedesSyncsClampedUpdatedAt keeps the generic monotonic
// updated_at clamp visible to the book projection: a supersede PATCH clamps the
// stored timestamp and a fresh service reads the same value from detail and list.
// The database-level clamp itself is covered by TestMonotonicSupersedeStamp in db.
func TestPatchDecisionSupersedesSyncsClampedUpdatedAt(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	todo := e.create("Clamped decision time")
	ctx := t.Context()

	type decisionReply struct {
		Decision struct {
			ID string `json:"id"`
		} `json:"decision"`
		Inserted bool `json:"inserted"`
	}
	post := func(body string) decisionReply {
		w := e.must(http.MethodPost, "/api/v1/todos/"+todo.ID+"/decisions", body)
		var out decisionReply
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode decision: %v %s", err, w.Body.String())
		}
		if !out.Inserted || out.Decision.ID == "" {
			t.Fatalf("decision not inserted: %+v", out)
		}
		return out
	}
	old := post(`{"question":"Approach?","choice":"Option A"}`)
	next := post(`{"question":"Approach?","choice":"Option B"}`)

	future := time.Now().UTC().Truncate(time.Microsecond).Add(10 * time.Minute)
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE todos SET updated_at = $1 WHERE id = $2`, future, todo.ID)
		return err
	}); err != nil {
		t.Fatalf("set future updated_at: %v", err)
	}

	// A fresh service loads the clamped book row from the database.
	s := newServiceOn(t, e.f, database)
	patch := func(supersede string) {
		req := asApp(httptest.NewRequest(http.MethodPatch,
			"/api/v1/todos/"+todo.ID+"/decisions/"+next.Decision.ID,
			strings.NewReader(`{"supersedes_id":"`+supersede+`"}`)))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("PATCH supersede=%q: %d %s", supersede, w.Code, w.Body.String())
		}
	}
	readAt := func() (single, listed time.Time) {
		detail := httptest.NewRecorder()
		s.ServeHTTP(detail, asApp(httptest.NewRequest(http.MethodGet, "/api/v1/todos/"+todo.ID, nil)))
		var d struct {
			Todo struct {
				UpdatedAt time.Time `json:"updated_at"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(detail.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode detail: %v %s", err, detail.Body.String())
		}
		list := httptest.NewRecorder()
		s.ServeHTTP(list, asApp(httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)))
		var l struct {
			Todos []struct {
				ID        string    `json:"id"`
				UpdatedAt time.Time `json:"updated_at"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(list.Body.Bytes(), &l); err != nil {
			t.Fatalf("decode list: %v %s", err, list.Body.String())
		}
		for _, row := range l.Todos {
			if row.ID == todo.ID {
				return d.Todo.UpdatedAt, row.UpdatedAt
			}
		}
		t.Fatalf("todo %s missing from list", todo.ID)
		return time.Time{}, time.Time{}
	}

	patch(old.Decision.ID)
	want1 := future.Add(time.Microsecond)
	gotSingle, gotListed := readAt()
	if !gotSingle.Equal(want1) || !gotListed.Equal(want1) {
		t.Fatalf("after first clamp: detail=%v list=%v, want %v", gotSingle, gotListed, want1)
	}

	patch("")
	want2 := want1.Add(time.Microsecond)
	gotSingle, gotListed = readAt()
	if !gotSingle.Equal(want2) || !gotListed.Equal(want2) {
		t.Fatalf("after clear clamp: detail=%v list=%v, want %v", gotSingle, gotListed, want2)
	}
}
