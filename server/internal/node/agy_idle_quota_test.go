package node

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyQuotaResetForms(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for text, delay := range map[string]time.Duration{"Resets in 62h.": 62 * time.Hour, "Resets in 1h30m": 90 * time.Minute, "Resets in 30m10s": 30*time.Minute + 10*time.Second, "Resets in 1.5h": 90 * time.Minute} {
		if got := agyQuotaReset(text, now); !got.Equal(now.Add(delay)) {
			t.Fatalf("%s: %v", text, got)
		}
	}
}

func TestAgyQuotaCoolingSurvivesMetadataRefreshAndRestart(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	sameAgyIdleThresholds(n)
	id := runtimeCompactTestID
	row := proto.Session{SessionID: id, Launcher: "agy", Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusDone, ContextTokens: 350000, UpdatedAt: base.Add(-time.Hour)}
	n.state.put(id, sessionState{Launcher: "agy", Cwd: row.Cwd})
	pushAgyRow(t, n, host, row)
	owner := n.runtimes.ownerOf(id)
	n.recordAgyIdleQuotaFailure(owner, row, "HTTP 429 ResourceExhausted: Resets in 62h.", base)
	attempt := n.markAgyIdleAttempt(owner, id, base, false)
	n.recordAgyIdleFailure(owner, id, base, attempt)
	if retry := n.agyIdleRetry(id); retry == nil || retry.Failures != 1 || !retry.LastAttempt.Equal(base) {
		t.Fatalf("failure retry state not persisted: %+v", retry)
	}
	// Rebuild the in-memory tracker from the JSON that state.load returns after restart.
	raw, err := json.Marshal(n.state.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	restored := map[string]sessionState{}
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	n.state = newState()
	n.state.merge(restored)
	n.agyIdleSessions = nil
	for i := 1; i < 15; i++ {
		now := base.Add(time.Duration(i) * time.Minute)
		row.UpdatedAt = now.Add(-20 * time.Minute)
		if _, ready := agyIdleReadyNow(n, owner, row, now); ready {
			t.Fatalf("compact during reset cooling at %s", now)
		}
	}
	// Another session sharing the launcher must wait too.
	other := row
	other.SessionID = "agy-22222222-2222-2222-2222-222222222222"
	if !n.agyIdleQuotaCooling(owner, other, base.Add(14*time.Minute)) {
		t.Fatal("shared launcher quota not cooled")
	}
	if n.agyIdleQuotaCooling(owner, other, base.Add(15*time.Minute)) {
		t.Fatal("provider reset incorrectly extended cooldown")
	}
}

func TestAgyQuotaRecoveryStaggersAndCapsAcrossSessionsAndRestart(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{SessionID: runtimeCompactTestID, Launcher: "agy"}
	n.state.put(row.SessionID, sessionState{Launcher: "agy"})
	owner := n.runtimes.ownerOf(row.SessionID)
	if owner == nil { // fixture owns the default session after its first row
		row.Status = proto.StatusDone
		pushAgyRow(t, n, host, row)
		owner = n.runtimes.ownerOf(row.SessionID)
	}
	n.recordAgyIdleQuotaFailure(owner, row, "429 Resets in 62h.", base.Add(-15*time.Minute))
	if !n.reserveAgyRecoveryCompact(owner, row, base) {
		t.Fatal("first recovery request blocked")
	}
	n.finishAgyRecoveryCompact(owner, row, "", base.Add(time.Second))
	other := row
	other.SessionID = "agy-22222222-2222-2222-2222-222222222222"
	n.state.put(other.SessionID, sessionState{Launcher: "agy"})
	if n.reserveAgyRecoveryCompact(owner, other, base.Add(time.Minute)) {
		t.Fatal("recovery burst")
	}
	if !n.reserveAgyRecoveryCompact(owner, other, base.Add(10*time.Minute+time.Second)) {
		t.Fatal("staggered request blocked")
	}
	if n.reserveAgyRecoveryCompact(owner, row, base.Add(20*time.Minute)) {
		t.Fatal("hourly cap exceeded")
	}
	raw, _ := json.Marshal(n.state.Sessions)
	restored := map[string]sessionState{}
	json.Unmarshal(raw, &restored)
	n.state = newState()
	n.state.merge(restored)
	if n.reserveAgyRecoveryCompact(owner, row, base.Add(30*time.Minute)) {
		t.Fatal("restart lost hourly cap")
	}
	if !n.reserveAgyRecoveryCompact(owner, row, base.Add(time.Hour+time.Second)) {
		t.Fatal("rolling hour did not release capacity")
	}
}

func TestAgyQuotaDormantSessionWaitsForRealUse(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	sameAgyIdleThresholds(n)
	setAgyIdleClock(n, base)
	row := proto.Session{SessionID: runtimeCompactTestID, Launcher: "agy", Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusDone, ContextTokens: 350000, UpdatedAt: base.Add(-48 * time.Hour)}
	n.state.put(row.SessionID, sessionState{Launcher: "agy", Cwd: row.Cwd})
	pushAgyRow(t, n, host, row)
	waitFor(t, "dormant idle observation", func() bool {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		st := n.agyIdleSessions[row.SessionID]
		return st != nil && st.lastTokens == int(row.ContextTokens) && st.lastRowTime.Equal(row.UpdatedAt)
	})
	n.agyIdleMu.Lock()
	n.agyIdleSessions = nil
	n.agyIdleMu.Unlock()
	n.sweepAgyIdleCompactions(t.Context(), base)
	if len(host.got("session.send")) != 0 {
		t.Fatal("dormant session compacted proactively")
	}
	owner := n.runtimes.ownerOf(row.SessionID)
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), row.SessionID, false)
	if n.agyIdleReady(owner, row, limits, base, false).threshold == 0 {
		t.Fatal("real use cannot compact dormant context")
	}
}

