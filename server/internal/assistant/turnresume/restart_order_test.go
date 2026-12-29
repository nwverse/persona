package turnresume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func handoff(name string) handoffStep {
	all := append(slices.Clone(handoffActions), handoffReviews...)
	return all[slices.IndexFunc(all, func(s handoffStep) bool { return s.name == name })]
}

// addCutCall adds a tool call that the transcript records no result for.
func (h *resumeHarness) addCutCall(tool string) {
	seq := h.fh.items[len(h.fh.items)-1].Seq + 1
	id := fmt.Sprintf("cut-%d", seq)
	h.fh.items = append(h.fh.items, proto.Item{ID: id, Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: tool,
		ToolInput: json.RawMessage(`{"verdict":"accepted"}`)})
}

func (h *resumeHarness) addDone(names ...string) {
	for _, name := range names {
		s := handoff(name)
		tool := s.tool
		if tool == "" {
			tool = "mcp__persona__task_review"
		}
		h.addCutCall(tool)
		use := &h.fh.items[len(h.fh.items)-1]
		if s.input != "" {
			use.ToolInput = json.RawMessage(s.input)
		}
		h.fh.items = append(h.fh.items, proto.Item{ID: use.ID + "-result", Seq: use.Seq + 1, Role: "user", Kind: proto.KindToolResult,
			ToolUseID: use.ToolUseID, Text: s.receipt, IsError: s.failed})
	}
}

