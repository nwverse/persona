package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// N8-2: when an Antigravity (agy) peer's tool call was cancelled and the mapper emits
// [..., tool_use, InterruptedNotice], TaskTurnAwaitingAnswer must NOT hold the peer as settleHeld;
// sweep recovery must take the round up and judge once.
func TestRR8AgyCancelledToolPeerSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	peer := "01a28802-rr8-agycancel"
	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	rr5LinkPeer(t, s, todoID, "box", peer, "Agy helper", "box/"+parentID, "agy", "")
	pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
	qW := rr6Agy(peer, "box", "Agy helper", proto.StatusWorking, proto.StateWorking, conn1, 5)
	hub.setSessions("box", pW, qW)
	rr5NodeSessions(s, "box", pW, qW)
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})
	before := hub.judgeCalls.Load()
	s.Close()
	rr5BackdateLedger(t, database)

	now := time.Now().UTC()
	pAt := now.Add(2 * time.Second)
	hub.setItems(parentID, closedCodexItems(pAt, "rr8b-parent-end", "Parent finished all criteria.")...)
	pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
	qAt := now.Add(-20 * time.Second)
	hub.setItems(peer,
		proto.Item{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: qAt.Add(-5 * time.Second)},
		proto.Item{ID: "s1#0", Role: "assistant", Kind: proto.KindText, Text: "Run", TS: qAt.Add(-4 * time.Second)},
		proto.Item{ID: "s1#1", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: qAt.Add(-4 * time.Second)},
		proto.Item{ID: "s2#1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: qAt.Add(-3 * time.Second)},
	)
	qD := rr6Agy(peer, "box", "Agy helper", proto.StatusDone, proto.StateIdle, qAt, 6)
	hub.setSessions("box", pD, qD)
	hub.setConnectedAt("box", time.Now().UTC())
	s2 := rr5Restart(t, hub, database, true)
	rr5NodeSessions(s2, "box", pD, qD)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s2.Run(runCtx)
	}()
	waitSettleUntil(t, "cancelled-tool agy peer round judged once", 6*time.Second, func() bool {
		cur := readStaleTodo(t, s2, todoID)
		return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
	})
	cancel()
	<-done
	runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 2)
	if delta := hub.judgeCalls.Load() - before; delta != 1 {
		t.Fatalf("cancelled-tool agy peer judged %d times, want exactly 1", delta)
	}
}

// N8-1 + L8-2: shipped non-native runtimes (dsh, managed-agents) and configurable third-party runtimes
// with readable reply-only transcripts settle on sweep recovery, while antigravity-desktop behaves as
// part of the Antigravity family (fail-closed when open, takes up once on legacy error end).
func TestRR8ShippedNonNativeAndDesktopPeersSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	const apiErr = `API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`
	for _, tc := range []struct {
		name    string
		agent   string
		open    bool
		turnErr string
	}{
		{name: "dsh idle reply only", agent: "dsh"},
		{name: "managed-agents idle reply only", agent: "managed-agents"},
		{name: "custom third-party runtime idle reply only", agent: "custom-managed-runtime"},
		{name: "antigravity-desktop legacy error end", agent: "antigravity-desktop", turnErr: apiErr},
		{name: "antigravity-desktop open turn", agent: "antigravity-desktop", open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			peer := "01a28803-rr8-peer"
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			rr5LinkPeer(t, s, todoID, "box", peer, "Helper "+tc.agent, "box/"+parentID, tc.agent, "runtime")
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			qW := rr6Agy(peer, "box", "Helper "+tc.agent, proto.StatusWorking, proto.StateWorking, conn1, 5)
			qW.Agent, qW.SourceKind = tc.agent, "runtime"
			hub.setSessions("box", pW, qW)
			rr5NodeSessions(s, "box", pW, qW)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()
			s.Close()
			rr5BackdateLedger(t, database)
			receiptsBefore := len(readTodoReceipts(t, database, todoID))
			_, i0 := rr4CountReceipts(t, database, todoID)

			now := time.Now().UTC()
			pAt := now.Add(2 * time.Second)
			hub.setItems(parentID, closedCodexItems(pAt, "rr8c-parent-end", "Parent finished.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			qAt := now.Add(-20 * time.Second)
			switch {
			case tc.open:
				hub.setItems(peer,
					proto.Item{ID: "u-x", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: qAt.Add(-5 * time.Second)},
					proto.Item{ID: "t-x", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: qAt.Add(-4 * time.Second)},
				)
			case tc.turnErr != "":
				hub.setItems(peer,
					proto.Item{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: qAt.Add(-5 * time.Second)},
					proto.Item{ID: "s1#0", Role: "assistant", Kind: proto.KindText, Text: "Working", TS: qAt.Add(-4 * time.Second)},
					proto.Item{ID: "s1#1", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: qAt.Add(-4 * time.Second)},
					proto.Item{ID: "s2#0", Role: "assistant", Kind: proto.KindText, Text: tc.turnErr, TS: qAt.Add(-3 * time.Second)},
				)
			default:
				hub.setItems(peer,
					proto.Item{ID: "u-x", Role: "user", Kind: proto.KindText, Text: "Write docs", TS: qAt.Add(-9 * time.Second)},
					proto.Item{ID: "a-x", Role: "assistant", Kind: proto.KindText, Text: "Docs written.", TS: qAt.Add(-8 * time.Second)},
				)
			}
			qD := rr6Agy(peer, "box", "Helper "+tc.agent, proto.StatusIdle, proto.StateIdle, qAt, 6)
			qD.Agent, qD.SourceKind, qD.TurnError = tc.agent, "runtime", tc.turnErr
			hub.setSessions("box", pD, qD)
			hub.setConnectedAt("box", time.Now().UTC())
			s2 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s2, "box", pD, qD)

			hub.mu.Lock()
			hub.readSIDs = nil
			hub.mu.Unlock()
			var inspectedAt int64 = -1
			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s2.Run(runCtx)
			}()
			if tc.open {
				waitSettleUntil(t, "sweep inspected open desktop peer", 5*time.Second, func() bool {
					if hub.judgeCalls.Load() > before || len(readTodoReceipts(t, database, todoID)) > receiptsBefore ||
						readStaleTodo(t, s2, todoID).Supervision.ResumedAt == nil {
						return true
					}
					if inspectedAt < 0 {
						hub.mu.Lock()
						for _, sid := range hub.readSIDs {
							if sid == peer {
								inspectedAt = hub.listCalls.Load()
								break
							}
						}
						hub.mu.Unlock()
						return false
					}
					return hub.listCalls.Load()-inspectedAt >= 8
				})
				cancel()
				<-done
				s2.Close()
				cur := readStaleTodo(t, s2, todoID)
				if d, r := hub.judgeCalls.Load()-before, len(readTodoReceipts(t, database, todoID))-receiptsBefore; d != 0 || r != 0 || cur.Supervision.ResumedAt == nil {
					t.Fatalf("%s: settled while open: judge_delta=%d new_receipts=%d resumed_cleared=%v",
						tc.name, d, r, cur.Supervision.ResumedAt == nil)
				}
				return
			}
			waitSettleUntil(t, "sweep took up round for "+tc.name, 6*time.Second, func() bool {
				if tc.turnErr != "" {
					_, iNow := rr4CountReceipts(t, database, todoID)
					return iNow > i0 || hub.judgeCalls.Load() > before
				}
				cur := readStaleTodo(t, s2, todoID)
				return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
			})
			cancel()
			<-done
			if tc.turnErr == "" {
				runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 2)
				if delta := hub.judgeCalls.Load() - before; delta != 1 {
					t.Fatalf("%s: judged %d times, want 1", tc.name, delta)
				}
			}
		})
	}
}

