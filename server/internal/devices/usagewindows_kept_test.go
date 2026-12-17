package devices

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// keptSource is one online machine whose answer says used% of a weekly window; a closed gate makes it answer at once,
// an open one makes it wait until the gate is closed.
type keptSource struct {
	asked atomic.Int32
	used  atomic.Int64
	gate  atomic.Pointer[chan struct{}]
	now   time.Time
}

func (k *keptSource) source() usageSource {
	return usageSource{id: "m1", online: true, ask: func(ctx context.Context) (proto.UsageSnapshot, error) {
		k.asked.Add(1)
		if g := k.gate.Load(); g != nil {
			select {
			case <-*g:
			case <-ctx.Done():
				return proto.UsageSnapshot{}, ctx.Err()
			}
		}
		win := []proto.UsageWindow{uw("7d", 10080, float64(k.used.Load()), k.now.Add(time.Hour))}
		return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageNodeAccount{{UsageAccount: proto.UsageAccount{Provider: "codex", Name: "Codex", SampledAt: k.now, Windows: win}}}}, nil
	}}
}

func usedOf(t *testing.T, got []proto.UsageAccount) float64 {
	t.Helper()
	if len(got) != 1 || len(got[0].Windows) != 1 {
		t.Fatalf("want one account with one window: %+v", got)
	}
	return got[0].Windows[0].UsedPercent
}

// mergedAt waits until the hub's merged answer is the one built at at (a background poll landed).
func mergedAt(t *testing.T, u *usageWindowsHub, at time.Time) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		u.mu.Lock()
		done := u.at.Equal(at) && u.loading == nil
		u.mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no merged answer built at %v", at)
		}
		time.Sleep(time.Millisecond) // sleep-ok: the background poll signals nothing when it lands; wait for its merged answer
	}
}

// The apps poll every minute and the merged answer stands for usageHubFresh (30 s), so nearly every poll found it
// expired and waited for the machines. Within usageHubKept the route's read answers with it at once, polls in the
// background (once, however many read meanwhile), and the next read has the new numbers.
func TestUsageReadAnswersAKeptAnswerAtOnceAndRefreshesIt(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	k := &keptSource{now: now}
	k.used.Store(12)
	src := []usageSource{k.source()}
	var u usageWindowsHub
	if got := u.read(context.Background(), src, now); usedOf(t, got) != 12 || k.asked.Load() != 1 {
		t.Fatalf("first read: %+v asked %d", got, k.asked.Load())
	}

	gate := make(chan struct{})
	k.gate.Store(&gate)
	k.used.Store(34)
	later := now.Add(usageHubFresh + time.Second)
	for i := range 3 {
		answered := make(chan []proto.UsageAccount, 1)
		go func() { answered <- u.read(context.Background(), src, later) }()
		select {
		case got := <-answered:
			if usedOf(t, got) != 12 {
				t.Fatalf("read %d: want the kept answer, got %+v", i, got)
			}
		case <-time.After(3 * time.Second):
			close(gate)
			t.Fatalf("read %d waited for the machines", i)
		}
	}
	close(gate)
	mergedAt(t, &u, later)
	if n := k.asked.Load(); n != 2 {
		t.Errorf("reads of a kept answer asked the machine %d times in all, want 2 (one refresh)", n)
	}
	if got := u.read(context.Background(), src, later.Add(time.Second)); usedOf(t, got) != 34 {
		t.Errorf("the read after the refresh: %+v", got)
	}
	if n := k.asked.Load(); n != 2 {
		t.Errorf("a fresh answer asked again: %d", n)
	}
}

