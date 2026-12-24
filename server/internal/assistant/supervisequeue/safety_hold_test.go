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
	if blocked, claimed := h.Claim(refused); blocked || !claimed {
		t.Fatalf("expected Claim to succeed once: blocked=%v claimed=%v", blocked, claimed)
	}
	if blocked, claimed := h.Claim(refused); !blocked || claimed {
		t.Fatalf("expected second Claim to block: blocked=%v claimed=%v", blocked, claimed)
	}
	if !h.Blocks(refused) {
		t.Fatal("expected repeated refusal after consumed release to hold immediately")
	}

	// Working session (owner sent a message) is not blocked while running.
	working := refused
	working.Status = proto.StatusWorking
	if h.Blocks(working) {
		t.Fatal("working session must not be reported as refusal-blocked")
	}
	entered, left := h.Update(working)
	if entered || left {
		t.Fatalf("working transition should neither enter nor leave hold: entered=%v left=%v", entered, left)
	}

	// Normal turn completion clears the hold.
	normal := proto.Session{SessionID: "conv-1", Status: proto.StatusDone, LastText: "All set."}
	entered, left = h.Update(normal)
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

func TestSafetyRefusalNoticeSurvivesDeliveryUntilNormalTurn(t *testing.T) {
	var st SetupTracker
	notified, added := MarkSetupNotice(nil, "conv-1", SafetyRefusalNoticeCode)
	if !added {
		t.Fatal("expected initial notice to be added")
	}
	notified, _ = MarkSetupNotice(notified, "conv-1", proto.CodeLauncherMissing)
	if _, dup := MarkSetupNotice(notified, "conv-1", SafetyRefusalNoticeCode); dup {
		t.Fatal("expected duplicate safety refusal notice to be suppressed")
	}
	// A delivery (e.g. Resume updates or owner answer) clears setup failure notices but preserves SafetyRefusalNoticeCode.
	afterDeliver, changed := st.Delivered(notified, "conv-1", false)
	if !changed {
		t.Fatal("expected launcher_missing to clear on delivery")
	}
	if SetupNoticeRecorded(afterDeliver, "conv-1", proto.CodeLauncherMissing) {
		t.Fatal("expected unrelated setup code to clear on delivery")
	}
	if !SetupNoticeRecorded(afterDeliver, "conv-1", SafetyRefusalNoticeCode) {
		t.Fatal("expected SafetyRefusalNoticeCode to survive delivery until a turn completes normally")
	}
	// Normal turn clears SafetyRefusalNoticeCode.
	cleared, ok := ClearSetupNoticeCodes(afterDeliver, []string{"conv-1"}, SafetyRefusalNoticeCode)
	if !ok || SetupNoticeRecorded(cleared, "conv-1", SafetyRefusalNoticeCode) {
		t.Fatalf("expected ClearSetupNoticeCodes to remove safety refusal notice, got %v", cleared)
	}
}

func TestSafetyHoldClaimAndRefund(t *testing.T) {
	var h SafetyHoldTracker
	refused := proto.Session{
		SessionID: "conv-1",
		Status:    proto.StatusDone,
		TurnError: "The model's safeguards flagged this request.",
	}
	if blocked, claimed := h.Claim(refused); !blocked || claimed {
		t.Fatalf("without release: blocked=%v claimed=%v, want true/false", blocked, claimed)
	}
	h.AllowOnce("conv-1")
	if blocked, claimed := h.Claim(refused); blocked || !claimed {
		t.Fatalf("with AllowOnce: blocked=%v claimed=%v, want false/true", blocked, claimed)
	}
	h.Refund("conv-1")
	if blocked, claimed := h.Claim(refused); blocked || !claimed {
		t.Fatalf("after Refund: blocked=%v claimed=%v, want false/true", blocked, claimed)
	}
	if blocked, claimed := h.Claim(refused); !blocked || claimed {
		t.Fatalf("after second claim: blocked=%v claimed=%v, want true/false", blocked, claimed)
	}
	normal := proto.Session{SessionID: "conv-1", Status: proto.StatusDone, LastText: "ok"}
	if h.Blocks(normal) || h.IsHeld("conv-1") {
		t.Fatal("settled non-refused row must immediately clear held state")
	}
}

// Property test: any sequence of refusal updates, owner single-attempt releases, claims, working turns, normal
// completions, and explicit clears preserves the single-attempt invariant (at most one claim per AllowOnce) and never
// holds a non-refused or working session.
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
			case 0:
				h.Update(refused)
				if got := h.Blocks(refused); got != (expectedCredits == 0) {
					t.Fatalf("after Update refused: Blocks=%v, want %v (credits=%d)", got, expectedCredits == 0, expectedCredits)
				}
			case 1:
				h.Update(working)
				if h.Blocks(working) {
					t.Fatal("working session must never be blocked")
				}
			case 2:
				h.Update(normal)
				expectedCredits = 0
				if h.IsHeld(conv) || h.Blocks(normal) {
					t.Fatal("normal completion must clear hold")
				}
			case 3:
				h.AllowOnce(conv)
				expectedCredits = 1
				if h.Blocks(refused) {
					t.Fatal("AllowOnce must unblock one delivery attempt")
				}
			case 4:
				blocked, claimed := h.Claim(refused)
				if claimed != (expectedCredits > 0) || blocked != (expectedCredits == 0) {
					t.Fatalf("Claim=(%v,%v), want (%v,%v)", blocked, claimed, expectedCredits == 0, expectedCredits > 0)
				}
				expectedCredits = 0
				if !h.Blocks(refused) {
					t.Fatal("after Claim, refused session must block again")
				}
			case 5:
				h.Clear(conv)
				expectedCredits = 0
				if h.IsHeld(conv) {
					t.Fatal("Clear must leave conv unheld")
				}
			case 6:
				var st SetupTracker
				if h.IsHeld(conv) {
					st.SafetyHold().Update(refused)
					if !st.Unavailable(conv) {
						t.Fatal("SetupTracker.Unavailable must reflect held refusal")
					}
				}
			}
		}
	})
}
