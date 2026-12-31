//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/update"
)

// Where the hub writes the setting for an older build: in its cleanup at every stop, before the database closes, and
// on the updater's way back to the old binary, before it runs it (an exec skips the cleanup).
func TestPushSentWrittenAtStopAndBeforeGoingBack(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	start := func(t *testing.T) (*Hub, func() int) {
		h := newTestHub(t)
		setPushClock(h, func() time.Time { return now })
		store := gradingStoreOf(h)
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP0, "new-1", "Delivered")); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Second, "the delivered push to be saved", func() bool { return len(store.sentTable()) == 1 })
		return h, func() int {
			var list []json.RawMessage
			if _, err := store.Setting(context.Background(), pushSentSettingKey, &list); err != nil {
				t.Fatal(err)
			}
			return len(list)
		}
	}
	t.Run("stop", func(t *testing.T) {
		h, entries := start(t)
		budget := newShutdownBudget(h.cfg)
		h.shutdown = budget
		t.Cleanup(budget.close)
		atClose := -1
		h.closeDatabaseAfterWorkers(func() {}, func(context.Context) error { atClose = entries(); return nil })
		if atClose != 1 {
			t.Fatalf("the setting held %d entries when the database closed, want the delivered push", atClose)
		}
	})
	t.Run("going back", func(t *testing.T) {
		h, entries := start(t)
		atExec := -1
		h.upd.Exec = func(string) error { atExec = entries(); return nil }
		h.upd.Rollback(update.Pending{FromVersion: "v1-202611021500", ToBuild: 202611021700}, "test")
		if atExec != 1 {
			t.Fatalf("the setting held %d entries when the old binary ran, want the delivered push", atExec)
		}
	})
}
