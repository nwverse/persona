package db

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A table that references todos, or a todos column, added later must be judged by todoOwnershipSQL or named here as
// something a personal to-do has too. Otherwise the storage split would drop it without a word.
func TestTodoOwnershipCoversTheSchema(t *testing.T) {
	personalTables := strings.Fields(`pt_items pt_handoff_receipts todo_imports todo_images todo_category_assignments
		todo_visuals todo_freshness_signals todo_reconcile_proposals`)
	personalColumns := strings.Fields(`id title notes project source inbox_item created_at updated_at
		done_at done_by done_reason reopened_at due_at due_date remind_at reminded_at priority someday_until restored_at
		owner_requested owner_priority_override direction_id conversation_id audience quiet seen_at auto_seen_undone
		review_at expires_at review_interval_sec lifecycle_state last_reviewed_at review_count state_revision reopen_epoch`)
	// Every to-do gets the first four. Checks allow the others only beside waiting_kind and execution_state.
	derivedColumns := strings.Fields(`direction_stored lifecycle close_reason state_legacy_basis
		waiting_on execution_ask_id execution_wait_actor execution_can_wait execution_wait_source execution_wait_ref execution_wake execution_wake_at`)

	d := TodoInventoryReader(t, "")
	var tables, columns []string
	if err := d.QueryRow(t.Context(), `SELECT
		ARRAY(SELECT DISTINCT conrelid::regclass::text FROM pg_constraint WHERE contype = 'f' AND confrelid = 'todos'::regclass),
		ARRAY(SELECT attname::text FROM pg_attribute WHERE attrelid = 'todos'::regclass AND attnum > 0 AND NOT attisdropped)`).Scan(&tables, &columns); err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 || len(columns) == 0 {
		t.Fatal("the schema has no to-dos")
	}
	judged := func(pattern string) bool { return regexp.MustCompile(pattern).MatchString(todoOwnershipSQL) }
	for _, table := range tables {
		if judged(`(FROM|JOIN) `+table+`\b`) == slices.Contains(personalTables, table) && table != "todo_appointments" {
			t.Errorf("%s must be either ownership evidence or a table personal to-dos have", table)
		}
	}
	for _, column := range columns {
		if !judged(`\bt\.`+column+`\b`) && !slices.Contains(personalColumns, column) && !slices.Contains(derivedColumns, column) {
			t.Errorf("todos.%s must be ownership evidence, a column personal to-dos keep, or a derived one", column)
		}
	}
}

// The integration stores no item_type: "task" would move its new to-dos from the personal list to the task list today.
// The split keeps them as tasks all the same, by the integration's own record.
func TestProjectTodoIsATaskForTheSplitOnly(t *testing.T) {
	f := ptDelivering(t)
	made := f.create(t, ptOpID(), 12, "synthetic twelve")
	if made.Created == nil || made.Created.ItemType != "" {
		t.Fatalf("created %+v", made.Created)
	}
	verdicts, err := ReadTodoOwnership(t.Context(), f.d)
	if err != nil || len(verdicts) != 1 {
		t.Fatalf("verdicts %+v, %v", verdicts, err)
	}
	if v := verdicts[0]; v.Owner != TodoOwnerTask || v.Category != TodoEvidenceExtended || v.Reason != "project_integration" {
		t.Errorf("verdict %+v", v)
	}
}
