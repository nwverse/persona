package integration_test

import (
	"context"
	"testing"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
)

// After A hands the direction to B, both leader records can be in the direction book; keying briefs by the fixed id
// must keep only B's record deterministically, regardless of map iteration order.
func TestKeyDirectionRecordsKeepsCurrentLead(t *testing.T) {
	store, observer, _ := postgres(t)
	g.Put(t, store, settings.ProfileKey, map[string]any{
		"machine_id": "mac", "main": g.Main, "leaders": []string{"A"}, "tasks_kernel": true,
	})
	if _, err := observer.Exec(context.Background(), `WITH ended AS (
			UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id='A' RETURNING seat_id
		), began AS (
			INSERT INTO assistant_supervisors(conversation_id,scope) VALUES('B','direction') RETURNING seat_id
		) INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id)
		  SELECT began.seat_id,ended.seat_id,'A' FROM began,ended`); err != nil {
		t.Fatal(err)
	}
	dir := supervisionstore.Open(store, g.Main, "", nil)
	ids, err := dir.Identities(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	records := map[string]directionowner.Direction{
		"A": {Name: "old-lead"},
		"B": {Name: "current-lead"},
	}
	for i := 0; i < 20; i++ {
		out := source.KeyDirectionRecords(ids, records)
		if len(out) != 1 {
			t.Fatalf("iteration %d: got %d records %+v, want 1", i, len(out), out)
		}
		record, ok := out["A"]
		if !ok || record.Name != "current-lead" {
			t.Fatalf("iteration %d: record = %+v, want B under A", i, record)
		}
	}
}