func (h *resumeHarness) idleEnd(ctx context.Context) {
	h.comp.SettleLedger(ctx, "m1", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
}

// settled fails unless the turn rests in state after sends continuations and notices interruption notices.
func (h *resumeHarness) settled(t rapid.TB, state string, sends, notices int) {
	t.Helper()
	if h.row().State != state || h.sends() != sends || len(h.fh.restartNotices) != notices {
		t.Fatalf("want state=%s sends=%d notices=%d, got state=%s sends=%d notices=%d reason=%q",
			state, sends, notices, h.row().State, h.sends(), len(h.fh.restartNotices), h.row().Reason)
	}
}

// A call of an earlier continuation can be recorded only after the next one was claimed. One that may have
// taken effect without a result blocks another automatic continuation, as it does in the current one.
func TestLateUnfinishedCallOfEarlierContinuation(t *testing.T) {
	for _, tc := range []struct {
		tool   string
		answer bool
		safe   bool
	}{
		{"Write", true, false},
		{"Write", false, false},
		{"mcp__persona__task_review", true, false},
		{"Read", true, true},
	} {
		t.Run(fmt.Sprintf("%s/answered before %v", tc.tool, tc.answer), func(t *testing.T) {
			h := newResumeHarness()
			h.fh.execution.StopCause = proto.StopRestart
			h.restartAfterSteps(t.Context(), false)
			deliveredContinuation(h)
			h.restartAfterSteps(t.Context(), false)
			if tc.answer {
				h.addContinuationParts([]string{"answer"})
			}
			h.addCutCall(tc.tool)
			deliveredContinuation(h)
			h.restartAfterSteps(t.Context(), false)
			if tc.safe {
				h.settled(t, db.TurnResuming, 3, 0)
				return
			}
			h.settled(t, db.TurnNeedsManual, 2, 1)
		})
	}
	t.Run("result recorded behind the next prompt", func(t *testing.T) {
		h := newResumeHarness()
		h.fh.execution.StopCause = proto.StopRestart
		h.restartAfterSteps(t.Context(), false)
		deliveredContinuation(h)
		h.restartAfterSteps(t.Context(), false)
		h.addCutCall("Write")
		call := h.fh.items[len(h.fh.items)-1].ToolUseID
		deliveredContinuation(h)
		seq := h.fh.items[len(h.fh.items)-1].Seq + 1
		h.fh.items = append(h.fh.items, proto.Item{ID: "late", Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: call, Text: "ok"})
		h.restartAfterSteps(t.Context(), false)
		h.settled(t, db.TurnResuming, 3, 0)
	})
}

// The transcript records the end of the turn, so the scan settles it as its end event would.
func TestNaturalEndSeenByScanFirst(t *testing.T) {
	for _, review := range []string{"accepted", "rework by another model"} {
		for _, cause := range []proto.StopCause{proto.StopUnknown, proto.StopRestart} {
			t.Run(fmt.Sprintf("%s/cause %q", review, cause), func(t *testing.T) {
				h := newResumeHarness()
				h.addDone("notify", review)
				h.addContinuationParts([]string{"end"})
				h.fh.execution.StopCause = cause
				h.restartAfterSteps(t.Context(), false)
				h.idleEnd(t.Context())
				h.idleEnd(t.Context())
				h.settled(t, db.TurnDone, 0, 0)
			})
		}
	}
	t.Run("more work after the end", func(t *testing.T) {
		h := newResumeHarness()
		h.addDone("notify")
		h.addContinuationParts([]string{"end"})
		h.addDone("accepted")
		h.fh.execution.StopCause = proto.StopRestart
		h.restartAfterSteps(t.Context(), true)
		h.settled(t, db.TurnResuming, 1, 0)
	})
	t.Run("end written by a compaction", func(t *testing.T) {
		h := newResumeHarness()
		h.addDone("notify", "accepted")
		h.addContinuationParts([]string{"end"})
		at := h.row().CreatedAt
		h.fh.items[len(h.fh.items)-1].TS = at
		start, finish := at.Add(-1), at.Add(1)
		h.fh.historyOK = true
		h.fh.historyRow = proto.Session{SessionID: "s1", Status: proto.StatusIdle, Compaction: &proto.Compaction{StartedAt: start, FinishedAt: &finish}}
		h.fh.execution.StopCause = proto.StopRestart
		h.restartAfterSteps(t.Context(), false)
		h.settled(t, db.TurnResuming, 1, 0)
	})
	t.Run("the row lists it idle and the node knows no cause", func(t *testing.T) {
		h := newResumeHarness()
		h.addDone("notify", "accepted")
		h.fh.historyOK, h.fh.historyRow = true, proto.Session{SessionID: "s1", Status: proto.StatusIdle}
		h.restartAfterSteps(t.Context(), false)
		h.idleEnd(t.Context())
		h.settled(t, db.TurnDone, 0, 0)
	})
}

// A continuation that told the owner about progress and was cut off after an internal review goes on.
func TestContinuationInterruptedAfterProgress(t *testing.T) {
	for _, tc := range []struct {
		steps []string
		ended bool
		state string
		sends int
	}{
		{[]string{"notify", "accepted"}, false, db.TurnResuming, 2},
		{[]string{"notify", "rework by another model"}, false, db.TurnResuming, 2},
		{[]string{"notify", "accepted"}, true, db.TurnDone, 1},
		{[]string{"notify"}, false, db.TurnDone, 1},
		{[]string{"notify", "conclusion card"}, false, db.TurnDone, 1},
		{[]string{"open question", "accepted"}, false, db.TurnDone, 1},
	} {
		t.Run(fmt.Sprintf("%v/ended %v", tc.steps, tc.ended), func(t *testing.T) {
			h := newResumeHarness()
			h.fh.execution.StopCause = proto.StopRestart
			h.restartAfterSteps(t.Context(), false)
			deliveredContinuation(h)
			h.addDone(tc.steps...)
			if tc.ended {
				h.addContinuationParts([]string{"end"})
			}
			h.restartAfterSteps(t.Context(), false)
			h.settled(t, tc.state, tc.sends, 0)
		})
	}
}

// blindHost is a node that cannot answer for the session yet.
type blindHost struct {
	*rapidFenceHost
	answer string // empty: the call fails
	blind  bool
}

func (b *blindHost) ReadOnlyPhysical(ctx context.Context, m, method string, params any) (json.RawMessage, error) {
	if b.blind && method == "assistant.execution" {
		if b.answer == "" {
			return nil, errors.New("the node is away")
		}
		return json.RawMessage(b.answer), nil
	}
	return b.rapidFenceHost.ReadOnlyPhysical(ctx, m, method, params)
}

// An idle end that arrives before the node can tell how the session ended leaves the turn open.
func TestIdleEndBeforeNodeEvidence(t *testing.T) {
	for name, answer := range map[string]string{
		"running":  `{"state":"running","source":"native"}`,
		"starting": `{"state":"starting","source":"native"}`,
		"offline":  `{"state":"offline","source":"runtime"}`,
		"unknown":  `{"state":"unknown"}`,
		"empty":    `{}`,
		"broken":   `{`,
		"away":     "",
	} {
		t.Run(name, func(t *testing.T) {
			h := newResumeHarness()
			h.addDone("notify", "accepted")
			before := h.row().State
			node := &blindHost{rapidFenceHost: h.host, answer: answer, blind: true}
			h.comp = New(node, WithFinishRestart(h.fh.FinishRestart))
			h.idleEnd(t.Context())
			h.settled(t, before, 0, 0)
			node.blind = false
			h.fh.execution.StopCause = proto.StopRestart
			h.idleEnd(t.Context())
			h.restartAfterSteps(t.Context(), false)
			h.settled(t, db.TurnResuming, 1, 0)
		})
	}
}

// A question the owner has not answered outlives the read that the restart cut off behind it.
func TestOpenQuestionBeforeCutRead(t *testing.T) {
	for _, tc := range []struct {
		question string
		resume   bool
	}{{"open question", false}, {"decision", true}, {"answered question", true}, {"notify", true}} {
		for _, continued := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/in a continuation %v", tc.question, continued), func(t *testing.T) {
				h := newResumeHarness()
				h.fh.execution.StopCause = proto.StopRestart
				sends := 0
				if continued {
					h.restartAfterSteps(t.Context(), false)
					deliveredContinuation(h)
					sends = 1
				}
				h.addDone(tc.question)
				h.addCutCall("Read")
				h.restartAfterSteps(t.Context(), false)
				if tc.resume {
					h.settled(t, db.TurnResuming, sends+1, 0)
					return
				}
				h.settled(t, db.TurnDone, sends, 0)
			})
		}
	}
}