// An answer as old as usageHubKept, or one invalidated (a gateway answered, the sources were edited), still returns
// cached machine data immediately (re-merged at now so expired windows drop) and refreshes machines in the background.
func TestUsageReadReMergesCachedDataAndRefreshesWhenTooOldOrInvalidated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().Truncate(time.Second)
		k := &keptSource{now: now}
		k.used.Store(12)
		src := []usageSource{k.source()}
		var u usageWindowsHub
		if got := u.read(context.Background(), src, now); usedOf(t, got) != 12 || k.asked.Load() != 1 {
			t.Fatalf("first read: %+v asked %d", got, k.asked.Load())
		}

		// Past usageHubKept (still before window reset): returns cached 12 immediately and refreshes in the background.
		gate := make(chan struct{})
		k.gate.Store(&gate)
		k.used.Store(34)
		old := now.Add(usageHubKept)
		if got := u.read(context.Background(), src, old); usedOf(t, got) != 12 {
			close(gate)
			t.Fatalf("past usageHubKept: want cached 12, got %+v", got)
		}
		close(gate)
		synctest.Wait()
		if k.asked.Load() != 2 {
			t.Fatalf("past usageHubKept: asked %d, want 2", k.asked.Load())
		}
		if got := u.read(context.Background(), src, old.Add(time.Second)); usedOf(t, got) != 34 {
			t.Fatalf("after background refresh: want 34, got %+v", got)
		}

		// Past the window's reset time: in-memory re-merge drops the expired window instead of serving stale expired data.
		gate2 := make(chan struct{})
		k.gate.Store(&gate2)
		expired := now.Add(2 * time.Hour)
		if got := u.read(context.Background(), src, expired); len(got) != 0 {
			close(gate2)
			t.Fatalf("expired window should be dropped on re-merge, got %+v", got)
		}
		close(gate2)
		synctest.Wait()

		// After invalidate(): returns cached answer immediately and triggers one background refresh.
		u.invalidate()
		gate3 := make(chan struct{})
		k.gate.Store(&gate3)
		k.now = expired
		k.used.Store(56)
		_ = u.read(context.Background(), src, expired.Add(time.Second))
		close(gate3)
		synctest.Wait()
		if got := u.read(context.Background(), src, expired.Add(2*time.Second)); usedOf(t, got) != 56 {
			t.Fatalf("after invalidated refresh: want 56, got %+v", got)
		}
	})
}

// The route reads through read, not poll: a kept answer comes back from GET /api/v1/usage/windows while the
// machines are asked behind it.
func TestUsageWindowsRouteAnswersAKeptAnswer(t *testing.T) {
	h := newTestDevices(t)
	at := time.Now().Add(-usageHubFresh - 5*time.Second)
	h.usageWin.mu.Lock()
	h.usageWin.merged = []proto.UsageAccount{{ID: "kept", Provider: "claude", Name: "Kept seat"}}
	h.usageWin.at = at
	h.usageWin.mu.Unlock()
	mux := h.Handler(http.NotFoundHandler())
	get := func() string {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/usage/windows", nil))
		return w.Body.String()
	}
	if body := get(); !strings.Contains(body, `"name":"Kept seat"`) {
		t.Fatalf("the kept answer was not handed out: %s", body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.usageWin.mu.Lock()
		done := h.usageWin.at.After(at) && h.usageWin.loading == nil
		h.usageWin.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no refresh behind the kept answer")
		}
		time.Sleep(time.Millisecond) // sleep-ok: the refresh behind the kept answer signals nothing when it lands; wait for its result
	}
	if body := get(); strings.Contains(body, "Kept seat") {
		t.Errorf("the refreshed answer (no machines, no gateways) still has the kept seat: %s", body)
	}
}

// Regression: gateway and balance polls call invalidate() every 5 minutes. An unresponsive online machine must not make
// GET /api/v1/usage/windows wait usageHubAsk (8s) synchronously; read returns cached machine data merged with the updated
// gateway/balance data at once and refreshes machines in the background.
func TestUsageReadDoesNotWaitForUnresponsiveMachineAfterInvalidate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().Truncate(time.Second)
		k := &keptSource{now: now}
		k.used.Store(12)
		src := []usageSource{k.source()}

		var gwUsed atomic.Int64
		gwUsed.Store(40)
		u := usageWindowsHub{
			gateways: func(at time.Time) []proto.UsageAccount {
				return []proto.UsageAccount{{
					Provider:  "claude",
					Name:      "Relay seat",
					Sources:   []string{"Relay"},
					SampledAt: at,
					Windows:   []proto.UsageWindow{uw("5h", 300, float64(gwUsed.Load()), at.Add(time.Hour))},
				}}
			},
		}

		first := u.read(context.Background(), src, now)
		if len(first) != 2 {
			t.Fatalf("first read: want 2 accounts (machine + gateway), got %+v", first)
		}

		// Machine stops responding; gateway updates and invalidates the merged cache.
		gate := make(chan struct{})
		k.gate.Store(&gate)
		k.used.Store(34)
		gwUsed.Store(75)
		u.invalidate()

		t1 := now.Add(time.Minute)
		start := time.Now()
		got := u.read(context.Background(), src, t1)
		elapsed := time.Since(start)
		if elapsed >= time.Second {
			close(gate)
			t.Fatalf("read after invalidate waited %v for unresponsive machine (want immediate cached return)", elapsed)
		}

		var gotMachine, gotGW float64
		for _, a := range got {
			if a.Local {
				gotMachine = a.Windows[0].UsedPercent
			} else if len(a.Sources) > 0 {
				gotGW = a.Windows[0].UsedPercent
			}
		}
		if gotMachine != 12 || gotGW != 75 {
			close(gate)
			t.Fatalf("read after invalidate: want cached machine=12 and fresh gateway=75, got machine=%v gw=%v (%+v)", gotMachine, gotGW, got)
		}

		// A concurrent read while the background refresh is still blocked must also return immediately without a second ask.
		start2 := time.Now()
		_ = u.read(context.Background(), src, t1.Add(time.Second))
		if d := time.Since(start2); d >= time.Second {
			close(gate)
			t.Fatalf("second read while background refresh blocked waited %v", d)
		}

		synctest.Wait()
		if n := k.asked.Load(); n != 2 {
			close(gate)
			t.Fatalf("asked machine %d times, want 2 (initial + one background refresh)", n)
		}

		close(gate)
		synctest.Wait()

		refreshed := u.read(context.Background(), src, t1.Add(2*time.Second))
		gotMachine = 0
		for _, a := range refreshed {
			if a.Local {
				gotMachine = a.Windows[0].UsedPercent
			}
		}
		if gotMachine != 34 {
			t.Fatalf("read after background refresh landed: want machine=34, got %v (%+v)", gotMachine, refreshed)
		}
	})
}