func TestAgyQuotaStructuredStartError(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{SessionID: runtimeCompactTestID, Launcher: "agy", Status: proto.StatusDone}
	n.state.put(row.SessionID, sessionState{Launcher: "agy"})
	pushAgyRow(t, n, host, row)
	h := n.runtimes.ownerOf(row.SessionID)
	n.recordAgyIdleStartFailure(h, row, &rpc.Error{Code: "usage_limit", Message: "Unavailable", Data: json.RawMessage(`{"resets_at":"2026-12-03T00:00:00Z"}`)}, now)
	if r := n.agyIdleRetry(row.SessionID); r == nil || !r.Until.Equal(now.Add(48*time.Hour)) || !r.CooldownUntil.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("structured limit lost reset: %+v", r)
	}
}

func TestAgyQuotaManualResetRecoversAtNextSingleProbe(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 200000, AssistantIdleMinutes: 30, AssistantContextTokens: 200000})
	clock := setAgyIdleClock(n, base)
	ids := []string{runtimeCompactTestID, "agy-22222222-2222-2222-2222-222222222222"}
	rows := make([]proto.Session, 0, 2)
	for _, id := range ids {
		cwd := filepath.Join(n.home, "proj", id)
		n.state.put(id, sessionState{Launcher: "agy", Cwd: cwd})
		rows = append(rows, proto.Session{SessionID: id, Launcher: "agy", Cwd: cwd, Status: proto.StatusDone, ContextTokens: 350000, UpdatedAt: base.Add(-time.Hour)})
	}
	pushAgyRow(t, n, host, rows...)
	waitFor(t, "both initial idle observations", func() bool {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		for _, row := range rows {
			st := n.agyIdleSessions[row.SessionID]
			if st == nil || !st.lastRowTime.Equal(row.UpdatedAt) {
				return false
			}
		}
		return true
	})
	n.agyIdleMu.Lock()
	n.agyIdleSessions = nil
	n.agyIdleMu.Unlock()
	var manuallyReset atomic.Bool
	host.mu.Lock()
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" && !manuallyReset.Load() {
			return nil, &rpc.Error{Code: "usage_limit", Message: "HTTP 429: Individual quota reached. Resets in 62h."}
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()
	owner := n.runtimes.ownerOf(ids[0])
	run := func(id string, at time.Time) {
		t.Helper()
		clock.set(at)
		if !n.tryAcquireAgyIdleSlot() {
			t.Fatal("no idle slot")
		}
		n.runAgyIdleCompaction(t.Context(), owner, id)
	}
	run(ids[0], base)
	if got := len(host.got("session.send")); got != 1 {
		t.Fatalf("first quota attempt=%d", got)
	}
	// Failed automatic compaction advances row metadata; this must not postpone the 15-minute probe
	// behind the ordinary 30-minute idle threshold.
	for i := range rows {
		rows[i].UpdatedAt = base
		rows[i].Rev = 2
	}
	pushAgyRow(t, n, host, rows...)
	waitFor(t, "failure metadata observed", func() bool {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		for _, row := range rows {
			st := n.agyIdleSessions[row.SessionID]
			if st == nil || !st.lastRowTime.Equal(base) {
				return false
			}
		}
		return true
	})
	for minute := 1; minute < 15; minute++ {
		run(ids[1], base.Add(time.Duration(minute)*time.Minute))
	}
	if got := len(host.got("session.send")); got != 1 {
		t.Fatalf("retried while cooling: %d", got)
	}
	manuallyReset.Store(true) // Provider now accepts work, but its old 62-hour reset hint remains.
	run(ids[1], base.Add(15*time.Minute))
	if got := len(host.got("session.send")); got != 2 {
		t.Fatalf("manual reset not discovered within cooldown: %d", got)
	}
	run(ids[0], base.Add(15*time.Minute))
	if got := len(host.got("session.send")); got != 2 {
		t.Fatalf("more than one probe in flight: %d", got)
	}
	if err := host.peer.Notify("session.compaction.settled", map[string]any{"session_id": ids[1]}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "successful probe unlocks staggered recovery", func() bool { return !n.agyQuotaWindow(agyIdleQuotaScope(owner, rows[1])).pending() })
	run(ids[0], base.Add(24*time.Minute))
	if len(host.got("session.send")) != 2 {
		t.Fatal("remaining sessions resumed without staggering")
	}
	run(ids[0], base.Add(30*time.Minute))
	if len(host.got("session.send")) != 3 {
		t.Fatal("remaining session did not resume after successful probe")
	}
}

