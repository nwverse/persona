package db

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHubSendPoolLimitFromEnv(t *testing.T) {
	t.Setenv("PERSONA_HUB_DB_SEND_CONNS", "")
	if got := HubSendPoolLimitFromEnv(); got != hubDefaultSendConns {
		t.Fatalf("default HubSendPoolLimitFromEnv = %d, want %d", got, hubDefaultSendConns)
	}
	t.Setenv("PERSONA_HUB_DB_SEND_CONNS", "7")
	if got := HubSendPoolLimitFromEnv(); got != 7 {
		t.Fatalf("explicit HubSendPoolLimitFromEnv = %d, want 7", got)
	}
	t.Setenv("PERSONA_HUB_DB_SEND_CONNS", "99")
	if got := HubSendPoolLimitFromEnv(); got != hubMaxSendConns {
		t.Fatalf("clamped HubSendPoolLimitFromEnv = %d, want %d", got, hubMaxSendConns)
	}
	t.Setenv("PERSONA_HUB_DB_SEND_CONNS", "invalid")
	if got := HubSendPoolLimitFromEnv(); got != hubDefaultSendConns {
		t.Fatalf("invalid HubSendPoolLimitFromEnv = %d, want %d", got, hubDefaultSendConns)
	}
}

func TestBeginClientOpSingleStatementAtomic(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// 1. Concurrent BeginClientOp calls for the same op ID: exactly one claims, zero errors, zero orphans.
	const opID = "11111111-1111-4111-8111-111111111111"
	const workers = 12
	var claimedCount atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	errCh := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			op, claimed, err := d.BeginClientOp(Send(ctx), ClientOp{
				ID:       opID,
				DeviceID: "dev-1",
				Kind:     "message",
				Target:   json.RawMessage(`{"path":"/api/v1/sessions/m1/s1/messages"}`),
				Digest:   "digest-atomic-1",
			})
			if err != nil {
				errCh <- err
				return
			}
			if op == nil || op.ID != opID || op.Digest != "digest-atomic-1" {
				errCh <- fmt.Errorf("unexpected op: %+v", op)
				return
			}
			if claimed {
				claimedCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent BeginClientOp failed: %v", err)
	}
	if got := claimedCount.Load(); got != 1 {
		t.Fatalf("claimed count = %d, want 1", got)
	}

	// 2. Cancelled context during BeginClientOp must never leave an orphan pending row.
	const cancelID = "22222222-2222-4222-8222-222222222222"
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := d.BeginClientOp(Send(cctx), ClientOp{
		ID:       cancelID,
		DeviceID: "dev-1",
		Kind:     "message",
		Target:   json.RawMessage(`{"path":"/api/v1/sessions/m1/s1/messages"}`),
		Digest:   "digest-cancelled",
	}); err == nil {
		t.Fatal("expected cancelled BeginClientOp to fail")
	}
	got, err := d.ClientOp(Send(ctx), cancelID)
	if err != nil {
		t.Fatalf("ClientOp lookup after cancel: %v", err)
	}
	if got != nil {
		t.Fatalf("cancelled BeginClientOp left orphan row: %+v", got)
	}
}

