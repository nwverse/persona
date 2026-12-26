package db

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHubSendPoolLimitFromEnv(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want int32
	}{
		{name: "default", env: "", want: 4},
		{name: "custom", env: "6", want: 6},
		{name: "clamped", env: "99", want: 16},
		{name: "non-positive fallback", env: "0", want: 4},
		{name: "invalid fallback", env: "bad", want: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_HUB_DB_SEND_CONNS", tc.env)
			if got := HubSendPoolLimitFromEnv(); got != tc.want {
				t.Fatalf("HubSendPoolLimitFromEnv() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestBeginClientOpAtomicAndNoOrphanOnCancel(t *testing.T) {
	d, err := Open(t.Context(), freshDatabase(t), HubSet, WithRolePool(PoolSend, 4))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Pre-canceled context must never insert an orphan pending row.
	const canceledID = "10000000-0000-0000-0000-000000000001"
	canceledCtx, cancel := context.WithCancel(Send(t.Context()))
	cancel()
	if _, _, err := d.BeginClientOp(canceledCtx, ClientOp{
		ID: canceledID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-cancel",
	}); err == nil {
		t.Fatal("BeginClientOp succeeded on canceled context")
	}
	stored, err := d.ClientOp(Send(t.Context()), canceledID)
	if err != nil {
		t.Fatalf("ClientOp after cancel: %v", err)
	}
	if stored != nil {
		t.Fatalf("canceled BeginClientOp left orphan row: %+v", stored)
	}

	// Concurrent 16-goroutine BeginClientOp race: strictly 1 claimer, every caller observes the row.
	const raceID = "10000000-0000-0000-0000-000000000002"
	const workers = 16
	start := make(chan struct{})
	var claimedCount atomic.Int32
	var errs atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			got, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
				ID: raceID, DeviceID: "dev-1", Kind: "message",
				Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-race",
			})
			if err != nil || got == nil || got.ID != raceID {
				errs.Add(1)
				return
			}
			if claimed {
				claimedCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if errs.Load() != 0 {
		t.Fatalf("concurrent BeginClientOp errors = %d, want 0", errs.Load())
	}
	if got := claimedCount.Load(); got != 1 {
		t.Fatalf("concurrent BeginClientOp claimers = %d, want 1", got)
	}
}

func TestClaimOrphanClientOpRespects15sAgingAndSentMessages(t *testing.T) {
	d, err := Open(t.Context(), freshDatabase(t), HubSet, WithRolePool(PoolSend, 4))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// 1. Fresh (<15s) pending row must NOT be stolen (protects active blue-green peer).
	const freshID = "20000000-0000-0000-0000-000000000001"
	freshOp, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: freshID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-fresh",
	})
	if err != nil || !claimed {
		t.Fatalf("BeginClientOp fresh = (%+v, %v, %v)", freshOp, claimed, err)
	}
	taken, err := d.ClaimOrphanClientOp(t.Context(), freshID, freshOp.UpdatedAt, time.Now().Add(-15*time.Second))
	if err != nil {
		t.Fatalf("ClaimOrphanClientOp fresh: %v", err)
	}
	if taken {
		t.Fatal("ClaimOrphanClientOp stole a fresh (<15s) pending op")
	}

	// 2. Aged (>15s) orphan with no sent_messages: strictly 1 of 8 concurrent claimers wins.
	const agedID = "20000000-0000-0000-0000-000000000002"
	if _, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: agedID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-aged",
	}); err != nil || !claimed {
		t.Fatalf("BeginClientOp aged: claimed=%v err=%v", claimed, err)
	}
	if _, err := d.pool.Exec(Send(t.Context()), `UPDATE client_ops SET updated_at = now() - interval '20 seconds' WHERE id = $1`, agedID); err != nil {
		t.Fatal(err)
	}
	agedOp, err := d.ClientOp(Send(t.Context()), agedID)
	if err != nil || agedOp == nil {
		t.Fatalf("ClientOp aged: %+v, %v", agedOp, err)
	}
	const workers = 8
	start := make(chan struct{})
	var winners atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			ok, err := d.ClaimOrphanClientOp(t.Context(), agedID, agedOp.UpdatedAt, time.Now().Add(-15*time.Second))
			if err != nil {
				t.Errorf("ClaimOrphanClientOp error: %v", err)
				return
			}
			if ok {
				winners.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("aged orphan takeover winners = %d, want 1", got)
	}

	// 3. Aged (>15s) row that already has a sent_messages record must NEVER be taken over.
	const sentID = "20000000-0000-0000-0000-000000000003"
	if _, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: sentID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-sent",
	}); err != nil || !claimed {
		t.Fatalf("BeginClientOp sent: claimed=%v err=%v", claimed, err)
	}
	if _, err := d.ClaimSend(Send(t.Context()), sentID, "box-1", "asst-1"); err != nil {
		t.Fatalf("ClaimSend: %v", err)
	}
	if _, err := d.pool.Exec(Send(t.Context()), `UPDATE client_ops SET updated_at = now() - interval '20 seconds' WHERE id = $1`, sentID); err != nil {
		t.Fatal(err)
	}
	sentOp, err := d.ClientOp(Send(t.Context()), sentID)
	if err != nil || sentOp == nil {
		t.Fatalf("ClientOp sent: %+v, %v", sentOp, err)
	}
	taken, err = d.ClaimOrphanClientOp(t.Context(), sentID, sentOp.UpdatedAt, time.Now().Add(-15*time.Second))
	if err != nil {
		t.Fatalf("ClaimOrphanClientOp with sent_messages: %v", err)
	}
	if taken {
		t.Fatal("ClaimOrphanClientOp took over op that already has a sent_messages record")
	}
}

