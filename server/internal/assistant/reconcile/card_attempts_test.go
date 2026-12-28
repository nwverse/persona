package reconcile

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type replayAttempts map[string][]assistantwire.CardAttempt

func (l replayAttempts) AppendInteractionAttempt(_ context.Context, key string, a assistantwire.CardAttempt) error {
	l[key] = append(l[key], a)
	return nil
}

func TestCardAttemptReplay(t *testing.T) {
	var items []db.OutboxItem
	var send []assistantwire.OutboxItem
	log := replayAttempts{}
	for _, id := range []string{"first", "second", "third", "stale", "settled"} {
		n := assistantwire.Notification{ID: id, Interaction: &proto.Interaction{ID: id, CreatedAt: time.Unix(100, 0), Summary: "private-sentinel"}}
		body, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, db.OutboxItem{Kind: "push", ID: id, Body: body})
		send = append(send, assistantwire.OutboxItem{ID: id, Notification: &n})
	}
	items[4].Result = `{"ok":true}`
	local := []assistantwire.OutboxNotificationResult{{ID: "settled", Result: assistantwire.NotifyResult{OK: true}}}
	sent := send[:3]
	res, err := LegacyReplay(sent, func(it assistantwire.OutboxItem) (assistantwire.NotifyResult, error) {
		if it.ID == "second" {
			return assistantwire.NotifyResult{}, context.DeadlineExceeded
		}
		return assistantwire.NotifyResult{OK: true, Held: true, Reason: "secret_batch"}, nil
	}, t.Logf)
	if err == nil || len(res.Done) != 1 {
		t.Fatal("legacy replay did not stop")
	}
	if err := RecordReplay(t.Context(), log, items, sent, []string{"stale"}, local, res, err, true); err != nil {
		t.Fatal(err)
	}
	for i, code := range []string{"secret_batch", "timeout", "", "stale", ""} {
		rows := log[send[i].Notification.CardOccurrence()]
		if code == "" && len(rows) == 0 {
			continue
		}
		if len(rows) != 1 || rows[0].ErrorCode != code || rows[0].Channel != "outbox" {
			t.Errorf("item %d: %+v", i, rows)
		}
	}
	if err := RecordReplay(t.Context(), log, items, sent[1:], nil, nil, assistantwire.OutboxResult{}, nil, false); err != nil {
		t.Fatal(err)
	}
	rows := log[sent[1].Notification.CardOccurrence()]
	if len(rows) != 2 || rows[1].Status != "unknown" {
		t.Fatalf("missing receipt counted as delivery: %+v", rows)
	}
}
