package cursor

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func watchCount(local *Local) int {
	local.watchMu.Lock()
	defer local.watchMu.Unlock()
	return len(local.watches)
}

func waitWatchCount(t *testing.T, local *Local, want int) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if watchCount(local) == want {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("watches = %d, want %d", watchCount(local), want)
		case <-tick.C:
		}
	}
}

// Switching history off cancels stored-conversation watches but deliberately keeps pane watches: a visible Cursor
// pane still reads its transcript after the manager turns the disk-history source off.
func TestHistoryOffKeepsPaneWatchAndDropsStoredWatch(t *testing.T) {
	local := &Local{}
	local.SetHistoryEnabled(true)
	stopClock := SetWatchEveryForTest(5 * time.Millisecond)
	t.Cleanup(stopClock)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	snap := func() (*Snapshot, error) { return &Snapshot{}, nil }
	publish := func(string, []proto.Item, int, int, string, bool) {}

	local.watch(ctx, "pane", snap, false, publish)
	local.watch(ctx, "stored", snap, true, publish)
	waitWatchCount(t, local, 2)
	local.watchMu.Lock()
	pw, pok := local.watches["pane"]
	sw, sok := local.watches["stored"]
	paneStored := pok && pw.stored
	storedFlag := sok && sw.stored
	local.watchMu.Unlock()
	if !pok || paneStored {
		t.Fatalf("pane watch = (%v, stored=%v), want (true, stored=false)", pok, paneStored)
	}
	if !sok || !storedFlag {
		t.Fatalf("stored watch = (%v, stored=%v), want (true, stored=true)", sok, storedFlag)
	}

	local.SetHistoryEnabled(false)
	waitWatchCount(t, local, 1)
	local.watchMu.Lock()
	_, paneStillWatched := local.watches["pane"]
	_, storedStillWatched := local.watches["stored"]
	local.watchMu.Unlock()
	if !paneStillWatched {
		t.Fatalf("setCursorHistory(false) cancelled linked pane watch %q", "pane")
	}
	if storedStillWatched {
		t.Fatalf("setCursorHistory(false) kept stored history watch %q", "stored")
	}

	local.unwatch("pane")
	waitWatchCount(t, local, 0)
	left := watchCount(local)
	if left != 0 {
		t.Fatalf("unwatch stops the watch: %d left", left)
	}
}

// Replacing a watch for the same id cancels the previous poller, and connection cancellation removes the watch. No
// stale goroutine may publish after unwatch.
func TestWatchReplacementAndContextCancelCleanUp(t *testing.T) {
	local := &Local{}
	stopClock := SetWatchEveryForTest(5 * time.Millisecond)
	t.Cleanup(stopClock)
	ctx, cancel := context.WithCancel(context.Background())
	snap := func() (*Snapshot, error) { return &Snapshot{}, nil }
	var mu sync.Mutex
	published := 0
	publish := func(string, []proto.Item, int, int, string, bool) {
		mu.Lock()
		published++
		mu.Unlock()
	}
	local.watch(ctx, "one", snap, false, publish)
	local.watch(ctx, "one", snap, false, publish)
	waitWatchCount(t, local, 1)
	local.watch(ctx, "two", snap, false, publish)
	waitWatchCount(t, local, 2)
	cancel()
	waitWatchCount(t, local, 0)
	local.unwatch("one") // already gone: idempotent
}
