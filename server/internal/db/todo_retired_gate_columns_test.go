package db

import (
	"context"
	"testing"
	"time"
)

// TestRetiredGateColumnsStayPhysicalAndUntouched proves PR 1 stops reading and writing the
// retired investigation gate columns while the historical columns and migrations stay in place.
// The columns keep their raw sentinel values through the application's supervision update and
// decision insert paths; a new decision row gets the database default instead of an app value.
func TestRetiredGateColumnsStayPhysicalAndUntouched(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	// Both retired columns remain in the migrated schema.
	for _, tc := range []struct{ table, column string }{
		{"todo_supervision", "investigation_findings"},
		{"todo_decisions", "drops_findings"},
	} {
		var exists bool
		if err := d.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema='public' AND table_name=$1 AND column_name=$2)`,
			tc.table, tc.column).Scan(&exists); err != nil {
			t.Fatalf("information_schema %s.%s: %v", tc.table, tc.column, err)
		}
		if !exists {
			t.Fatalf("retired column %s.%s was dropped; migrations must stay intact", tc.table, tc.column)
		}
	}

	if err := d.CreateTodo(ctx, TodoRow{ID: "todo_retired_cols", Title: "Retired columns", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}

	// Create the supervision row through the application, then stamp the retired column directly.
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{
		TodoID: "todo_retired_cols", Supervisor: "owner", State: "working",
		DoneWhen: []string{"Check results"}, Reviews: []byte(`[]`), UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	sentinel := `{"items":[{"id":"legacy","version":1}]}`
	if _, err := d.pool.Exec(ctx,
		`UPDATE todo_supervision SET investigation_findings = $1::jsonb WHERE todo_id = $2`,
		sentinel, "todo_retired_cols"); err != nil {
		t.Fatal(err)
	}

	// An ordinary supervision update must not read, overwrite or clear the retired column.
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{
		TodoID: "todo_retired_cols", Supervisor: "owner", State: "accepted",
		DoneWhen: []string{"Check results"}, Reviews: []byte(`[]`), UpdatedAt: base.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	var sameSup bool
	if err := d.pool.QueryRow(ctx,
		`SELECT investigation_findings = $1::jsonb FROM todo_supervision WHERE todo_id=$2`,
		sentinel, "todo_retired_cols").Scan(&sameSup); err != nil {
		t.Fatal(err)
	}
	if !sameSup {
		t.Fatal("investigation_findings changed by supervision update")
	}

	// An existing decision keeps a stamped retired value; a new decision does not populate it.
	insertDecision := func(id string, at time.Time) {
		t.Helper()
		ok, err := d.InsertTodoDecision(ctx, TodoDecisionRow{
			ID: id, TodoID: "todo_retired_cols", Question: "Q", Choice: "C",
			Source: DecisionManual, CreatedAt: at,
		})
		if err != nil || !ok {
			t.Fatalf("insert %s: ok=%v err=%v", id, ok, err)
		}
	}
	insertDecision("dec_legacy", base)
	legacyDrops := []string{"legacy-finding"}
	if _, err := d.pool.Exec(ctx,
		`UPDATE todo_decisions SET drops_findings = $1::text[] WHERE id = $2`,
		legacyDrops, "dec_legacy"); err != nil {
		t.Fatal(err)
	}
	insertDecision("dec_new", base.Add(time.Minute))

	var sameDrops bool
	if err := d.pool.QueryRow(ctx,
		`SELECT drops_findings = $1::text[] FROM todo_decisions WHERE id='dec_legacy'`,
		legacyDrops).Scan(&sameDrops); err != nil {
		t.Fatal(err)
	}
	if !sameDrops {
		t.Fatal("drops_findings on the legacy decision changed")
	}
	var newDrops any
	if err := d.pool.QueryRow(ctx, `SELECT drops_findings FROM todo_decisions WHERE id='dec_new'`).Scan(&newDrops); err != nil {
		t.Fatal(err)
	}
	if newDrops != nil {
		t.Fatalf("new decision wrote retired drops_findings: %v", newDrops)
	}
}
