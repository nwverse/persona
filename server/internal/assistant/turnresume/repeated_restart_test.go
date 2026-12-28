package turnresume

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func deliveredContinuation(h *resumeHarness) {
	send := h.fh.sentParams[h.sends()-1]
	id := send["client_msg_id"].(string)
	seq := h.fh.items[len(h.fh.items)-1].Seq + 1
	h.fh.items = append(h.fh.items, proto.Item{ID: id, Seq: seq, Role: "user", Kind: proto.KindText, ClientMsgID: id, Text: send["text"].(string)})
	h.fs.rows[rapidOwnerID].UpdatedAt = time.Now().Add(-time.Minute)
}

func TestRestartDuringContinuation(t *testing.T) {
	for _, notice := range []bool{false, true} {
		h := newResumeHarness()
		h.comp.RecoverOne(t.Context(), h.row())
		h.fh.execution.StopCause = proto.StopRestart
		seen := map[string]bool{}
		for attempt := 1; attempt <= 3; attempt++ {
			deliveredContinuation(h)
			old := h.row()
			if seen[old.ClaimToken] || old.ClaimToken == "" {
				t.Fatalf("claim token reused on attempt %d", attempt)
			}
			seen[old.ClaimToken] = true
			seq := h.fh.items[len(h.fh.items)-1].Seq + 1
			h.fh.items = append(h.fh.items, proto.Item{ID: "work" + old.ClaimToken, Seq: seq, Kind: proto.KindThinking, Role: "assistant"})
			if notice {
				h.fh.items = append(h.fh.items, proto.Item{ID: "cut" + old.ClaimToken, Seq: seq + 1, Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
			}
			started := time.Now()
			for range 2 {
				New(h.host, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), started)
			}
			if h.sends() != min(attempt+1, 3) {
				t.Fatalf("notice=%t after interruption %d: sends=%d state=%s", notice, attempt, h.sends(), h.row().State)
			}
		}
		if h.row().State != db.TurnNeedsManual || len(h.fh.restartNotices) != 1 {
			t.Fatalf("limit: state=%s notices=%d", h.row().State, len(h.fh.restartNotices))
		}
	}
}

func TestRestartContinuationBoundaries(t *testing.T) {
	end := proto.Item{Kind: "turn_duration", Role: "system"}
	placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, RuntimePlaceholder: true, Text: "No response requested."}
	answer := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Finished."}
	for _, tc := range []struct {
		name  string
		cause proto.StopCause
		tail  []proto.Item
		state string
		sends int
	}{
		{"normal end", proto.StopUnknown, []proto.Item{end}, db.TurnNeedsManual, 1},
		{"end before placeholder", proto.StopRestart, []proto.Item{end, placeholder}, db.TurnNeedsManual, 1},
		{"answer before placeholder", proto.StopRestart, []proto.Item{answer, placeholder}, db.TurnDone, 1},
		{"placeholder only", proto.StopUnknown, []proto.Item{placeholder}, db.TurnNeedsManual, 1},
		{"restart with placeholder", proto.StopRestart, []proto.Item{placeholder}, db.TurnResuming, 2},
		{"unknown cause", proto.StopUnknown, nil, db.TurnNeedsManual, 1},
		{"user stopped", proto.StopUser, nil, db.TurnCancelled, 1},
		{"new input", proto.StopRestart, []proto.Item{{Kind: proto.KindText, Role: "user", Text: "Change plans", ClientMsgID: "next"}}, db.TurnCancelled, 1},
		{"unsafe write", proto.StopRestart, []proto.Item{{Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "write", ToolName: "Write"}}, db.TurnNeedsManual, 1},
		{"decision", proto.StopRestart, []proto.Item{{Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "ask", ToolName: "mcp__persona__ask_user"}, {Kind: proto.KindToolResult, Role: "user", ToolUseID: "ask", Text: "Sent"}}, db.TurnDone, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.comp.RecoverOne(t.Context(), h.row())
			deliveredContinuation(h)
			h.fh.execution.StopCause = tc.cause
			for i, it := range tc.tail {
				it.Seq = 14 + i
				it.ID = it.Kind + strconv.Itoa(i)
				h.fh.items = append(h.fh.items, it)
			}
			h.comp.Sweep(t.Context(), time.Now())
			if h.row().State != tc.state || h.sends() != tc.sends {
				t.Fatalf("state=%s sends=%d, want %s and %d", h.row().State, h.sends(), tc.state, tc.sends)
			}
		})
	}
}

func TestRuntimeRestartRequiresMatchingContinuation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		match bool
		cause proto.StopCause
		want  string
	}{
		{"current receipt", proto.ExecutionStopped, true, proto.StopUnknown, db.TurnResuming},
		{"previous receipt", proto.ExecutionStopped, false, proto.StopRestart, db.TurnNeedsManual},
		{"no receipt", proto.ExecutionStopped, false, proto.StopUnknown, db.TurnNeedsManual},
		{"handover", proto.ExecutionRunning, true, proto.StopRestart, db.TurnResuming},
		{"user stopped", proto.ExecutionStopped, true, proto.StopUser, db.TurnCancelled},
		{"other cause", proto.ExecutionStopped, true, proto.StopIdle, db.TurnNeedsManual},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.comp.RecoverOne(t.Context(), h.row())
			deliveredContinuation(h)
			h.fh.execution = proto.AssistantExecution{State: tc.state, Source: "runtime", RuntimeConnected: true}
			caps := &proto.SessionCapabilities{StopCause: tc.cause}
			if tc.match {
				caps.RestartInputHash = fmt.Sprintf("%x", sha256.Sum256([]byte(h.fh.sentParams[0]["client_msg_id"].(string))))
			} else if tc.cause == proto.StopRestart {
				caps.RestartInputHash = fmt.Sprintf("%x", sha256.Sum256([]byte("turn-resume:old")))
			}
			h.fh.historyOK = true
			h.fh.historyRow = proto.Session{SessionID: "s1", Status: proto.StatusIdle, Capabilities: caps}
			h.comp.Sweep(t.Context(), time.Now())
			want := 1
			if tc.match && tc.state == proto.ExecutionStopped && tc.cause == proto.StopUnknown {
				want++
			}
			if h.row().State != tc.want || h.sends() != want {
				t.Fatalf("state=%s sends=%d, want %s and %d", h.row().State, h.sends(), tc.want, want)
			}
			if want == 2 {
				deliveredContinuation(h)
				h.comp.Sweep(t.Context(), time.Now())
				if h.sends() != 2 || h.row().State != db.TurnNeedsManual {
					t.Fatal("reused a receipt for a different claim")
				}
			}
		})
	}
}