// TestRapidEndAndScanOrder interleaves end events, scans and the node's own reports. The outcome depends only on
// what the turn did, never on which of them came first or how often.
func TestRapidEndAndScanOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		turn := rapid.SampledFrom([]struct {
			name  string
			build func(*resumeHarness)
			sends int
		}{
			{"ended after an internal review", func(h *resumeHarness) { h.addDone("notify", "accepted"); h.addContinuationParts([]string{"end"}) }, 0},
			{"handed over", func(h *resumeHarness) { h.addDone("read", "conclusion card") }, 0},
			{"waits for the owner", func(h *resumeHarness) { h.addDone("open question"); h.addCutCall("Read") }, 0},
			{"answered", func(h *resumeHarness) { h.addDone("accepted"); h.addContinuationParts([]string{"answer"}) }, 0},
			{"cut off after an internal review", func(h *resumeHarness) { h.addDone("notify", "accepted") }, 1},
			{"cut off while reading", func(h *resumeHarness) { h.addDone("notify"); h.addCutCall("Read") }, 1},
		}).Draw(t, "turn")
		h := newResumeHarness()
		turn.build(h)
		ctx := context.Background()
		blind := proto.AssistantExecution{State: rapid.SampledFrom([]string{proto.ExecutionRunning, proto.ExecutionOffline, proto.ExecutionUnknown}).Draw(t, "node"), Source: "native"}
		if blind.State == proto.ExecutionOffline {
			blind.Source = "runtime"
		}
		gone := proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native", StopCause: proto.StopRestart}
		h.fh.execution = blind
		steps := rapid.SliceOfN(rapid.SampledFrom([]string{"end", "scan", "node"}), 0, 8).Draw(t, "steps")
		for _, step := range append(steps, "node", "end", "scan", "end", "scan") {
			switch step {
			case "end":
				h.idleEnd(ctx)
			case "scan":
				h.restartAfterSteps(ctx, false)
			case "node":
				h.fh.execution = gone
			}
		}
		want := db.TurnDone
		if turn.sends > 0 {
			want = db.TurnResuming
		}
		if h.row().State != want || h.sends() != turn.sends || h.fs.claimCalls != turn.sends {
			t.Fatalf("%s: want state=%s sends=%d, got state=%s sends=%d claims=%d", turn.name, want, turn.sends, h.row().State, h.sends(), h.fs.claimCalls)
		}
	})
}
