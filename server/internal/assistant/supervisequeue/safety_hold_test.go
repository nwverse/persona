package supervisequeue

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestSafetyHoldTrackerLifecycle(t *testing.T) {
	var h SafetyHoldTracker
	refused := proto.Session{
		SessionID: "conv-1",
		Status:    proto.StatusDone,
		TurnError: "The model's safeguards flagged this request.",
	}

	if !h.Blocks(refused) {
		t.Fatal("expected refused idle session to block automatic deliveries")
	}
	if !h.IsHeld("conv-1") {
		t.Fatal("expected conv-1 to be marked held")
	}

	// Owner clicks "Resume updates": allows exactly one delivery attempt.
	h.AllowOnce("conv-1")
	if h.Blocks(refused) {
		t.Fatal("expected one-shot release to unblock the single delivery attempt")
	}
	if !h.ConsumeRelease("conv-1") {
		t.Fatal("expected ConsumeRelease to succeed once")
	}
	if h.ConsumeRelease("conv-1") {
		t.Fatal("expected second ConsumeRelease to return false")
	}
	// If the resumed attempt is refused again, it holds immediately with no loop.
	if !h.Blocks(refused) {
		t.Fatal("expected repeated refusal after consumed release to hold immediately")
	}

	// Working session (owner sent a message) is not blocked while running.
	working := refused
	working.Status = proto.StatusWorking
	if h.Blocks(working) {
		t.Fatal("working session must not be reported as refusal-blocked")
	}
	entered, left := h.Observe(working)
	if entered || left {
		t.Fatalf("working transition should neither enter nor leave hold: entered=%v left=%v", entered, left)
	}

	// Normal turn completion clears the hold.
	normal := proto.Session{SessionID: "conv-1", Status: proto.StatusDone, LastText: "All set."}
	entered, left = h.Observe(normal)
	if entered || !left {
		t.Fatalf("normal completion should leave hold: entered=%v left=%v", entered, left)
	}
	if h.IsHeld("conv-1") || h.Blocks(normal) {
		t.Fatal("expected normal completion to clear hold")
	}
}

func TestHoldForSessionAtSafetyRefusalDoesNotScheduleTimer(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	held := map[string]time.Duration{}
	refused := proto.Session{
		SessionID: "conv-1",
		Status:    proto.StatusDone,
		TurnError: "This request has been flagged for possible cybersecurity risk.",
	}
	if !HoldForSessionInto(held, "conv-1", &refused, false, false, now) {
		t.Fatal("expected non-supervision automatic relay to be held on safety refusal")
	}
	if !HoldForSessionInto(held, "conv-1", &refused, true, false, now) {
		t.Fatal("expected supervision relay to be held on safety refusal")
	}
	if wait, hasTimer := held["conv-1"]; hasTimer || wait != 0 {
		t.Fatalf("safety refusal hold must never schedule a timed retry: got %v", wait)
	}

	// Non-safety errors keep their existing behavior.
	for _, tc := range []struct {
		name string
		row  proto.Session
	}{
		{"rate_limit", proto.Session{SessionID: "conv-2", Status: proto.StatusDone, TurnError: "API Error: 429 too many requests", TurnErrorCode: proto.TurnErrorRateLimited}},
		{"overload", proto.Session{SessionID: "conv-3", Status: proto.StatusDone, TurnError: "API Error: 503 overloaded", TurnErrorKind: proto.TurnErrorTransient}},
		{"network", proto.Session{SessionID: "conv-4", Status: proto.StatusDone, TurnError: "connection reset by peer", TurnErrorKind: proto.TurnErrorTransient}},
		{"busy_idle", proto.Session{SessionID: "conv-5", Status: proto.StatusIdle, LastText: "ok"}},
	} {
		if HoldForSessionAt(&tc.row, false, false, now) {
			t.Fatalf("%s should not be held by safety refusal", tc.name)
		}
		if HoldForSessionAt(&tc.row, true, false, now) {
			t.Fatalf("%s supervision should not be held by safety refusal", tc.name)
		}
	}
}

func TestClearSetupNoticeCodePreservesOtherCodes(t *testing.T) {
	notified, added := MarkSetupNotice(nil, "conv-1", SafetyRefusalNoticeCode)
	if !added {
		t.Fatal("expected initial notice to be added")
	}
	notified, _ = MarkSetupNotice(notified, "conv-1", proto.CodeLauncherMissing)
	if _, dup := MarkSetupNotice(notified, "conv-1", SafetyRefusalNoticeCode); dup {
		t.Fatal("expected duplicate safety refusal notice to be suppressed")
	}
	next, cleared := ClearSetupNoticeCode(notified, "conv-1", SafetyRefusalNoticeCode)
	if !cleared {
		t.Fatal("expected safety refusal notice code to clear")
	}
	if SetupNoticeRecorded(next, "conv-1", SafetyRefusalNoticeCode) {
		t.Fatal("safety refusal code still present after clear")
	}
	if !SetupNoticeRecorded(next, "conv-1", proto.CodeLauncherMissing) {
		t.Fatal("unrelated setup code was lost")
	}
}

