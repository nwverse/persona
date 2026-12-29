package handover_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

func TestReservedAfterGenerationRenameFailure(t *testing.T) {
	dir := t.TempDir()
	st := handover.NewStore(dir)
	blocked := filepath.Join(dir, "gen-1.json")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	snap := snapshotAt(1)
	if _, err := st.Write(snap); !errors.Is(err, handover.ErrPublish) {
		t.Fatal(err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	got, err := st.Reserved(0)
	if err != nil || got.Digest != handover.Seal(snap).Digest {
		t.Fatalf("recovery: %v, %v", got, err)
	}
}

func TestReservedBetweenCommitAndInstall(t *testing.T) {
	r := newRig(t)
	snap := snapshotOf(t, r, 1)
	snap.Entries[1].AdapterBlob = []byte("pending-approval")
	if _, err := r.store.Write(snap); err != nil {
		t.Fatal(err)
	}
	_, streams, err := r.c.TakeBack(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range streams {
		_ = a.Stream.Close()
	}
	got, err := r.store.Reserved(1)
	if err != nil || got.Generation != 2 || string(got.Entries[1].AdapterBlob) != "pending-approval" {
		t.Fatalf("after crash: %+v %v", got, err)
	}
	if _, _, err := r.c.TakeBack(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	r.store.Installed()
	if _, err := r.store.Reserved(2); !errors.Is(err, handover.ErrNoSnapshot) {
		t.Fatalf("installed generation replayed: %v", err)
	}
}

func TestReservedRetryKeepsFreshSession(t *testing.T) {
	r := newRig(t)
	snap, err := r.store.Write(snapshotOf(t, r, 1))
	if err != nil {
		t.Fatal(err)
	}
	r.stdio.add("new", "claude", false)
	marker := filepath.Join(r.dir, "committed")
	if err := os.Mkdir(marker, 0700); err != nil {
		t.Fatal(err)
	}
	recovery := handover.RunnerRecovery{Host: r.stdio, Retrying: true, Logf: t.Logf}
	report, attached, _, err := recovery.Adopt(t.Context(), r.store, snap, false, false, "next", []sessionhost.Host{r.stdio, r.pty}, r.spawner, r.locker)
	if err != nil || len(attached) != 4 || report.Committed() || !errors.Is(recovery.PersistenceErr, handover.ErrCommit) {
		t.Fatalf("adopt: %+v %v %v", report, err, recovery.PersistenceErr)
	}
	for _, a := range attached {
		if a.Entry.Conv == "new" {
			t.Fatal("took an unrelated reader")
		}
	}
	repair := handover.NewRepair(r.store, snap)
	if repair.Finish() {
		t.Fatal("committed while blocked")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if !repair.Finish() || committed(t, r.store) != 1 {
		t.Fatal("repair required another connection")
	}
	health, err := r.stdio.Probe(t.Context(), sessionhost.Ref{Conv: "new", Impl: sessionhost.ImplNodeRunner})
	if err != nil || !health.Alive {
		t.Fatal("new reader lost", err)
	}
}

func TestReservedMergesOnlyLiveRecords(t *testing.T) {
	st := handover.NewStore(t.TempDir())
	snap := snapshotAt(1)
	old := snap.Entries[0]
	old.OutSeq--
	replacement := snap.Entries[1]
	replacement.ChildPID++
	fresh := old
	fresh.Conv = "new"
	merged, err := st.MergeRecords(snap, []sessionhost.Hosted{old, replacement, fresh}, nil)
	if err != nil || len(merged.Entries) != 4 || merged.Entries[0].OutSeq != old.OutSeq+1 || merged.Entries[1].ChildPID != replacement.ChildPID || merged.Entries[3].Conv != fresh.Conv {
		t.Fatalf("merged %+v %v", merged, err)
	}
}
