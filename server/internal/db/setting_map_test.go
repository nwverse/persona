package db

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"testing"
	"time"
)

func TestSettingMapUpgradeAndHandover(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	sql, err := migrations.ReadFile("migrations/manager/20261219195600_setting_map_entries.sql")
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"sessions.archived", "assistant.acceptance", TodoStagesKey}
	for _, key := range keys {
		if _, err := d.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES ($1,'{"keep":{"unknown":9007199254740993},"remove":true}')`, key); err != nil {
			t.Fatal(err)
		}
	}
	run := func() {
		t.Helper()
		if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run()
	lease, err := d.AcquireManagerWriterLease(ctx, "writer", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("lease: %v", err)
	}
	d.SetWriterLease(lease)
	for _, key := range keys {
		version := func() string {
			t.Helper()
			var x string
			if err := d.pool.QueryRow(ctx, `SELECT xmin::text FROM setting_map_entries WHERE setting_key=$1 AND member='keep'`, key).Scan(&x); err != nil {
				t.Fatal(err)
			}
			return x
		}
		initial := version()
		// An old writer changes the document between schema expansion and cutover.
		if _, err := d.pool.Exec(ctx, `UPDATE settings SET value=value || '{"late":42}' WHERE key=$1`, key); err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		rev, ok, err := d.SettingWithRevision(ctx, key, &doc)
		if err != nil || !ok || string(doc["late"]) != "42" {
			t.Fatalf("legacy read: %v %v", doc, err)
		}
		delete(doc, "remove")
		doc["added"] = json.RawMessage(`{"stage":"ready"}`)
		if _, ok, err := d.CompareSettingRevision(ctx, key, rev, doc); err != nil || !ok {
			t.Fatalf("split: %v", err)
		}
		if _, ok, err := d.CompareSettingRevision(ctx, key, rev, map[string]int{}); err != nil || ok {
			t.Fatalf("stale replacement: %v", err)
		}
		run()
		if initial != version() {
			t.Fatal("unchanged member rewritten")
		}
		var valid bool
		if err := d.pool.QueryRow(ctx, `SELECT pg_column_size(value)<40 AND
 (SELECT count(*) FROM setting_map_entries WHERE setting_key=$1)=3 FROM settings WHERE key=$1`, key).Scan(&valid); err != nil || !valid {
			t.Fatalf("physical split %s: %v", key, err)
		}
	}
	stage, err := d.TodoStageSnapshot(ctx, "added")
	if err != nil || string(stage) != `{"stage": "ready"}` {
		t.Fatalf("stage: %s %v", stage, err)
	}
	values, err := d.Settings(ctx, keys)
	if err != nil || len(values) != len(keys) {
		t.Fatalf("batch: %v", err)
	}
	if err := d.ReleaseManagerWriterLease(ctx, lease); err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(nil)
	for _, key := range keys {
		var same bool
		if err := d.pool.QueryRow(ctx, `SELECT value=$2::jsonb AND value->'keep'->>'unknown'='9007199254740993'
 AND value ? 'added' AND value ? 'late' AND NOT (value ? 'remove') FROM settings WHERE key=$1`, key, values[key]).Scan(&same); err != nil || !same {
			t.Fatalf("legacy handover %s: %v", key, err)
		}
		if _, err := d.pool.Exec(ctx, `UPDATE settings SET value='{}' WHERE key=$1`, key); err != nil {
			t.Fatal(err)
		}
		var empty map[string]int
		if ok, err := d.Setting(ctx, key, &empty); err != nil || !ok || len(empty) != 0 {
			t.Fatalf("legacy deletion resurrected: %v %v", empty, err)
		}
	}
}

func TestSettingMapConcurrentEdits(t *testing.T) {
	d := open(t)
	other := connectTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const key = "assistant.todo_stages"
	want := map[string]int{}
	errs := make(chan error, 12)
	for i := range cap(errs) {
		db := []*DB{d, other}[i%2]
		id := fmt.Sprint(i)
		want[id] = i
		go func() {
			_, err := db.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
				stages := map[string]int{}
				if raw != nil {
					if err := json.Unmarshal(raw, &stages); err != nil {
						return nil, err
					}
				}
				stages[id] = i
				return json.Marshal(stages)
			})
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var got map[string]int
	if ok, err := d.TakeSetting(ctx, key, &got); err != nil || !ok || !maps.Equal(got, want) {
		t.Fatalf("lost edit: %v %v", got, err)
	}
	if ok, err := d.Setting(ctx, key, &got); err != nil || ok {
		t.Fatalf("take: %v", err)
	}
}