func TestSafetyHoldClaimRefundAndOwnerRelay(t *testing.T) {
	var h SafetyHoldTracker
	refused := proto.Session{
		SessionID: "conv-1",
		Status:    proto.StatusDone,
		TurnError: "The model's safeguards flagged this request.",
	}
	if blocked, claimed := h.ClaimRelease(refused); !blocked || claimed {
		t.Fatalf("without release: blocked=%v claimed=%v, want true/false", blocked, claimed)
	}
	h.AllowOnce("conv-1")
	if blocked, claimed := h.ClaimRelease(refused); blocked || !claimed {
		t.Fatalf("with AllowOnce: blocked=%v claimed=%v, want false/true", blocked, claimed)
	}
	// Pre-write / unsent failure refunds the credit so the Resume click is not wasted.
	h.RefundRelease("conv-1")
	if blocked, claimed := h.ClaimRelease(refused); blocked || !claimed {
		t.Fatalf("after RefundRelease: blocked=%v claimed=%v, want false/true", blocked, claimed)
	}
	if blocked, claimed := h.ClaimRelease(refused); !blocked || claimed {
		t.Fatalf("after second claim: blocked=%v claimed=%v, want true/false", blocked, claimed)
	}
	// Recovered row clears held mark immediately without needing Assistant flag.
	normal := proto.Session{SessionID: "conv-1", Status: proto.StatusDone, LastText: "ok"}
	if h.Blocks(normal) || h.IsHeld("conv-1") {
		t.Fatal("settled non-refused row must immediately clear held state")
	}
	// Owner relay classification.
	if !IsOwnerRelay("ask_answer", "todo_1", "approval-result-", "ask_answer", true, false) {
		t.Fatal("owner answer must bypass safety hold")
	}
	if !IsOwnerRelay("conversation_send", "conv-main", "approval-result-", "ask_answer", false, true) {
		t.Fatal("quoted owner words must bypass safety hold")
	}
	if !IsOwnerRelay("ask_answer", "approval-result-1", "approval-result-", "ask_answer", false, false) {
		t.Fatal("durable approval result must bypass safety hold")
	}
	if IsOwnerRelay("task_notice", "todo_1", "approval-result-", "ask_answer", false, false) {
		t.Fatal("automatic notice must not bypass safety hold")
	}
}

// Property test (server/REVIEW.md): any sequence of refusal observations, owner single-attempt releases,
// consumes, working turns, normal completions, and explicit clears preserves the single-attempt invariant
// (at most one delivery per AllowOnce) and never holds a non-refused or working session.
func TestSafetyHoldTrackerProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var h SafetyHoldTracker
		const conv = "conv-prop"
		refused := proto.Session{
			SessionID: conv,
			Status:    proto.StatusDone,
			TurnError: "The model's safeguards flagged this request.",
		}
		normal := proto.Session{SessionID: conv, Status: proto.StatusDone, LastText: "ok"}
		working := proto.Session{SessionID: conv, Status: proto.StatusWorking, TurnError: refused.TurnError}

		expectedCredits := 0
		steps := rapid.IntRange(1, 40).Draw(t, "steps")
		for range steps {
			op := rapid.IntRange(0, 6).Draw(t, "op")
			switch op {
			case 0: // observe refusal
				h.Observe(refused)
				if got := h.Blocks(refused); got != (expectedCredits == 0) {
					t.Fatalf("after observe refusal: Blocks=%v, want %v (credits=%d)", got, expectedCredits == 0, expectedCredits)
				}
			case 1: // observe working
				h.Observe(working)
				if h.Blocks(working) {
					t.Fatal("working session must never be blocked")
				}
			case 2: // observe normal completion
				h.Observe(normal)
				expectedCredits = 0
				if h.IsHeld(conv) || h.Blocks(normal) {
					t.Fatal("normal completion must clear hold")
				}
			case 3: // owner Resume updates (AllowOnce)
				h.AllowOnce(conv)
				expectedCredits = 1
				if h.Blocks(refused) {
					t.Fatal("AllowOnce must unblock one delivery attempt")
				}
			case 4: // consume single-attempt credit
				got := h.ConsumeRelease(conv)
				if got != (expectedCredits > 0) {
					t.Fatalf("ConsumeRelease=%v, want %v", got, expectedCredits > 0)
				}
				expectedCredits = 0
				if !h.Blocks(refused) {
					t.Fatal("after consuming single-attempt credit, refused session must block again")
				}
			case 5: // explicit clear (rewind / clear context / segment replace)
				h.Clear(conv)
				expectedCredits = 0
				if h.IsHeld(conv) {
					t.Fatal("Clear must leave conv unheld")
				}
			case 6: // SetupTracker.Unavailable agrees with SafetyHold
				var st SetupTracker
				if h.IsHeld(conv) {
					st.SafetyHold().Observe(refused)
					if !st.Unavailable(conv) {
						t.Fatal("SetupTracker.Unavailable must reflect held refusal")
					}
				}
			}
		}
	})
}
