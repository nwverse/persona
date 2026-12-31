package turnresume

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

// compactedAt lists the session idle with its latest compaction around the turn's admission, which it returns.
func (h *resumeHarness) compactedAt() time.Time {
	at := h.row().CreatedAt
	start, finish := at.Add(-time.Millisecond), at.Add(time.Millisecond)
	h.fh.historyOK = true
	h.fh.historyRow = proto.Session{SessionID: "s1", Status: proto.StatusIdle,
		Compaction: &proto.Compaction{State: proto.CompactionDone, StartedAt: start, FinishedAt: &finish}}
	return at
}

// addEndAt adds an end mark written at.
func (h *resumeHarness) addEndAt(at time.Time) {
	h.addContinuationParts([]string{"end"})
	h.fh.items[len(h.fh.items)-1].TS = at
}

// An end mark that a compaction wrote ends a continuation no more than it ends the owner's own segment.
func TestContinuationCompactionEnd(t *testing.T) {
	type marks struct{ inside, before, after func() }
	for _, tc := range []struct {
		name    string
		build   func(*resumeHarness, marks)
		state   string
		sends   int
		notices int
	}{
		{"inside", func(h *resumeHarness, m marks) { h.addDone("notify", "accepted"); m.inside() }, db.TurnResuming, 2, 0},
		{"before the compaction", func(h *resumeHarness, m marks) { h.addDone("notify", "accepted"); m.before() }, db.TurnDone, 1, 0},
		{"after the compaction", func(h *resumeHarness, m marks) { h.addDone("notify", "accepted"); m.after() }, db.TurnDone, 1, 0},
		{"ended, then compacted", func(h *resumeHarness, m marks) { h.addDone("notify", "accepted"); m.before(); m.inside() }, db.TurnDone, 1, 0},
		{"several marks", func(h *resumeHarness, m marks) { h.addDone("notify", "accepted"); m.inside(); m.inside() }, db.TurnResuming, 2, 0},
		// The row keeps the latest compaction only. Work after an earlier one takes its mark back.
		{"compacted twice", func(h *resumeHarness, m marks) { h.addDone("notify"); m.before(); h.addDone("accepted"); m.inside() }, db.TurnResuming, 2, 0},
		{"still compacting", func(h *resumeHarness, m marks) {
			h.fh.historyRow.Compaction.State, h.fh.historyRow.Compaction.FinishedAt = proto.CompactionRunning, nil
			h.addDone("notify", "accepted")
			m.inside()
		}, db.TurnResuming, 2, 0},
		{"stopped by the user", func(h *resumeHarness, m marks) {
			h.addDone("notify", "accepted")
			m.inside()
			h.fh.execution.StopCause, h.fh.historyRow.Capabilities = proto.StopUser, &proto.SessionCapabilities{StopCause: proto.StopUser}
		}, db.TurnCancelled, 1, 0},
		{"answered", func(h *resumeHarness, m marks) { h.addContinuationParts([]string{"answer"}); m.inside() }, db.TurnDone, 1, 0},
		{"open question", func(h *resumeHarness, m marks) { h.addDone("open question", "accepted"); m.inside() }, db.TurnDone, 1, 0},
		{"unfinished write", func(h *resumeHarness, m marks) { h.addDone("notify"); h.addCutCall("Write"); m.inside() }, db.TurnNeedsManual, 1, 1},
		{"late result", func(h *resumeHarness, m marks) {
			h.addDone("notify")
			h.addCutCall("Write")
			call := h.fh.items[len(h.fh.items)-1]
			m.inside()
			h.fh.items = append(h.fh.items, proto.Item{ID: "late", Seq: call.Seq + 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: call.ToolUseID, Text: "ok"})
		}, db.TurnResuming, 2, 0},
	} {
		for _, endFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/end event first %v", tc.name, endFirst), func(t *testing.T) {
				h := newResumeHarness()
				h.fh.execution.StopCause = proto.StopRestart
				h.restartAfterSteps(t.Context(), false)
				deliveredContinuation(h)
				at := h.compactedAt()
				mark := func(d time.Duration) func() { return func() { h.addEndAt(at.Add(d)) } }
				tc.build(h, marks{mark(0), mark(-time.Second), mark(time.Second)})
				if endFirst {
					h.comp.SettleLedger(t.Context(), "m1", h.fh.historyRow)
				}
				h.restartAfterSteps(t.Context(), false)
				h.settled(t, tc.state, tc.sends, tc.notices)
			})
		}
	}
}

