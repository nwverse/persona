package node

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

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
	for i := 1; i <= 61; i++ {
		now := base.Add(time.Duration(i) * time.Hour)
		row.UpdatedAt = now.Add(-20 * time.Minute)
		if _, ready := agyIdleReadyNow(n, owner, row, now); ready {
			t.Fatalf("compact during reset cooling at %s", now)
		}
	}
	// Another session sharing the launcher must wait too.
	other := row
	other.SessionID = "agy-22222222-2222-2222-2222-222222222222"
	if !n.agyIdleQuotaCooling(owner, other, base.Add(61*time.Hour)) {
		t.Fatal("shared launcher quota not cooled")
	}
	if n.agyIdleQuotaCooling(owner, other, base.Add(62*time.Hour)) {
		t.Fatal("cooldown outlived reset")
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
	n.recordAgyIdleQuotaFailure(owner, row, "429 Resets in 1h.", base.Add(-time.Hour))
	if !n.reserveAgyRecoveryCompact(owner, row, base) {
		t.Fatal("first recovery request blocked")
	}
	other := row
	other.SessionID = "agy-22222222-2222-2222-2222-222222222222"
	n.state.put(other.SessionID, sessionState{Launcher: "agy"})
	if n.reserveAgyRecoveryCompact(owner, other, base.Add(time.Minute)) {
		t.Fatal("recovery burst")
	}
	if !n.reserveAgyRecoveryCompact(owner, other, base.Add(10*time.Minute)) {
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
	if !n.reserveAgyRecoveryCompact(owner, row, base.Add(time.Hour)) {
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
	if r := n.agyIdleRetry(row.SessionID); r == nil || !r.Until.Equal(now.Add(48*time.Hour)) {
		t.Fatalf("structured limit lost reset: %+v", r)
	}
}
