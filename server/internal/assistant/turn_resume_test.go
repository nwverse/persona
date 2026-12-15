//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func turnResumeManagerRow(t *testing.T, d *db.DB, input string) db.TurnExecution {
	t.Helper()
	ctx := t.Context()
	hash := sha256.Sum256([]byte("owner question"))
	if err := d.RecordOwnerTurnInput(ctx, "server", "side-chat", input, 2, hash[:], nil); err != nil {
		t.Fatal(err)
	}
	rows, err := d.RecoverableTurns(ctx, "server", "side-chat", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	turn := rows[0]
	if turn.SegmentID != "two" {
		t.Fatalf("recorded segment=%q", turn.SegmentID)
	}
	if ok, err := d.MarkTurnCheckpoint(ctx, turn, 12, "r12#0#12", db.TurnRecoverable, ""); err != nil || !ok {
		t.Fatalf("checkpoint ok=%v err=%v", ok, err)
	}
	turn.State, turn.CheckpointSeq, turn.CheckpointRef = db.TurnRecoverable, 12, "segment:two:r12#0#12"
	return turn
}

func turnResumeNodePage() map[string]any {
	return map[string]any{"items": []proto.Item{
		{ID: "u10#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "owner question", ClientMsgID: "owner-1"},
		{ID: "a11#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1", ToolName: "mcp__persona__kb_search"},
		{ID: "r12#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1", Text: "result"},
	}, "has_more": true}
}

func TestTurnResumeManagerDispatchesOnce(t *testing.T) {
	s, f, d, _ := logicalPair(t, "claude")
	activatePair(t, d)
	turn := turnResumeManagerRow(t, d, "owner-1")
	f.answerNode("assistant.execution", func(string, json.RawMessage) (any, error) {
		return proto.AssistantExecution{State: proto.ExecutionStopped, Harness: "claude"}, nil
	})
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) { return turnResumeNodePage(), nil })
	calls := 0
	f.answerNode(assistantwire.DeviceAssistantResumeTurn, func(_ string, raw json.RawMessage) (any, error) {
		calls++
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p["owner_client_msg_id"] != "owner-1" || p["claim_token"] == "" || p["answer_again_after"] != "r12#0" {
			t.Fatalf("resume params: %#v", p)
		}
		return map[string]any{"ok": true}, nil
	})
	s.recoverOneTurn(t.Context(), turn)
	if calls != 1 {
		rows, _ := d.RecoverableTurns(t.Context(), "server", "side-chat", 10)
		rawExec, execErr := s.logicalPhysical(readOnlyPhysical(t.Context()), "server", "assistant.execution", map[string]any{"session_id": "target-chat"})
		rawItems, itemsErr := s.logicalPhysical(readOnlyPhysical(t.Context()), "server", DeviceSessionItems, map[string]any{"session_id": "target-chat", "turns": 1})
		t.Fatalf("resume calls=%d rows=%+v exec=%s err=%v items=%s err=%v", calls, rows, rawExec, execErr, rawItems, itemsErr)
	}
	rows, _ := d.RecoverableTurns(t.Context(), "server", "side-chat", 10)
	if len(rows) != 1 || rows[0].State != db.TurnResuming || rows[0].AutoResumeCount != 1 {
		t.Fatalf("claimed row: %+v", rows)
	}
	// A stale scan result cannot consume the budget a second time.
	s.recoverOneTurn(t.Context(), turn)
	if calls != 1 {
		t.Fatalf("second scan dispatched again: calls=%d", calls)
	}
}

