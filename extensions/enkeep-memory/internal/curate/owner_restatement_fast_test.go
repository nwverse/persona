package curate

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func countOwnerReleaseFlags(e *entry.Entry) int {
	n := 0
	if e != nil {
		for _, flag := range e.Flags {
			if strings.HasPrefix(flag, "owner_release:") {
				n++
			}
		}
	}
	return n
}

func entryIDByText(st *store.State, text string) string {
	for id, e := range st.Entries {
		if e != nil && e.Text == text {
			return id
		}
	}
	return ""
}

func TestRunFastRestatementKeepsOneReleasedEntryAcrossDrain(t *testing.T) {
	c, st, model, dir, dayFile := newFastOwnerCurator(t, norm.Me, "The report should end after the result.")
	model.last = true
	ctx := context.Background()
	if n, err := c.RunFast(ctx); err != nil || n != 1 {
		t.Fatalf("initial RunFast n=%d err=%v", n, err)
	}
	if _, err := c.TryDrainLiveDelta(); err != nil {
		t.Fatalf("initial drain: %v", err)
	}
	const text = "Close the reply after delivering the result."
	clock := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return clock }
	oldID := entryIDByText(st.S, text)
	if oldID == "" {
		t.Fatal("initial entry missing")
	}
	if _, err := c.MarkWrongLiveDelta([]string{oldID}, "assistant", "synthetic wrong mark"); err != nil {
		t.Fatal(err)
	}

	appendOwnerLine := func(line string) {
		t.Helper()
		f, err := os.OpenFile(dayFile, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("- 12:05 " + norm.Me + ": " + line + "\n"); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		reloadFastOwnerFixture(t, c, dir)
	}
	lastFastEvent := func() store.LiveDeltaEvent {
		snap := c.St.LiveDelta().Snapshot()
		for i := len(snap.Events) - 1; i >= 0; i-- {
			if snap.Events[i].Kind == store.LiveDeltaFastObserve {
				return snap.Events[i]
			}
		}
		t.Fatal("no fast observe event")
		return store.LiveDeltaEvent{}
	}

	appendOwnerLine("A later direct statement after the mark should be kept.")
	clock = clock.Add(time.Minute)
	st.Lock()
	st.BeginTxn()
	st.Unlock()
	if n, err := c.RunFast(ctx); err != nil || n != 1 {
		t.Fatalf("restatement RunFast n=%d err=%v", n, err)
	}
	ev := lastFastEvent()
	newID := ev.Entry.ID
	if newID == oldID || countOwnerReleaseFlags(ev.Entry) != 1 {
		t.Fatalf("event id=%s old=%s release_flags=%d", newID, oldID, countOwnerReleaseFlags(ev.Entry))
	}
	eff, _, _ := c.EffectiveState(st.S)
	if got := eff.Entries[newID]; got == nil || !got.Live() || countOwnerReleaseFlags(got) != 1 {
		t.Fatalf("overlay restatement=%+v", got)
	}
	st.Lock()
	if err := st.CommitTxn(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if _, err := c.TryDrainLiveDelta(); err != nil {
		t.Fatalf("restatement drain: %v", err)
	}
	if got := st.S.Entries[newID]; got == nil || !got.Live() || countOwnerReleaseFlags(got) != 1 {
		t.Fatalf("drained restatement id=%s flags=%v", newID, got)
	}

	appendOwnerLine("Another direct statement lands on the same requirement.")
	clock = clock.Add(time.Minute)
	st.Lock()
	st.BeginTxn()
	st.Unlock()
	if n, err := c.RunFast(ctx); err != nil || n != 1 {
		t.Fatalf("second RunFast n=%d err=%v", n, err)
	}
	ev = lastFastEvent()
	if ev.Entry.ID != newID || countOwnerReleaseFlags(ev.Entry) != 1 {
		t.Fatalf("second event id=%s want=%s flags=%d", ev.Entry.ID, newID, countOwnerReleaseFlags(ev.Entry))
	}
	eff, _, _ = c.EffectiveState(st.S)
	if got := eff.Entries[newID]; got == nil || !got.Live() {
		t.Fatalf("second overlay missing R: %+v", got)
	}
	st.Lock()
	if err := st.CommitTxn(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if _, err := c.TryDrainLiveDelta(); err != nil {
		t.Fatalf("second drain: %v", err)
	}
	liveSameText := 0
	for id, e := range st.S.Entries {
		if e != nil && e.Text == text && e.Live() {
			liveSameText++
			if id != newID {
				t.Fatalf("unexpected second live entry %s", id)
			}
		}
	}
	if liveSameText != 1 || countOwnerReleaseFlags(st.S.Entries[newID]) != 1 {
		t.Fatalf("live same-text=%d release_flags=%d", liveSameText, countOwnerReleaseFlags(st.S.Entries[newID]))
	}
}
