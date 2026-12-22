//go:build !node_shard || node_usage

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCollectCursorCLIUsageDebounceBackoffAndManual(t *testing.T) {
	n, _ := testNode(t)
	n.home = t.TempDir()
	if err := os.MkdirAll(filepath.Join(n.home, ".cursor"), 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	origBin := cursorUsageFindBin
	origAbout := cursorUsageAboutRun
	origPTY := cursorUsagePTYRun
	origNow := cursorUsageNow
	t.Cleanup(func() {
		cursorUsageFindBin = origBin
		cursorUsageAboutRun = origAbout
		cursorUsagePTYRun = origPTY
		cursorUsageNow = origNow
	})

	cursorUsageNow = func() time.Time { return now }
	cursorUsageFindBin = func() string { return "/usr/local/bin/cursor-agent" }

	aboutCalls := 0
	ptyCalls := 0
	var ptyErr error
	panelOut := []byte(`
 Usage • Ultra                                      Resets Jan 11
 Category        Current             Usage
 Included        41% used            ████████░░░░░░░░
   Auto          33% used            ██████░░░░░░░░░░
   API           100% used           ████████████████
 On-Demand       Disabled            ————————————————
 Esc to close
`)
	cursorUsageAboutRun = func(_ context.Context, _ string) ([]byte, error) {
		aboutCalls++
		return []byte(`{"cliVersion":"2026.11.17","subscriptionTier":"Ultra","userEmail":"me@example.com"}`), nil
	}
	cursorUsagePTYRun = func(_ context.Context, _ string) ([]byte, error) {
		ptyCalls++
		if ptyErr != nil {
			return nil, ptyErr
		}
		return panelOut, nil
	}

	// 1. First poll runs once and populates Cursor Ultra + opaque SHA-256 AccountKey.
	found := map[string]proto.UsageNodeAccount{}
	probe, ran := n.collectCursorCLIUsage(context.Background(), cursorUsageProbe{}, false, found, false)
	if !ran || !probe.hasWindows || aboutCalls != 1 || ptyCalls != 1 {
		t.Fatalf("first poll: ran=%v probe=%+v about=%d pty=%d", ran, probe, aboutCalls, ptyCalls)
	}
	wantKey := usagequota.CursorAccountKey("me@example.com")
	wantSource := usagequota.CursorUsagePrefix + wantKey[:16]
	acct, ok := found[wantSource]
	if !ok {
		t.Fatalf("missing source %q in %+v", wantSource, found)
	}
	if acct.Provider != "cursor" || acct.Name != "Cursor Ultra" || acct.Plan != "Ultra" || acct.AccountLabel != "me@example.com" || acct.AccountKey != wantKey {
		t.Fatalf("unexpected cursor account: %+v", acct)
	}
	if len(acct.Windows) != 3 {
		t.Fatalf("expected 3 windows, got %+v", acct.Windows)
	}

	// 2. Idle machine after 10 minutes must NOT re-probe.
	now = now.Add(10 * time.Minute)
	found2 := map[string]proto.UsageNodeAccount{}
	probe2, ran := n.collectCursorCLIUsage(context.Background(), probe, true, found2, false)
	if ran || ptyCalls != 1 {
		t.Fatalf("idle machine should not re-probe: ran=%v pty=%d", ran, ptyCalls)
	}
	_ = probe2

	// 3. Touch ~/.cursor/chats after prev.at -> active machine re-probes after 5m.
	chatsDir := filepath.Join(n.home, ".cursor", "chats")
	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	chatFile := filepath.Join(chatsDir, "session-1")
	if err := os.WriteFile(chatFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	activeTime := now.Add(-1 * time.Minute)
	_ = os.Chtimes(chatFile, activeTime, activeTime)
	_ = os.Chtimes(chatsDir, activeTime, activeTime)

	found3 := map[string]proto.UsageNodeAccount{}
	probe3, ran := n.collectCursorCLIUsage(context.Background(), probe, true, found3, false)
	if !ran || ptyCalls != 2 || !probe3.hasWindows {
		t.Fatalf("active machine should re-probe: ran=%v pty=%d probe=%+v", ran, ptyCalls, probe3)
	}

	// 4. Failed probe backs off for 30 minutes even when active.
	now = now.Add(6 * time.Minute)
	activeTime = now.Add(-30 * time.Second)
	_ = os.Chtimes(chatsDir, activeTime, activeTime)
	ptyErr = errors.New("pty timeout")
	found4 := map[string]proto.UsageNodeAccount{}
	probe4, ran := n.collectCursorCLIUsage(context.Background(), probe3, true, found4, false)
	if !ran || probe4.hasWindows || ptyCalls != 3 || len(found4) != 0 {
		t.Fatalf("failed probe: ran=%v probe=%+v pty=%d found=%+v", ran, probe4, ptyCalls, found4)
	}

	// 20 minutes later while still active -> suppressed by 30m backoff.
	now = now.Add(20 * time.Minute)
	activeTime = now.Add(-30 * time.Second)
	_ = os.Chtimes(chatsDir, activeTime, activeTime)
	if _, ran := n.collectCursorCLIUsage(context.Background(), probe4, true, map[string]proto.UsageNodeAccount{}, false); ran {
		t.Fatal("failed probe should back off for 30m even while active")
	}

	// 5. Manual refresh bypasses 30m backoff immediately.
	ptyErr = nil
	found5 := map[string]proto.UsageNodeAccount{}
	probe5, ran := n.collectCursorCLIUsage(context.Background(), probe4, true, found5, true)
	if !ran || !probe5.hasWindows || ptyCalls != 4 || len(found5) != 1 {
		t.Fatalf("manual refresh should bypass backoff: ran=%v probe=%+v pty=%d", ran, probe5, ptyCalls)
	}

	// 6. Disabling usage windows clears cursorProbe state.
	n.usageWin.mu.Lock()
	n.usageWin.cursorProbe = probe5
	n.usageWin.cursorProbeSeen = true
	n.usageWin.mu.Unlock()
	n.setUsageWindows(false)
	n.usageWin.mu.Lock()
	cleared := !n.usageWin.cursorProbeSeen && n.usageWin.cursorProbe.at.IsZero()
	n.usageWin.mu.Unlock()
	if !cleared {
		t.Fatal("expected setUsageWindows(false) to clear cursor probe state")
	}
}
