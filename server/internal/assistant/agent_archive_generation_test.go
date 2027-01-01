//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func archiveGenerationStored(t *testing.T, database *db.DB, sid string) (archiveread.Record, bool) {
	t.Helper()
	var records map[string]archiveread.Record
	if _, err := database.Setting(t.Context(), agentarchive.SettingKey, &records); err != nil {
		t.Fatal(err)
	}
	rec, ok := records[archiveread.RuntimeListID("mac", sid)]
	return rec, ok
}

func archiveGenerationAfter(t *testing.T, operation string, previous, next time.Time) {
	t.Helper()
	if !next.After(previous) {
		t.Errorf("%s did not strictly advance the archive change marker: previous=%s next=%s", operation, previous.Format(time.RFC3339Nano), next.Format(time.RFC3339Nano))
	}
}

func TestAgentArchiveGenerationForcePublishUsesCompletionMark(t *testing.T) {
	row := proto.Session{MachineID: "mac", SessionID: "force-publish-after-completion", Agent: "codex", Status: proto.StatusBlocked,
		State: proto.StateNeedsYou, UpdatedAt: time.Now().Add(-time.Hour).UTC()}
	database := managerDB(t)
	ft := newFleetTestOn(t, database)
	ft.s.agentPrefs().LoadSnoozes(t.Context()) // before the first list, as fleetStart does; a late retry would republish it
	t.Cleanup(func() { ft.s.archives().Native().Awaited(context.Background(), "mac", row.SessionID) })
	ft.f.mu.Lock()
	ft.f.sessions["mac"] = nil
	ft.f.mu.Unlock()
	row.MachineID = "mac"
	ft.d.setSessions("mac", []proto.Session{row})

	playNativeNode(ft, "mac")
	closeStarted := make(chan struct{})
	finishClose := make(chan struct{})
	ft.d.setArchiveCall(row.MachineID, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.close" {
			close(closeStarted)
			<-finishClose
		}
		return map[string]any{"native": nativearchive.Done}, nil
	})
	done := make(chan error, 1)
	go func() { done <- ft.s.archives().ForceClose(t.Context(), "mac", row.SessionID) }()
	<-closeStarted
	started, ok := archiveGenerationStored(t, database, row.SessionID)
	if !ok || !started.Archived {
		t.Fatalf("missing provisional archive: %+v present=%v", started, ok)
	}

	// Let close completion save its metadata, then hold its publish while a newer re-archive commits.
	ft.s.fleet.sentMu.Lock()
	locked := true
	defer func() {
		if locked {
			ft.s.fleet.sentMu.Unlock()
		}
	}()
	close(finishClose)
	waitUntil(t, func() bool {
		rec, present := archiveGenerationStored(t, database, row.SessionID)
		return present && rec.ChangedAt.Equal(started.ChangedAt) && !rec.ClosedAt.IsZero()
	})
	if err := ft.s.archives().Record(t.Context(), row, true); err != nil {
		t.Fatal(err)
	}
	newer, ok := archiveGenerationStored(t, database, row.SessionID)
	if !ok || !newer.Archived || !newer.ClosedAt.IsZero() {
		t.Fatalf("newer re-archive: %+v present=%v", newer, ok)
	}
	archiveGenerationAfter(t, "re-archive after close completion", started.ChangedAt, newer.ChangedAt)
	ft.s.fleet.sentMu.Unlock()
	locked = false
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	final, ok := archiveGenerationStored(t, database, row.SessionID)
	if !ok || !final.Archived || !final.ChangedAt.Equal(newer.ChangedAt) || !final.ClosedAt.Equal(newer.ClosedAt) {
		t.Fatalf("stale close publish restored the newer archive: final=%+v present=%v newer=%+v", final, ok, newer)
	}
	restarted := newFleetTestOn(t, database)
	restarted.s.agentPrefs().LoadSnoozes(t.Context())
	t.Cleanup(func() { restarted.s.archives().Native().Awaited(context.Background(), "mac", row.SessionID) })
	restarted.d.setSessions("mac", []proto.Session{row})
	if _, _, err := restarted.s.archives().Lookup(t.Context(), "mac", row.SessionID); err != nil {
		t.Fatal(err)
	}
	published := restarted.s.agentArchives.Published()
	at, archived := published.ArchivedAt("mac", row.SessionID)
	if !archived || !at.Equal(newer.ChangedAt) || published.ClosedAfter("mac", row.SessionID, time.Time{}) {
		t.Fatalf("restart lost the re-archive after stale publish: archived=%v at=%v newer=%+v", archived, at, newer)
	}
}
