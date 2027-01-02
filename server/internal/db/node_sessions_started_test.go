package db

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestPersonaStartedSessionsIndexed(t *testing.T) {
	d, ctx := open(t), t.Context()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	t.Run("settings", func(t *testing.T) {
		dbtest.CheckStartedSessionSettings(t, tx, personaStartedSessionsRecentSQL, personaStartedSessionsAllSQL, personaStartedSessionRows)
	})
	// Populate realistic retained history so the planner distinguishes a bounded
	// timestamp index from scanning every primary-key row on one machine.
	if _, err := tx.Exec(ctx, `INSERT INTO node_sessions(machine_id,session_id,started_at,updated_at,launcher,cwd)
	 SELECT 'box','history-' || n,now()-interval '1 year',now()-interval '1 year','default','/repo'
	 FROM generate_series(1,20000) n;
	 ANALYZE node_sessions;
	 SET LOCAL enable_seqscan=off`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct{ name, sql, types, args string }{
		{"recent", personaStartedSessionsRecentSQL, "text[],text[],timestamptz", "ARRAY['box'], ARRAY['session'], now() - interval '1 hour'"},
		{"all", personaStartedSessionsAllSQL, "text[]", "ARRAY['box']"},
	} {
		name := "usage_provenance_" + q.name
		if _, err := tx.Exec(ctx, "PREPARE "+name+"("+q.types+") AS "+q.sql); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode="+mode); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(ctx, "EXPLAIN EXECUTE "+name+"("+q.args+")")
			if err != nil {
				t.Fatal(err)
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(lines, "\n")
			if strings.Contains(plan, "Seq Scan on node_sessions") || !strings.Contains(plan, "Index") {
				t.Fatalf("%s %s: unindexed query:\n%s", q.name, mode, plan)
			}
			if q.name == "recent" && (!strings.Contains(plan, "node_sessions_started") || !strings.Contains(plan, "node_sessions_updated") || !strings.Contains(plan, "node_sessions_pkey")) {
				t.Fatalf("missing bounded lookup indexes:\n%s", plan)
			}
		}
		if _, err := tx.Exec(ctx, "DEALLOCATE "+name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPersonaStartedSessionsPostgres(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-90 * 24 * time.Hour)

	mustPut := func(machine, sid string, s NodeSession) {
		t.Helper()
		if err := d.PutNodeSession(ctx, machine, sid, s); err != nil {
			t.Fatalf("PutNodeSession(%s, %s): %v", machine, sid, err)
		}
	}
	mustPut("box", "persona-1", NodeSession{
		Launcher: "default", Cwd: "/repo/app", StartedAt: now.Add(-5 * time.Minute), LaunchTranscript: "tx-1",
	})
	mustPut("box", "ext-resume", NodeSession{
		Launcher: "default", Cwd: "/repo/app", StartedAt: now.Add(-4 * time.Minute), ExternalResume: true,
	})
	mustPut("box", "legacy-obs", NodeSession{
		UltracodeProcess: []byte(`{"pid":1}`),
	})
	mustPut("box", "old-with-creation", NodeSession{
		Launcher: "default", Cwd: "/repo/app", StartedAt: old, CreationID: "todo_old",
	})
	mustPut("box", "old-plain", NodeSession{
		Launcher: "default", Cwd: "/repo/app", StartedAt: old,
	})
	// Backdate both old rows so only the batch session ID can recover their provenance.
	if _, err := d.pool.Exec(ctx, `UPDATE node_sessions SET updated_at = $1 WHERE machine_id = 'box' AND session_id IN ('old-plain', 'old-with-creation')`, old); err != nil {
		t.Fatal(err)
	}

	got, err := d.PersonaStartedSessions(ctx, now.Add(-60*24*time.Hour), []string{"box"}, []string{"old-with-creation"})
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := got[[2]string{"box", "persona-1"}]; !ok || !at.Equal(now.Add(-5*time.Minute)) {
		t.Fatalf("persona-1 = (%v, %v)", at, ok)
	}
	if at, ok := got[[2]string{"box", "tx-1"}]; !ok || !at.Equal(now.Add(-5*time.Minute)) {
		t.Fatalf("launch_transcript tx-1 = (%v, %v)", at, ok)
	}
	if _, ok := got[[2]string{"box", "ext-resume"}]; ok {
		t.Fatal("external_resume session must not be treated as Persona-started")
	}
	if _, ok := got[[2]string{"box", "legacy-obs"}]; ok {
		t.Fatal("legacy unknown-start observation must not be treated as Persona-started")
	}
	if _, ok := got[[2]string{"box", "old-with-creation"}]; !ok {
		t.Fatal("session with creation_id must be included")
	}
	if _, ok := got[[2]string{"box", "old-plain"}]; ok {
		t.Fatal("plain session older than cutoff should be excluded")
	}
	all, err := d.PersonaStartedSessions(ctx, time.Time{}, []string{"box"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := all[[2]string{"box", "old-plain"}]; !ok {
		t.Fatal("zero cutoff lost the scoped old session")
	}
	empty, err := d.PersonaStartedSessions(ctx, time.Time{}, nil, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty scope: %+v %v", empty, err)
	}
	other, err := d.PersonaStartedSessions(ctx, time.Time{}, []string{"other-box"}, []string{"persona-1"})
	if err != nil || len(other) != 0 {
		t.Fatalf("cross-machine session leak: %+v %v", other, err)
	}
}