// L8-1: when an agy peer carries a stale TurnError from an earlier turn while a new turn is open and
// quotes that error mid-sentence, AgyErrorTurnClosed must NOT treat the open turn as closed.
func TestRR8AgyStaleErrorEchoedOpenTurn(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	const apiErr = `API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`
	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	peer := "01a28804-rr8-echo"
	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	rr5LinkPeer(t, s, todoID, "box", peer, "Agy helper", "box/"+parentID, "agy", "")
	pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
	qW := rr6Agy(peer, "box", "Agy helper", proto.StatusWorking, proto.StateWorking, conn1, 5)
	hub.setSessions("box", pW, qW)
	rr5NodeSessions(s, "box", pW, qW)
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})
	before := hub.judgeCalls.Load()
	s.Close()
	rr5BackdateLedger(t, database)
	receiptsBefore := len(readTodoReceipts(t, database, todoID))

	now := time.Now().UTC()
	pAt := now.Add(2 * time.Second)
	hub.setItems(parentID, closedCodexItems(pAt, "rr8a-parent-end", "Parent finished.")...)
	pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
	qAt := now.Add(-20 * time.Second)
	hub.setItems(peer,
		proto.Item{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: qAt.Add(-15 * time.Second)},
		proto.Item{ID: "s2#0", Role: "assistant", Kind: proto.KindText, Text: apiErr, TS: qAt.Add(-12 * time.Second)},
		proto.Item{ID: "s4#0", Role: "user", Kind: proto.KindText, Text: "Try again with less context", TS: qAt.Add(-5 * time.Second)},
		proto.Item{ID: "s5#0", Role: "assistant", Kind: proto.KindText, Text: "The last run failed with " + apiErr + " - retrying with a smaller context", TS: qAt.Add(-4 * time.Second)},
	)
	qD := rr6Agy(peer, "box", "Agy helper", proto.StatusDone, proto.StateIdle, qAt, 6)
	qD.TurnError = apiErr
	hub.setSessions("box", pD, qD)
	hub.setConnectedAt("box", time.Now().UTC())
	s2 := rr5Restart(t, hub, database, true)
	rr5NodeSessions(s2, "box", pD, qD)

	hub.mu.Lock()
	hub.readSIDs = nil
	hub.mu.Unlock()
	var inspectedAt int64 = -1
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s2.Run(runCtx)
	}()
	waitSettleUntil(t, "sweep inspected agy peer echoing stale error", 5*time.Second, func() bool {
		if hub.judgeCalls.Load() > before || len(readTodoReceipts(t, database, todoID)) > receiptsBefore ||
			readStaleTodo(t, s2, todoID).Supervision.ResumedAt == nil {
			return true
		}
		if inspectedAt < 0 {
			hub.mu.Lock()
			for _, sid := range hub.readSIDs {
				if sid == peer {
					inspectedAt = hub.listCalls.Load()
					break
				}
			}
			hub.mu.Unlock()
			return false
		}
		return hub.listCalls.Load()-inspectedAt >= 8
	})
	cancel()
	<-done
	s2.Close()
	cur := readStaleTodo(t, s2, todoID)
	if d, r := hub.judgeCalls.Load()-before, len(readTodoReceipts(t, database, todoID))-receiptsBefore; d != 0 || r != 0 || cur.Supervision.ResumedAt == nil {
		t.Fatalf("stale error echoed in open turn caused premature settle: judge_delta=%d new_receipts=%d resumed_cleared=%v",
			d, r, cur.Supervision.ResumedAt == nil)
	}
}