func TestPoolSendIsolatedUnder100PctSaturatedBackgroundAndPrimary(t *testing.T) {
	d, err := Open(
		t.Context(),
		freshDatabase(t),
		HubSet,
		WithMaxConns(2),
		WithRolePool(PoolBackground, 2),
		WithRolePool(PoolControl, 1),
		WithRolePool(PoolSend, 4),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Saturate PoolPrimary (2), PoolBackground (2), and PoolControl (1) 100% with pg_sleep(5).
	satCtx, cancelSat := context.WithCancel(t.Context())
	defer cancelSat()
	satRoles := []struct {
		ctx   context.Context
		count int
	}{
		{satCtx, 2},
		{Background(satCtx), 2},
		{Control(satCtx), 1},
	}
	ready := make(chan struct{}, 5)
	var satWG sync.WaitGroup
	for _, r := range satRoles {
		for range r.count {
			satWG.Add(1)
			go func(qctx context.Context) {
				defer satWG.Done()
				ready <- struct{}{}
				var dummy any
				_ = d.pool.QueryRow(qctx, `SELECT pg_sleep(5)`).Scan(&dummy)
			}(r.ctx)
		}
	}
	for range 5 {
		<-ready
	}
	// Allow pg_sleep queries to acquire all non-send pool connections.
	time.Sleep(150 * time.Millisecond)

	// Confirm non-send foreground pool is genuinely blocked right now.
	probeCtx, probeCancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	var one int
	probeErr := d.pool.QueryRow(probeCtx, `SELECT 1`).Scan(&one)
	probeCancel()
	if probeErr == nil {
		t.Fatal("expected PoolPrimary to be saturated by pg_sleep(5)")
	}

	// Run 10 consecutive full send-path DB transactions on PoolSend; every one must finish well under 3s.
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("30000000-0000-0000-0000-%012d", i)
		start := time.Now()
		sendCtx := Send(t.Context())
		op, claimed, err := d.BeginClientOp(sendCtx, ClientOp{
			ID: id, DeviceID: "dev-1", Kind: "message",
			Target: json.RawMessage(`{"path":"/send"}`), Digest: fmt.Sprintf("d-%d", i),
		})
		if err != nil || !claimed || op == nil {
			t.Fatalf("send #%d BeginClientOp failed: op=%+v claimed=%v err=%v", i, op, claimed, err)
		}
		if st, err := d.ClaimSend(sendCtx, id, "box-1", "asst-1"); err != nil || st != "" {
			t.Fatalf("send #%d ClaimSend = (%q, %v)", i, st, err)
		}
		if err := d.SettleSend(sendCtx, id, "delivered"); err != nil {
			t.Fatalf("send #%d SettleSend: %v", i, err)
		}
		if err := d.FinishClientOp(sendCtx, id, "done", json.RawMessage(`{"status":200,"body":"e30K"}`)); err != nil {
			t.Fatalf("send #%d FinishClientOp: %v", i, err)
		}
		elapsed := time.Since(start)
		t.Logf("PoolSend isolated tx #%d completed in %s", i, elapsed)
		if elapsed >= 3*time.Second {
			t.Fatalf("send #%d took %s (>= 3s) under saturated non-send pools", i, elapsed)
		}
	}
	cancelSat()
	satWG.Wait()
}