// The same mark in an earlier continuation, read while a later one is interrupted, up to the limit of attempts.
func TestEarlierContinuationCompactionEnd(t *testing.T) {
	for _, inside := range []bool{true, false} {
		t.Run(fmt.Sprintf("inside %v", inside), func(t *testing.T) {
			h := newResumeHarness()
			h.fh.execution.StopCause = proto.StopRestart
			h.restartAfterSteps(t.Context(), false)
			deliveredContinuation(h)
			h.restartAfterSteps(t.Context(), false)
			at := h.compactedAt()
			if !inside {
				at = at.Add(time.Second)
			}
			h.addDone("notify", "accepted")
			h.addEndAt(at)
			deliveredContinuation(h)
			h.addDone("accepted")
			h.restartAfterSteps(t.Context(), false)
			if !inside {
				h.settled(t, db.TurnDone, 2, 0)
				return
			}
			h.settled(t, db.TurnResuming, 3, 0)
			deliveredContinuation(h)
			h.restartAfterSteps(t.Context(), false)
			h.settled(t, db.TurnNeedsManual, 3, 1)
		})
	}
}

// The end event can carry the compaction before the listed row does. A continuation that goes on after the compaction
// is neither settled nor reported as ended without an answer.
func TestEndEventDuringContinuationCompaction(t *testing.T) {
	for _, steps := range [][]string{{"notify", "accepted"}, {"read"}} {
		t.Run(fmt.Sprint(steps), func(t *testing.T) {
			h := newResumeHarness()
			h.fh.execution.StopCause = proto.StopRestart
			h.restartAfterSteps(t.Context(), false)
			deliveredContinuation(h)
			h.addDone(steps...)
			h.addEndAt(h.compactedAt())
			end := h.fh.historyRow
			h.fh.historyRow.Compaction = nil
			h.comp.SettleLedger(t.Context(), "m1", end)
			h.settled(t, db.TurnResuming, 1, 0)
		})
	}
}

// A compaction's mark behind the interruption is upkeep, not a sign that someone stopped the turn.
func TestCompactionEndBehindInterruption(t *testing.T) {
	for _, inside := range []bool{true, false} {
		t.Run(fmt.Sprintf("inside %v", inside), func(t *testing.T) {
			h := newResumeHarness()
			h.fh.execution.StopCause = proto.StopRestart
			at := h.compactedAt()
			if !inside {
				at = at.Add(time.Second)
			}
			seq := h.fh.items[len(h.fh.items)-1].Seq + 1
			h.fh.items = append(h.fh.items, proto.Item{ID: "cut", Seq: seq, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
			h.addEndAt(at)
			h.restartAfterSteps(t.Context(), false)
			if inside {
				h.settled(t, db.TurnResuming, 1, 0)
				return
			}
			h.settled(t, db.TurnCancelled, 0, 0)
		})
	}
}

// TestRapidCompactionEndChangesNothing adds a compaction's marks anywhere in the owner's segment and in up to two
// continuations. The turn settles as it does without them, whichever of the scan and the end event comes first.
func TestRapidCompactionEndChangesNothing(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		part := rapid.SampledFrom([]string{"notify", "accepted", "open question", "conclusion card", "answer", "work", "narration", "thinking", "end", "error", "cut read", "cut write", "mark"})
		rounds := rapid.SliceOfN(rapid.SliceOfN(part, 0, 5), 1, 3).Draw(t, "rounds")
		endFirst := rapid.Bool().Draw(t, "end event first")
		cause := rapid.SampledFrom([]proto.StopCause{proto.StopRestart, proto.StopRestart, proto.StopUnknown, proto.StopUser}).Draw(t, "last stop")
		run := func(marks bool) string {
			h := newResumeHarness()
			at, ctx := h.compactedAt(), context.Background()
			h.fh.execution.StopCause = proto.StopRestart
			for i, parts := range rounds {
				if i > 0 {
					if h.sends() != i {
						break
					}
					deliveredContinuation(h)
				}
				for _, p := range parts {
					switch p {
					case "mark":
						if marks {
							h.addEndAt(at)
						}
					case "error":
						h.addContinuationParts([]string{"answer"})
						last := &h.fh.items[len(h.fh.items)-1]
						last.Text, last.IsError = "API Error: 500 upstream reset", true
					case "cut read":
						h.addCutCall("Read")
					case "cut write":
						h.addCutCall("Write")
					case "notify", "accepted", "open question", "conclusion card":
						h.addDone(p)
					default:
						h.addContinuationParts([]string{p})
					}
				}
				if i == len(rounds)-1 {
					h.fh.execution.StopCause = cause
				}
				if endFirst {
					h.comp.SettleLedger(ctx, "m1", h.fh.historyRow)
				}
				h.restartAfterSteps(ctx, false)
			}
			return fmt.Sprintf("state=%s sends=%d notices=%d reason=%q", h.row().State, h.sends(), len(h.fh.restartNotices), h.row().Reason)
		}
		if with, without := run(true), run(false); with != without {
			t.Fatalf("rounds %v: with the marks %s, without %s", rounds, with, without)
		}
	})
}

