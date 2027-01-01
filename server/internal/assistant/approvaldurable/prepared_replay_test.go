package approvaldurable

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestReplayJournalLegacyZeroCreatedAtUsesCutoff pins the old-record replay
// boundary: a zero CreatedAt and empty fingerprint select the update-time
// cutoff match even when WaitingUntil is set; the stored card's normal
// timestamp must not be compared against that zero value.
func TestReplayJournalLegacyZeroCreatedAtUsesCutoff(t *testing.T) {
	created := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	updated := created.Add(time.Minute)
	waitingUntil := created.Add(24 * time.Hour)
	storedCall := proto.Interaction{
		ID: "ix_legacy_replay", MachineID: "mac", SessionID: "s1", CreatedAt: created, Detachable: true,
	}
	// The reconnecting hook carries a fresh display timestamp, so the primary
	// occurrence lookup misses and the legacy cutoff fallback is used.
	ix := storedCall
	ix.CreatedAt = updated.Add(time.Second)
	legacy := JournalEntry{
		ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID,
		UpdatedAt: updated, WaitingUntil: waitingUntil,
	}
	for _, tc := range []struct {
		name   string
		stored proto.Interaction
		want   bool
	}{
		{"stored call at the cutoff", storedCall, true},
		{"newer occurrence fails closed", func() proto.Interaction {
			newer := storedCall
			newer.CreatedAt = updated.Add(time.Second)
			return newer
		}(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := &JournalFlow{}
			flow.journal.loaded = true
			flow.journal.list = []JournalEntry{legacy}
			st := newPreparedStore()
			st.records[ix.ID] = &db.InteractionRecord{Interaction: tc.stored, Status: "pending"}
			port := &legacyReplayPort{st: st}
			jp := newHandoverPort(t, nil, false)
			entry, found, err := flow.replayJournal(port, jp, context.Background(), ix)
			if err != nil {
				t.Fatal(err)
			}
			if found != tc.want {
				t.Fatalf("ReplayJournal found = %v, want %v (entry %+v)", found, tc.want, entry)
			}
			if found && entry.WaitingUntil.IsZero() {
				t.Fatal("the matched legacy entry lost its waiting deadline")
			}
		})
	}
}

type legacyReplayPort struct {
	DetachedReplayPort
	st platform.Store
}

func (p *legacyReplayPort) Store() platform.Store         { return p.st }
func (p *legacyReplayPort) HistoryTimeout() time.Duration { return time.Second }
