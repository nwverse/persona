package turnfsm_test

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
)

// TestAgyTurnEvidence_FenceIdempotent is property/contrast #8. It pins the
// pure extraction of the NativeTurnVerified fence in server/internal/node/agyturn.go
// (the conjunction at applyAgyTurnEvidence and the Working/Done verdict) and
// proves the decision is idempotent: the same evidence always yields the same
// answer across repeated evaluations, as a projection must.
func TestAgyTurnEvidence_FenceIdempotent(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()

	// A fence that satisfies every production clause (agyturn.go:63-65).
	validFence := func() turnfsm.EvidenceFence {
		return turnfsm.EvidenceFence{
			Conversation:       "conv-1",
			ReportConversation: "conv-1",
			InputDigest:        "digest-1",
			ReportDigest:       "digest-1",
			InputSeq:           3,
			InputAt:            base,
			ReportAt:           base.Add(2 * time.Second),
			InvocationSteps:    5,
			LastSeq:            9,
		}
	}

	// Each production clause, when violated, must reject the fence.
	t.Run("clause_violations_reject", func(t *testing.T) {
		cases := map[string]func(turnfsm.EvidenceFence) turnfsm.EvidenceFence{
			"conversation_mismatch": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.ReportConversation = "other"
				return f
			},
			"empty_input_digest": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.InputDigest = ""
				return f
			},
			"digest_mismatch": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.ReportDigest = "different"
				return f
			},
			"zero_input_seq": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.InputSeq = 0
				return f
			},
			"zero_input_at": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.InputAt = time.Time{}
				return f
			},
			"input_after_report": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.InputAt = f.ReportAt.Add(time.Second)
				return f
			},
			"invocation_before_input": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.InvocationSteps = f.InputSeq - 1
				return f
			},
			"invocation_after_last_seq": func(f turnfsm.EvidenceFence) turnfsm.EvidenceFence {
				f.InvocationSteps = f.LastSeq + 1
				return f
			},
		}
		for name, mutate := range cases {
			t.Run(name, func(t *testing.T) {
				if mutate(validFence()).Accepts() {
					t.Fatalf("clause violation %s must reject the fence", name)
				}
			})
		}
		if !validFence().Accepts() {
			t.Fatal("the baseline fence must accept")
		}
	})

	// Contrast rows mirror the Working/Done verdict expressions in
	// agyturn.go:68-74 exactly.
	t.Run("verdict_parity", func(t *testing.T) {
		workingOK := turnfsm.NativeVerdictInput{
			Fence: validFence(), Status: turnfsm.NativeStatusWorking,
			Event: turnfsm.NativeEventPreInvocation, FinalSeq: 4, CancelledSeq: 2,
		}
		if !turnfsm.NativeTurnVerified(workingOK) {
			t.Fatal("Working PreInvocation within invocation ceiling must verify")
		}
		doneOK := turnfsm.NativeVerdictInput{
			Fence: validFence(), Status: turnfsm.NativeStatusDone,
			Event: turnfsm.NativeEventStop, ReportSettled: true,
			FinalSeq: 7, ReplyAt: base.Add(time.Second),
		}
		if !turnfsm.NativeTurnVerified(doneOK) {
			t.Fatal("Done Stop settled with final past invocation and reply before report must verify")
		}

		bad := []struct {
			name string
			in   turnfsm.NativeVerdictInput
		}{
			{"working_wrong_event", func() turnfsm.NativeVerdictInput {
				in := workingOK
				in.Event = turnfsm.NativeEventStop
				return in
			}()},
			{"working_final_beyond_ceiling", func() turnfsm.NativeVerdictInput {
				in := workingOK
				in.FinalSeq = 6
				return in
			}()},
			{"working_cancelled_beyond_ceiling", func() turnfsm.NativeVerdictInput {
				in := workingOK
				in.CancelledSeq = 6
				return in
			}()},
			{"done_wrong_event", func() turnfsm.NativeVerdictInput {
				in := doneOK
				in.Event = turnfsm.NativeEventPreInvocation
				return in
			}()},
			{"done_not_settled", func() turnfsm.NativeVerdictInput {
				in := doneOK
				in.ReportSettled = false
				return in
			}()},
			{"done_final_not_past_invocation", func() turnfsm.NativeVerdictInput {
				in := doneOK
				in.FinalSeq = 5
				return in
			}()},
			{"done_reply_zero", func() turnfsm.NativeVerdictInput {
				in := doneOK
				in.ReplyAt = time.Time{}
				return in
			}()},
			{"done_reply_after_report", func() turnfsm.NativeVerdictInput {
				in := doneOK
				in.ReplyAt = in.Fence.ReportAt.Add(time.Second)
				return in
			}()},
			{"unknown_status", func() turnfsm.NativeVerdictInput {
				in := doneOK
				in.Status = "blocked"
				return in
			}()},
		}
		for _, tc := range bad {
			t.Run(tc.name, func(t *testing.T) {
				if turnfsm.NativeTurnVerified(tc.in) {
					t.Fatalf("%s must not verify", tc.name)
				}
			})
		}
	})

	// Rapid idempotency: random evidence, repeated evaluation is stable and a
	// rejected fence never verifies.
	rapid.Check(t, func(rt *rapid.T) {
		f := turnfsm.EvidenceFence{
			Conversation:       rapid.StringMatching(`c[0-9]`).Draw(rt, "conv"),
			ReportConversation: rapid.StringMatching(`c[0-9]`).Draw(rt, "report-conv"),
			InputDigest:        rapid.StringMatching(`d[0-9]`).Draw(rt, "in-digest"),
			ReportDigest:       rapid.StringMatching(`d[0-9]`).Draw(rt, "report-digest"),
			InputSeq:           rapid.IntRange(0, 10).Draw(rt, "input-seq"),
			InvocationSteps:    rapid.IntRange(0, 12).Draw(rt, "invocation"),
			LastSeq:            rapid.IntRange(0, 15).Draw(rt, "last-seq"),
		}
		offset := rapid.IntRange(-3, 3).Draw(rt, "time-offset")
		f.InputAt = base
		f.ReportAt = base.Add(time.Duration(offset) * time.Second)
		if rapid.Bool().Draw(rt, "zero-input-at") {
			f.InputAt = time.Time{}
		}

		in := turnfsm.NativeVerdictInput{
			Fence:         f,
			Status:        []string{turnfsm.NativeStatusWorking, turnfsm.NativeStatusDone}[rapid.IntRange(0, 1).Draw(rt, "status")],
			Event:         []string{turnfsm.NativeEventPreInvocation, turnfsm.NativeEventStop}[rapid.IntRange(0, 1).Draw(rt, "event")],
			ReportSettled: rapid.Bool().Draw(rt, "settled"),
			FinalSeq:      rapid.IntRange(0, 15).Draw(rt, "final"),
			CancelledSeq:  rapid.IntRange(0, 15).Draw(rt, "cancelled"),
			ReplyAt:       base.Add(time.Duration(rapid.IntRange(-2, 4).Draw(rt, "reply-offset")) * time.Second),
		}

		first := turnfsm.NativeTurnVerified(in)
		for i := 0; i < 5; i++ {
			if got := turnfsm.NativeTurnVerified(in); got != first {
				rt.Fatalf("verdict not idempotent at repeat %d: first=%v got=%v", i, first, got)
			}
		}
		if first && !f.Accepts() {
			rt.Fatal("a true verdict requires an accepted fence")
		}
	})
}