// addNamedEnd adds the end that a runtime of source writes at for the turn of the latest input.
func (h *resumeHarness) addNamedEnd(source string, at time.Time) {
	input := ""
	for _, it := range h.fh.items {
		if it.Role == "user" && it.ToolUseID == "" {
			input = it.ID
		}
	}
	h.addEndAt(at)
	h.fh.items[len(h.fh.items)-1].TurnDuration = &proto.TurnDuration{Source: source, UserItemID: input}
}

// A turn that ended by itself while its session was compacted is finished, in the owner's own segment and in the
// current or an earlier continuation, whichever of the scan and the end event comes first.
func TestNamedEndInsideCompaction(t *testing.T) {
	for _, source := range []string{"agy_turn_end", "codex_task_complete"} {
		for _, compaction := range []string{"finished", "start", "finish", "running", "running since nobody knows when"} {
			for sends, segment := range []string{"owner", "continuation", "earlier continuation"} {
				for _, endFirst := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/%s/end event first %v", source, compaction, segment, endFirst), func(t *testing.T) {
						h := newResumeHarness()
						h.fh.execution.StopCause = proto.StopRestart
						for range sends {
							h.restartAfterSteps(t.Context(), false)
							if h.sends() == 1 || segment == "continuation" {
								deliveredContinuation(h)
							}
						}
						at := h.compactedAt()
						c := h.fh.historyRow.Compaction
						switch compaction {
						case "start":
							at = c.StartedAt
						case "finish":
							at = *c.FinishedAt
						case "running":
							c.State, c.FinishedAt = proto.CompactionRunning, nil
						case "running since nobody knows when":
							at, *c = time.Time{}, proto.Compaction{State: proto.CompactionRunning}
						}
						h.addDone("notify", "accepted")
						h.addNamedEnd(source, at)
						if segment == "earlier continuation" {
							deliveredContinuation(h)
							h.addDone("accepted")
						}
						if endFirst {
							h.comp.SettleLedger(t.Context(), "m1", h.fh.historyRow)
						}
						h.restartAfterSteps(t.Context(), false)
						h.settled(t, db.TurnDone, sends, 0)
					})
				}
			}
		}
	}
}

// The ends that these runtimes write for a compaction itself still end nothing.
func TestCompactionOwnEndByRuntime(t *testing.T) {
	for _, tc := range []struct {
		source, notice string
		named          bool
	}{
		{"agy_turn_end", transcript.CompactNotice, false},
		{"codex_task_complete", transcript.CompactedNotice, false},
		{"claude_turn_duration", transcript.CompactedNotice, false},
		{"agy_turn_end", transcript.CompactedNotice, true}, // its export lacks the command
	} {
		for _, continued := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/named %v/in a continuation %v", tc.source, tc.named, continued), func(t *testing.T) {
				h := newResumeHarness()
				h.fh.execution.StopCause = proto.StopRestart
				sends := 1
				if continued {
					h.restartAfterSteps(t.Context(), false)
					deliveredContinuation(h)
					sends = 2
				}
				h.addDone("notify", "accepted")
				seq := h.fh.items[len(h.fh.items)-1].Seq + 1
				h.fh.items = append(h.fh.items, proto.Item{ID: "compaction", Seq: seq, Role: "system", Kind: proto.KindNotice, Text: tc.notice})
				h.addNamedEnd(tc.source, h.compactedAt())
				if !tc.named {
					h.fh.items[len(h.fh.items)-1].TurnDuration.UserItemID = ""
				}
				h.restartAfterSteps(t.Context(), false)
				h.settled(t, db.TurnResuming, sends, 0)
			})
		}
	}
}
