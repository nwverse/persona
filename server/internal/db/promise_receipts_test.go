package db

import (
	"strings"
	"testing"
	"time"
)

func TestPromiseReceiptPrivacy(t *testing.T) {
	d, ctx := open(t), t.Context()
	scope, key := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if _, err := d.pool.Exec(ctx, `INSERT INTO assistant_tracks(slug,title) VALUES ('private-test','Example');
 INSERT INTO assistant_supervisors(conversation_id,scope,space_slug) VALUES ('space-lead','space','private-test')`); err != nil {
		t.Fatal(err)
	}
	write := func(session, hash, label string) error {
		return d.ApplyPromiseReceipts(ctx, scope, session, map[string]string{hash: label}, nil)
	}
	if write("main", "short", "follow-up") == nil || write("main", key, "private text") == nil || write("main", key, strings.Repeat("x", 61)) == nil {
		t.Fatal("accepted unsafe receipt")
	}
	for range 2 {
		if err := write("space-lead", key, "weekly check"); err != nil {
			t.Fatal(err)
		}
	}
	n, ids, labels, err := d.PromiseReceipts(ctx, scope)
	if err != nil || n != 1 || len(ids) != 1 || ids[0] != key[:12] || labels[0] != "" {
		t.Fatal(n, ids, labels, err)
	}
	if err := d.ApplyPromiseReceipts(ctx, scope, "space-lead", nil, []string{key}); err != nil {
		t.Fatal(err)
	}
	if n, _, _, err := d.PromiseReceipts(ctx, scope); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestRetireOpenPlans(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC()
	for _, tc := range []struct {
		id, session, task, state string
		days                     int
	}{
		{"old", "main", "{}", "open", 15}, {"other", "other", "{}", "open", 9}, {"rotate", "main", "{}", "open", 9},
		{"fresh", "main", "{}", "open", 4}, {"bound", "main", `{"reuse_todo":"bound"}`, "open", 20},
		{"started", "main", "{}", "started", 22}, {"linked", "main", "{}", "open", 17},
	} {
		at := now.AddDate(0, 0, -tc.days)
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{ID: tc.id, Conversation: tc.session, Tasks: []byte("[" + tc.task + "]"), State: tc.state, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.CreateTodo(ctx, TodoRow{ID: "related", Title: "Related", PlanID: "linked", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ scope, want string }{{"", "old"}, {"main", "rotate"}, {"main", ""}} {
		rows, err := d.RetireOpenPlans(ctx, tc.scope, now)
		if err != nil || tc.want == "" && len(rows) != 0 || tc.want != "" && (len(rows) != 1 || rows[0].ID != tc.want || rows[0].State != "dismissed") {
			t.Fatal(rows, err)
		}
	}
}
