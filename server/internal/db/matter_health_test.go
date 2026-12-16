package db

import (
	"testing"
	"time"
)

func TestMatterJobHealth(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC()
	for _, id := range []string{"root", "step", "closing"} {
		parent := "root"
		if id == "root" {
			parent = ""
		}
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, PartOf: parent, ItemType: ItemTypeTask, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_supervision(todo_id,supervisor) VALUES ('root','lead');
 INSERT INTO supervised_jobs(id,supervisor_id,todo_id,title,probe_kind,probe_target,dedup_key)
 VALUES ('job','lead','step','Sync','builtin','target','key')`); err != nil {
		t.Fatal(err)
	}
	seen := []string{"root", "step", "closing"}
	check := func(want string, complete bool) time.Time {
		t.Helper()
		if err := d.ReconcileMatters(ctx, seen, nil, complete); err != nil {
			t.Fatal(err)
		}
		rows, err := d.MatterHealth(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Kind == "matter" && r.ID == "root" && r.State == want {
				return r.Since
			}
		}
		t.Fatalf("want %s: %+v", want, rows)
		return time.Time{}
	}
	check("ok", false)
	seen = seen[:2]
	check("ok", true)
	seen = append(seen, "closing")
	first := check("violation", true)
	if !check("violation", true).Equal(first) {
		t.Fatal("repeated incident")
	}
	for _, tc := range []struct {
		bind, observed, alert string
		enabled, shadow, live bool
	}{
		{"root", "running", "healthy", true, false, true},
		{"step", "resting", "healthy", true, false, true},
		{"step", "running", "stalled", true, false, false},
		{"step", "waiting_confirmation", "waiting_confirmation", true, false, false},
		{"step", "paused", "healthy", true, false, false},
		{"root", "failed", "failed", true, false, false},
		{"root", "running", "healthy", true, true, false},
		{"root", "running", "healthy", false, false, false},
		{"root", "completed", "completed", true, false, false},
	} {
		if _, err := d.pool.Exec(ctx, `UPDATE supervised_jobs SET todo_id=$1,observed_state=$2,alert_state=$3,enabled=$4,shadow=$5 WHERE id='job'`, tc.bind, tc.observed, tc.alert, tc.enabled, tc.shadow); err != nil {
			t.Fatal(err)
		}
		ok, err := d.MatterJobContinues(ctx, "root", "closing")
		if err != nil || ok != tc.live {
			t.Fatalf("%+v: %v %v", tc, ok, err)
		}
		if tc.bind == "step" {
			if ok, err := d.MatterJobContinues(ctx, "root", "step"); ok || err != nil {
				t.Fatal(ok, err)
			}
		}
		if tc.live {
			check("ok", true)
		} else {
			check("violation", true)
		}
	}
}
