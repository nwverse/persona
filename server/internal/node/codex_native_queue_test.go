package node

import (
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestCodexNativeQueueProjection(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	n := remoteTestNode(t)
	home := t.TempDir()
	path := realPath(writeAppRollout(t, home, remoteRaw, t.TempDir(), time.Now()))
	n.registerCodex(home, remoteRaw, path)
	_, _ = connectRemoteFixture(t, n, home, "queue-owner", remoteRaw)
	db := filepath.Join(home, "queue_1.sqlite")
	sql := func(query string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, query).CombinedOutput(); err != nil {
			t.Fatalf("sqlite: %v: %s", err, out)
		}
	}
	sql(`CREATE TABLE queued_items(id TEXT PRIMARY KEY, thread_id TEXT, payload_json TEXT, queue_order INTEGER, created_at_ms INTEGER);
 INSERT INTO queued_items VALUES ('first','` + remoteRaw + `','{"UserInput":{"client_id":"one","content":[{"type":"text","text":"same follow-up"}]}}',1,1);
 INSERT INTO queued_items VALUES ('second','` + remoteRaw + `','{"UserInput":{"client_id":"two","content":[{"type":"text","text":"same follow-up"}]}}',2,2);
 INSERT INTO queued_items VALUES ('other','` + remoteOther + `','{"UserInput":{"content":[{"type":"text","text":"other thread"}]}}',1,1);`)
	check := func(want []string) {
		t.Helper()
		for _, row := range n.codexSessions(map[string]bool{}) {
			if row.SourceThreadID != remoteRaw {
				continue
			}
			if !reflect.DeepEqual(row.Queued, want) {
				t.Fatalf("queue = %v, want %v", row.Queued, want)
			}
			if (row.Capabilities.QueueEdit != nil && *row.Capabilities.QueueEdit) || (row.Capabilities.QueueSendNow != nil && *row.Capabilities.QueueSendNow) {
				t.Fatal("projection invented queue control capabilities")
			}
			return
		}
		t.Fatal("missing remote session")
	}
	check([]string{"same follow-up", "same follow-up"})
	sql("DELETE FROM queued_items WHERE id='first'")
	check([]string{"same follow-up"})
	sql("ALTER TABLE queued_items RENAME TO unavailable_items")
	check([]string{"same follow-up"}) // Failed inventory must preserve the last confirmed queue.
	sql("ALTER TABLE unavailable_items RENAME TO queued_items")
	// A fresh reader reconstructs the pending queue, independently of a send receipt.
	queued, err := codexNativeQueue(home)
	if err != nil || !reflect.DeepEqual(queued[remoteRaw], []string{"same follow-up"}) {
		t.Fatalf("reload = %v, %v", queued, err)
	}
	sql("DELETE FROM queued_items WHERE id='second'")
	check(nil)
}