func TestClaimOrphanClientOpSafety(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// 1. Seed a pending message op with no active executor (simulating a pre-fix split-statement orphan).
	const orphanID = "33333333-3333-4333-8333-333333333333"
	op, claimed, err := d.BeginClientOp(Send(ctx), ClientOp{
		ID:       orphanID,
		DeviceID: "dev-1",
		Kind:     "message",
		Target:   json.RawMessage(`{"path":"/api/v1/sessions/m1/s1/messages"}`),
		Digest:   "digest-orphan",
	})
	if err != nil || !claimed || op == nil {
		t.Fatalf("seed orphan op: op=%v claimed=%v err=%v", op, claimed, err)
	}

	// 8 concurrent callers racing to take over the orphan: strictly 1 wins CAS on updated_at.
	const racers = 8
	var winners atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := d.ClaimOrphanClientOp(Send(ctx), orphanID, op.UpdatedAt)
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
		t.Fatalf("orphan takeover winners = %d, want 1", got)
	}

	// 2. Must refuse takeover if sent_messages already recorded this client_msg_id.
	const sentID = "44444444-4444-4444-8444-444444444444"
	opSent, _, err := d.BeginClientOp(Send(ctx), ClientOp{
		ID:       sentID,
		DeviceID: "dev-1",
		Kind:     "message",
		Target:   json.RawMessage(`{"path":"/api/v1/sessions/m1/s1/messages"}`),
		Digest:   "digest-sent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimSend(Send(ctx), sentID, "m1", "s1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.ClaimOrphanClientOp(Send(ctx), sentID, opSent.UpdatedAt); err != nil || ok {
		t.Fatalf("ClaimOrphanClientOp with sent_messages row = (%v, %v), want (false, nil)", ok, err)
	}

	// 3. Must refuse takeover if hub_fast_sends already persisted this client_msg_id.
	const queuedID = "55555555-5555-4555-8555-555555555555"
	opQueued, _, err := d.BeginClientOp(Send(ctx), ClientOp{
		ID:       queuedID,
		DeviceID: "dev-1",
		Kind:     "message",
		Target:   json.RawMessage(`{"path":"/api/v1/sessions/m1/s1/messages"}`),
		Digest:   "digest-queued",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.EnqueueFastSend(Send(ctx), FastSend{
		ClientMsgID: queuedID,
		MachineID:   "m1",
		SessionID:   "s1",
		Payload:     json.RawMessage(`{"text":"hi"}`),
		Meta:        json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.ClaimOrphanClientOp(Send(ctx), queuedID, opQueued.UpdatedAt); err != nil || ok {
		t.Fatalf("ClaimOrphanClientOp with hub_fast_sends row = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestPoolSendIsolationUnderPoolSaturation(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	// Clean fixture tables first via standard open(t).
	_ = open(t)

	ctx := context.Background()
	d, err := Open(ctx, url, HubSet,
		WithMaxConns(2),
		WithRolePool(PoolControl, 1),
		WithRolePool(PoolBackground, 2),
		WithRolePool(PoolSend, 4),
	)
	if err != nil {
		t.Fatalf("Open isolated pools: %v", err)
	}
	defer d.Close()

	// Saturate 100% of primary (2 conns), control (1 conn), and background (2 conns).
	holdCtx, releaseHolds := context.WithCancel(ctx)
	defer releaseHolds()
	var holdWG sync.WaitGroup
	held := make(chan struct{}, 5)
	saturate := func(roleCtx context.Context, n int) {
		for range n {
			holdWG.Add(1)
			go func() {
				defer holdWG.Done()
				tx, err := d.pool.Begin(roleCtx)
				if err != nil {
					return
				}
				held <- struct{}{}
				_, _ = tx.Exec(roleCtx, `SELECT pg_sleep(5)`)
				_ = tx.Rollback(context.Background())
			}()
		}
	}
	saturate(holdCtx, 2)
	saturate(Control(holdCtx), 1)
	saturate(Background(holdCtx), 2)
	for range 5 {
		select {
		case <-held:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for non-send pools to saturate")
		}
	}
	// Verify primary pool is genuinely saturated.
	probeCtx, probeCancel := context.WithTimeout(ctx, 150*time.Millisecond)
	var one int
	probeErr := d.pool.QueryRow(probeCtx, `SELECT 1`).Scan(&one)
	probeCancel()
	if probeErr == nil {
		t.Fatal("expected primary pool to be saturated")
	}

	// Fire 10 consecutive full user-message persistence cycles via PoolSend: EVERY ack must stay < 3s.
	var prevSeq int64
	var maxElapsed time.Duration
	for i := range 10 {
		id := fmt.Sprintf("66666666-6666-4666-8666-%012d", i+1)
		started := time.Now()
		op, claimed, err := d.BeginClientOp(Send(ctx), ClientOp{
			ID:       id,
			DeviceID: "dev-1",
			Kind:     "message",
			Target:   json.RawMessage(`{"path":"/api/v1/sessions/m1/s1/messages"}`),
			Digest:   fmt.Sprintf("digest-%d", i+1),
		})
		if err != nil || !claimed || op == nil {
			t.Fatalf("send #%d BeginClientOp: op=%v claimed=%v err=%v", i+1, op, claimed, err)
		}
		_, inserted, err := d.EnqueueFastSend(Send(ctx), FastSend{
			ClientMsgID: id,
			MachineID:   "m1",
			SessionID:   "s1",
			Payload:     json.RawMessage(fmt.Sprintf(`{"text":"msg-%d","client_msg_id":%q}`, i+1, id)),
			Meta:        json.RawMessage(`{}`),
		})
		if err != nil || !inserted {
			t.Fatalf("send #%d EnqueueFastSend: inserted=%v err=%v", i+1, inserted, err)
		}
		if err := d.FinishClientOp(Send(ctx), id, "done", json.RawMessage(`{"status":200,"body":"eyJxdWV1ZWQiOnRydWV9Cg=="}`)); err != nil {
			t.Fatalf("send #%d FinishClientOp: %v", i+1, err)
		}
		elapsed := time.Since(started)
		if elapsed > maxElapsed {
			maxElapsed = elapsed
		}
		t.Logf("PoolSend #%d under 5s slow DB + saturated primary/ctl/bg: ack=%v", i+1, elapsed)
		if elapsed >= 3*time.Second {
			t.Fatalf("send #%d took %v (>= 3s) while non-send pools were saturated", i+1, elapsed)
		}
	}
	t.Logf("PoolSend 10-send batch max_ack=%v (all < 3s)", maxElapsed)
	releaseHolds()
	holdWG.Wait()

	// Verify strict FIFO seq ordering across all 10 enqueued rows.
	for i := range 10 {
		row, waitUntil, err := d.ClaimNextFastSend(Send(ctx), "m1", "s1", time.Now().UTC())
		if err != nil || row == nil || waitUntil != nil {
			t.Fatalf("ClaimNextFastSend #%d: row=%v wait=%v err=%v", i+1, row, waitUntil, err)
		}
		wantID := fmt.Sprintf("66666666-6666-4666-8666-%012d", i+1)
		if row.ClientMsgID != wantID {
			t.Fatalf("FIFO #%d got %s, want %s", i+1, row.ClientMsgID, wantID)
		}
		if row.Seq <= prevSeq {
			t.Fatalf("FIFO #%d seq %d <= prev %d", i+1, row.Seq, prevSeq)
		}
		prevSeq = row.Seq
		if err := d.FinishFastSend(Send(ctx), row.ClientMsgID, FastSendStateDone, ""); err != nil {
			t.Fatalf("FinishFastSend #%d: %v", i+1, err)
		}
	}
}

func TestRecoverFastSendsCrashReconciliation(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// Seed 4 rows representing every possible crash state:
	// 1. queued (never started delivery) -> stays queued and returned for redelivery.
	// 2. delivering + NO sent_messages row (crashed before ClaimSend) -> reset to queued and returned.
	// 3. delivering + sent_messages='sending' (crashed mid-RPC) -> both reconciled to unknown, NOT redelivered.
	// 4. delivering + sent_messages='delivered' (crashed after SettleSend) -> settled to done, NOT redelivered.
	ids := []string{"crash-queued", "crash-before-claim", "crash-mid-rpc", "crash-after-delivered"}
	for _, id := range ids {
		if _, _, err := d.EnqueueFastSend(Send(ctx), FastSend{
			ClientMsgID: id,
			MachineID:   "m1",
			SessionID:   "s1",
			Payload:     json.RawMessage(`{"text":"hi"}`),
			Meta:        json.RawMessage(`{}`),
		}); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}
	if _, err := d.pool.Exec(ctx, `UPDATE hub_fast_sends SET state = 'delivering' WHERE client_msg_id IN ('crash-before-claim', 'crash-mid-rpc', 'crash-after-delivered')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimSend(Send(ctx), "crash-mid-rpc", "m1", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimSend(Send(ctx), "crash-after-delivered", "m1", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := d.SettleSend(Send(ctx), "crash-after-delivered", SendStateDelivered); err != nil {
		t.Fatal(err)
	}

	sessions, err := d.RecoverFastSends(Send(ctx))
	if err != nil {
		t.Fatalf("RecoverFastSends: %v", err)
	}
	if len(sessions) != 1 || sessions[0].MachineID != "m1" || sessions[0].SessionID != "s1" {
		t.Fatalf("recovered sessions = %+v, want [{m1 s1}]", sessions)
	}

	stateOf := func(table, id string) string {
		var st string
		if err := d.pool.QueryRow(ctx, fmt.Sprintf(`SELECT state FROM %s WHERE client_msg_id = $1`, table), id).Scan(&st); err != nil {
			t.Fatalf("query %s(%s): %v", table, id, err)
		}
		return st
	}
	if got := stateOf("hub_fast_sends", "crash-queued"); got != FastSendStateQueued {
		t.Fatalf("crash-queued state = %q, want queued", got)
	}
	if got := stateOf("hub_fast_sends", "crash-before-claim"); got != FastSendStateQueued {
		t.Fatalf("crash-before-claim state = %q, want queued", got)
	}
	if got := stateOf("hub_fast_sends", "crash-mid-rpc"); got != FastSendStateUnknown {
		t.Fatalf("crash-mid-rpc state = %q, want unknown", got)
	}
	if got := stateOf("sent_messages", "crash-mid-rpc"); got != SendStateUnknown {
		t.Fatalf("sent_messages crash-mid-rpc state = %q, want unknown", got)
	}
	if got := stateOf("hub_fast_sends", "crash-after-delivered"); got != FastSendStateDone {
		t.Fatalf("crash-after-delivered state = %q, want done", got)
	}
}