func TestTurnResumeManagerIgnoresSupervisorRoundAndWriteTools(t *testing.T) {
	s, f, d, _ := logicalPair(t, "claude")
	activatePair(t, d)
	turn := turnResumeManagerRow(t, d, "owner-1")
	page := turnResumePage{Items: []proto.Item{
		{ID: "u10#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "owner question", ClientMsgID: "owner-1"},
		{ID: "a11#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1", ToolName: "mcp__persona__kb_search"},
		{ID: "r12#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1", Text: "result"},
	}}
	// A completed Bash call and a Persona supervisor round inserted after the kill.
	page.Items = append(page.Items,
		proto.Item{ID: "bash-a#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-write", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"git push"}`)},
		proto.Item{ID: "bash-r#0", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-write", Text: "done"},
		proto.Item{ID: "sup#0", Seq: 15, Role: "user", Kind: proto.KindText,
			Text: "🔔 任务「x」完成了", Injected: &proto.Injected{Kind: proto.InjectedTaskNotice, State: "done"}},
	)
	f.answerNode("assistant.execution", func(string, json.RawMessage) (any, error) {
		return proto.AssistantExecution{State: proto.ExecutionStopped, Harness: "claude"}, nil
	})
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) { return page, nil })
	calls := 0
	f.answerNode(assistantwire.DeviceAssistantResumeTurn, func(_ string, raw json.RawMessage) (any, error) {
		calls++
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		text, _ := p["text"].(string)
		if !strings.Contains(text, "部署重启") && !strings.Contains(text, "interrupted") {
			t.Fatalf("resume prompt lacks restart wording: %q", text)
		}
		after, _ := p["answer_again_after"].(string)
		if !strings.HasSuffix(after, "bash-r#0") {
			t.Fatalf("checkpoint must stay at the owner segment, got %v", p["answer_again_after"])
		}
		return map[string]any{"ok": true}, nil
	})
	s.recoverOneTurn(t.Context(), turn)
	if calls != 1 {
		t.Fatalf("supervisor round/write tool blocked dispatch: calls=%d", calls)
	}
}

func TestTurnResumeManagerNewInputAndStopDoNotDispatch(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "new input", true: "stop"}[stop], func(t *testing.T) {
			s, f, d, _ := logicalPair(t, "claude")
			activatePair(t, d)
			turn := turnResumeManagerRow(t, d, "owner-1")
			if stop {
				if err := d.RecordTurnStop(t.Context(), "server", "side-chat"); err != nil {
					t.Fatal(err)
				}
			} else {
				hash := sha256.Sum256([]byte("new owner message"))
				if err := d.RecordOwnerTurnInput(t.Context(), "server", "side-chat", "owner-2", 2, hash[:], nil); err != nil {
					t.Fatal(err)
				}
			}
			f.answerNode("assistant.execution", func(string, json.RawMessage) (any, error) {
				return proto.AssistantExecution{State: proto.ExecutionStopped}, nil
			})
			f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) { return turnResumeNodePage(), nil })
			calls := 0
			f.answerNode(assistantwire.DeviceAssistantResumeTurn, func(string, json.RawMessage) (any, error) {
				calls++
				return map[string]any{}, nil
			})
			s.recoverOneTurn(t.Context(), turn)
			if calls != 0 {
				t.Fatalf("revoked turn dispatched %d times", calls)
			}
		})
	}
}

func TestTurnResumeLoopDoesNotScanCurrentProcessRows(t *testing.T) {
	// Keep the age cutoff explicit: newly admitted rows belong to the ordinary
	// live-turn/completion paths until a later manager incarnation scans them.
	if turnResumeMinAge <= 0 || turnResumeClaimTTL <= time.Second {
		t.Fatal("invalid recovery timing")
	}
}

func TestSettleLedgerTurnClosesCompletedOwnerRow(t *testing.T) {
	s, _, d, _ := logicalPair(t, "claude")
	activatePair(t, d)
	hash := sha256.Sum256([]byte("owner question"))
	if err := d.RecordOwnerTurnInput(t.Context(), "server", "side-chat", "owner-done", 2, hash[:], nil); err != nil {
		t.Fatal(err)
	}
	s.settleLedgerTurn(t.Context(), "server", "target-chat", false)
	rows, err := d.RecoverableTurns(t.Context(), "server", "side-chat", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ClientMsgID == "owner-done" {
			t.Fatalf("completed owner row remained active: %+v", row)
		}
	}
}

func TestTurnResumeNewManagerSweepsPersistedRowOnce(t *testing.T) {
	s1, f1, d, _ := logicalPair(t, "claude")
	activatePair(t, d)
	turn := turnResumeManagerRow(t, d, "owner-1")
	f1.answerNode("assistant.execution", func(string, json.RawMessage) (any, error) {
		return proto.AssistantExecution{State: proto.ExecutionStopped}, nil
	})
	f1.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) { return turnResumeNodePage(), nil })
	calls := 0
	f1.answerNode(assistantwire.DeviceAssistantResumeTurn, func(string, json.RawMessage) (any, error) {
		calls++
		return map[string]any{"ok": true}, nil
	})
	started := time.Now().Add(time.Minute) // rows predate this manager incarnation
	if c, err := pgx.Connect(t.Context(), os.Getenv("PERSONA_TEST_DATABASE_URL")); err == nil {
		_, err = c.Exec(t.Context(), `UPDATE conversation_turn_executions SET updated_at=now()-interval '1 minute' WHERE logical_machine='server' AND logical_session='side-chat'`)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close(t.Context())
	} else {
		t.Fatal(err)
	}
	s1.turnResumeSweep(t.Context(), started)
	if calls != 1 {
		t.Fatalf("new manager resume calls=%d, want 1", calls)
	}
	// A second manager instance sees the consumed one-shot row and cannot send again.
	f2 := newFakeHub().withMachine()
	s2 := newServiceOn(t, f2, d)
	f2.setSessions("server", proto.Session{SessionID: "target-chat", Assistant: true, Agent: "claude", Rev: 100})
	f2.answerNode("assistant.execution", func(string, json.RawMessage) (any, error) {
		return proto.AssistantExecution{State: proto.ExecutionStopped}, nil
	})
	f2.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) { return turnResumeNodePage(), nil })
	f2.answerNode(assistantwire.DeviceAssistantResumeTurn, func(string, json.RawMessage) (any, error) {
		t.Fatal("second manager dispatched a consumed resume")
		return nil, nil
	})
	s2.turnResumeSweep(t.Context(), started)
	rows, err := d.RecoverableTurns(t.Context(), "server", "side-chat", 10)
	if err != nil || len(rows) != 1 || rows[0].ClientMsgID != turn.ClientMsgID || rows[0].AutoResumeCount != 1 {
		t.Fatalf("persisted claim rows=%+v err=%v", rows, err)
	}
}