func TestAgyQuotaFailedProbesBackOffToTwoHours(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{SessionID: runtimeCompactTestID, Launcher: "agy", Status: proto.StatusDone}
	n.state.put(row.SessionID, sessionState{Launcher: "agy"})
	pushAgyRow(t, n, host, row)
	h := n.runtimes.ownerOf(row.SessionID)
	for i, delay := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 2 * time.Hour} {
		n.recordAgyIdleQuotaFailure(h, row, "429 Resets in 1s.", base)
		retry := n.agyIdleRetry(row.SessionID)
		if retry.QuotaFailures != i+1 || !retry.CooldownUntil.Equal(base.Add(delay)) {
			t.Fatalf("failure %d: %+v", i+1, retry)
		}
		if n.reserveAgyRecoveryCompact(h, row, base.Add(delay-time.Second)) {
			t.Fatal("probe before cooldown")
		}
		if !n.reserveAgyRecoveryCompact(h, row, base.Add(delay)) {
			t.Fatal("no probe at cooldown expiry")
		}
		if n.reserveAgyRecoveryCompact(h, row, base.Add(delay)) {
			t.Fatal("second probe admitted")
		}
		base = base.Add(delay)
	}
}

func TestAgyQuotaLegacyResetIsAdvisoryAndProbeLeaseSurvivesRestart(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{SessionID: runtimeCompactTestID, Launcher: "agy", Status: proto.StatusDone}
	n.state.put(row.SessionID, sessionState{Launcher: "agy"})
	pushAgyRow(t, n, host, row)
	h := n.runtimes.ownerOf(row.SessionID)
	n.state.update(row.SessionID, func(st *sessionState) bool {
		st.AgyIdleRetry = &agyIdleRetryState{Scope: agyIdleQuotaScope(h, row), Until: base.Add(62 * time.Hour), LastAttempt: base.Add(-15 * time.Minute), Failures: 8}
		return true
	})
	if n.agyIdleQuotaCooling(h, row, base) {
		t.Fatal("legacy provider reset still blocks manual recovery")
	}
	if !n.reserveAgyRecoveryCompact(h, row, base) {
		t.Fatal("legacy reset prevented single probe")
	}
	raw, err := json.Marshal(n.state.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	restored := map[string]sessionState{}
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	n.state = newState()
	n.state.merge(restored)
	if n.reserveAgyRecoveryCompact(h, row, base.Add(time.Minute)) {
		t.Fatal("restart admitted another probe")
	}
}

func TestAgyQuotaConcurrentExpiryOnlyOneProbe(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{SessionID: runtimeCompactTestID, Launcher: "agy", Status: proto.StatusDone}
	n.state.put(row.SessionID, sessionState{Launcher: "agy"})
	pushAgyRow(t, n, host, row)
	h := n.runtimes.ownerOf(row.SessionID)
	n.recordAgyIdleQuotaFailure(h, row, "429 Resets in 62h.", base)
	var admitted atomic.Int32
	var workers sync.WaitGroup
	for range 20 {
		workers.Go(func() {
			if n.reserveAgyRecoveryCompact(h, row, base.Add(15*time.Minute)) {
				admitted.Add(1)
			}
		})
	}
	workers.Wait()
	if got := admitted.Load(); got != 1 {
		t.Fatalf("concurrent probes admitted=%d", got)
	}
}

// A persisted successful compaction must remain latched after main's watermark and quota retries are combined.
func TestAgyQuotaOldFailureDoesNotOverrideSuccessfulCompactionAfterRestart(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	sameAgyIdleThresholds(n)
	setAgyIdleClock(n, base.Add(time.Hour))
	row := proto.Session{SessionID: runtimeCompactTestID, Launcher: "agy", Cwd: filepath.Join(n.home, "project"), Status: proto.StatusDone, ContextTokens: 350000, UpdatedAt: base}
	n.state.put(row.SessionID, sessionState{Launcher: "agy", Cwd: row.Cwd,
		AgyIdleRetry:     &agyIdleRetryState{LastAttempt: base.Add(-time.Minute), Failures: 1},
		AgyIdleCompacted: &agyIdleCompactedState{RowUpdatedAt: base},
	})
	pushAgyRow(t, n, host, row)
	waitFor(t, "initial compaction watermark observation", func() bool {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		st := n.agyIdleSessions[row.SessionID]
		return st != nil && st.lastTokens == int(row.ContextTokens) && st.lastRowTime.Equal(base)
	})
	n.agyIdleMu.Lock()
	n.agyIdleSessions = nil
	n.agyIdleMu.Unlock()
	owner := n.runtimes.ownerOf(row.SessionID)
	if _, ready := agyIdleReadyNow(n, owner, row, base.Add(time.Hour)); ready {
		t.Fatal("old retry record bypassed persisted successful compaction after restart")
	}
	row.Status = proto.StatusWorking
	row.UpdatedAt = base.Add(time.Hour)
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), row.SessionID, false)
	n.updateAgyIdleState(owner, row, false, limits, base.Add(time.Hour))
	if st, _ := n.state.get(row.SessionID); st.AgyIdleCompacted != nil {
		t.Fatal("real activity did not clear successful compaction watermark")
	}
	row.Status = proto.StatusDone
	if _, ready := agyIdleReadyNow(n, owner, row, base.Add(time.Hour+10*time.Minute)); !ready {
		t.Fatal("real activity could not compact again after the normal idle period")
	}
}