// Regression: once a cached answer is older than usageHubKept (3m), an unresponsive machine must still not block
// usageWindowsHub.read synchronously for usageHubAsk (8s); read re-merges the cached data at now and refreshes behind.
func TestUsageReadDoesNotWaitForUnresponsiveMachinePastKeptAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().Truncate(time.Second)
		k := &keptSource{now: now}
		k.used.Store(12)
		src := []usageSource{k.source()}
		var u usageWindowsHub
		if got := u.read(context.Background(), src, now); usedOf(t, got) != 12 {
			t.Fatalf("first read: %+v", got)
		}

		gate := make(chan struct{})
		k.gate.Store(&gate)
		k.used.Store(34)

		old := now.Add(usageHubKept + time.Minute)
		start := time.Now()
		got := u.read(context.Background(), src, old)
		elapsed := time.Since(start)
		if elapsed >= time.Second {
			close(gate)
			t.Fatalf("read past usageHubKept waited %v for unresponsive machine (want immediate cached return)", elapsed)
		}
		if usedOf(t, got) != 12 {
			close(gate)
			t.Fatalf("read past usageHubKept: want cached 12, got %+v", got)
		}

		close(gate)
		synctest.Wait()

		if n := k.asked.Load(); n != 2 {
			t.Fatalf("asked machine %d times, want 2", n)
		}
		if got := u.read(context.Background(), src, old.Add(time.Second)); usedOf(t, got) != 34 {
			t.Fatalf("read after background refresh landed: want 34, got %+v", got)
		}
	})
}

// Regression: even on a cold start (no cached answer yet), one unresponsive machine must not stall read for the full
// usageHubAsk (8s); read returns responsive machines within a short wait while the slow machine finishes in the background.
func TestUsageReadColdStartDoesNotWaitFullAskOnUnresponsiveMachine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().Truncate(time.Second)
		fast := usageSource{id: "fast", online: true, ask: func(context.Context) (proto.UsageSnapshot, error) {
			win := []proto.UsageWindow{uw("7d", 10080, 25, now.Add(time.Hour))}
			return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageNodeAccount{{UsageAccount: proto.UsageAccount{
				Provider: "codex", Name: "Codex", SampledAt: now, Windows: win,
			}}}}, nil
		}}
		release := make(chan struct{})
		var hungAsked atomic.Int32
		hung := usageSource{id: "hung", online: true, ask: func(ctx context.Context) (proto.UsageSnapshot, error) {
			hungAsked.Add(1)
			select {
			case <-release:
				return proto.UsageSnapshot{}, context.DeadlineExceeded
			case <-ctx.Done():
				return proto.UsageSnapshot{}, ctx.Err()
			}
		}}
		src := []usageSource{fast, hung}
		var u usageWindowsHub

		start := time.Now()
		got := u.read(context.Background(), src, now)
		elapsed := time.Since(start)
		if elapsed >= usageHubAsk {
			close(release)
			t.Fatalf("cold read waited %v (>= usageHubAsk %v) for unresponsive machine", elapsed, usageHubAsk)
		}
		if usedOf(t, got) != 25 {
			close(release)
			t.Fatalf("cold read did not return responsive machine's data: %+v", got)
		}

		// Subsequent read while the hung machine is still timing out in the background returns immediately.
		start2 := time.Now()
		got2 := u.read(context.Background(), src, now.Add(2*time.Second))
		if d := time.Since(start2); d >= time.Second {
			close(release)
			t.Fatalf("follow-up read during in-flight cold refresh waited %v", d)
		}
		if usedOf(t, got2) != 25 {
			close(release)
			t.Fatalf("follow-up read: %+v", got2)
		}

		close(release)
		synctest.Wait()
		if n := hungAsked.Load(); n != 1 {
			t.Fatalf("hung machine asked %d times, want 1", n)
		}
	})
}
