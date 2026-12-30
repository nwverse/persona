package agentdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Another Agent may take the answer of a stopped one only when it is known that nothing of its resume runs or still may.
// A node writes "delivered none" into each of its refusals, so that alone is not enough.
func TestNothingResumed(t *testing.T) {
	const none = `{"delivered":"none"}`
	refused := func(code, data string) error {
		return fmt.Errorf("could not resume it: %w", &rpc.Error{Code: code, Message: "no", Data: json.RawMessage(data)})
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"launcher missing", refused(proto.CodeLauncherMissing, none), true},
		{"nothing of it is there", refused(proto.CodeResumeUnknown, none), true},
		{"the node may not resume it", refused("resume_not_allowed", none), true},
		{"an earlier resume may still be starting", refused("resume_not_allowed", `{"delivered":"none","retryable":true}`), false},
		{"delivery unknown", refused(proto.CodeLauncherMissing, `{"delivered":"unknown"}`), false},
		{"delivery not said", refused(proto.CodeLauncherMissing, ``), false},
		{"its tab is kept", refused(proto.CodeLauncherMissing, `{"delivered":"none","pane":"w1:p9"}`), false},
		{"its tab is kept for a while", refused(proto.CodeLauncherMissing, `{"delivered":"none","kept_until":"2026-12-25T10:00:00Z"}`), false},
		{"the program was started", refused(proto.CodeAgentStartStalled, none), false},
		{"Codex stands at its sign-in screen", refused(proto.CodeCodexNotLoggedIn, none), false},
		{"the terminal was opened", refused(proto.CodeAgyStartTimeout, none), false},
		{"it ran and exited", refused("launcher_failed", none), false},
		{"goes on once the shell's question is answered", refused(proto.CodeShellWaiting, none), false},
		{"something runs in the folder", refused(proto.CodeWorkspaceStartInFlight, none), false},
		{"unknown outcome", refused(proto.CodeStartOutcomeUnknown, none), false},
		{"no code from the node", refused("", none), false},
		{"no code", errors.New("launcher is unavailable"), false},
		{"the hub did not ask for it", MarkResumePreflight(errors.New("the user stopped it")), true},
		{"nothing went wrong", nil, false},
	} {
		if got := NothingResumed(tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// While the new Agent starts, nothing about the old one's send permits another: not evidence that it never arrived
// either. What the start ended with decides where the answer goes.
func TestAnswerPassedToASuccessor(t *testing.T) {
	saved := 0
	var r decisionAnswerReceipt
	fresh := func() context.Context {
		r = decisionAnswerReceipt{Delivery: "pending", UpdatedAt: time.Now(), ProbeMachine: "box", ProbeSession: "s1", ProbeID: "msg-1", NeedsReconcile: true,
			SuccessorRuntime: "claude", HandbackReason: "resume_not_allowed", ProbePhase: proto.SessionDeliveryRejected, Resume: decisionResume{Required: true, Entity: "s1"}}
		saved = 0
		return ForSuccessor(r.WithProbe(context.Background(), func(_, _ *DecisionAnswerReceipt) error { saved++; return nil }))
	}
	// Another Agent's start, with the same receipt in its context.
	fresh()
	was := r
	if err := PassToSuccessor(r.WithProbe(context.Background(), func(_, _ *DecisionAnswerReceipt) error { saved++; return nil })); err != nil || saved != 0 || r != was {
		t.Fatalf("a start that is not the successor's took the answer (%v, saved %d): %+v", err, saved, r)
	}
	ctx := fresh()
	if err := PassToSuccessor(ctx); err != nil || saved != 1 || r.HandbackPending() {
		t.Fatalf("still the supervisor's (%v, saved %d): %+v", err, saved, r)
	}
	for _, echo := range []proto.SessionEchoState{proto.EchoKnownUnseen, proto.EchoUnknown} {
		confirmed, retry := r.Observation(context.Background(), func(_ context.Context, _, _ string, _, out any) error {
			out.(*proto.SessionEchoStatus).State = echo
			return nil
		})
		if confirmed || retry {
			t.Fatalf("%s: confirmed %v, sent again %v", echo, confirmed, retry)
		}
	}
	none := json.RawMessage(`{"delivered":"none"}`)
	refused := &rpc.Error{Code: proto.CodeLauncherMissing, Message: "claude is not there", Data: none}
	dialog := &rpc.Error{Code: proto.CodeAgentStartStalled, Message: "a dialog", Data: none}
	stopped := []proto.Session{{MachineID: "box", SessionID: "s1", Status: proto.StatusOffline}, {MachineID: "box", SessionID: "s2", Status: proto.StatusIdle}}
	for _, tc := range []struct {
		name         string
		left, unsure bool
		err          error
		reason       string
	}{
		{"refused before anything ran", true, false, refused, "claude is not there"},
		{"refused with its tab open", true, true, fmt.Errorf("look first: %w", dialog), "a dialog"},
		{"up, but its first message failed", true, true, &rpc.Error{Message: "send first message: timed out"}, "send first message: timed out"},
		{"no answer", true, true, context.DeadlineExceeded, "context deadline exceeded"},
		{"never asked for", false, false, errors.New("no launcher runs that engine"), "no launcher runs that engine"},
		{"never sent", true, false, rpc.NotSent(errors.New("the link is down")), "the link is down"},
		{"never sent, as the hub refused it itself", true, false, rpc.NotSent(&rpc.Error{Code: proto.CodeNodeOutdated, Message: "too old", Data: none}), "too old"},
		{"timed out before it was sent", true, false, fmt.Errorf("start: %w", rpc.ErrNotWritten), "start: rpc: request not written"},
		{"its computer is offline", true, false, &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"}, "offline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := fresh()
			if tc.left {
				if err := PassToSuccessor(ctx); err != nil {
					t.Fatal(err)
				}
			}
			unsure := StartUnsure(ctx, tc.err, !tc.unsure) // what the error says by itself does not count
			err := SuccessorStarted(ctx, tc.err)
			if unsure != tc.unsure || !errors.Is(err, tc.err) || errors.Is(err, ErrDecisionResumePending) != tc.unsure ||
				r.HandbackPending() == tc.unsure || r.LastError != tc.reason {
				t.Fatalf("unsure %v, err %v: %+v", unsure, err, r)
			}
			// Nobody may ever hear of an Agent that did come up: the supervisor is told to look for it, not for the message
			// at the old one.
			text, reason := "assistant-reports.decision_not_delivered", tc.reason
			if now := time.Now(); tc.unsure {
				text, reason = "assistant-reports.decision_with_new_agent", "claude: "+tc.reason
				for _, at := range []time.Duration{0, confirmAtRest - time.Minute, confirmAtRest} {
					if r.HandbackPending() {
						t.Fatalf("handed over too early, before %v", at)
					}
					if _, err := r.Overdue(stopped, now.Add(at), i18n.En, func(_, _ *DecisionAnswerReceipt) error { return nil }); err != nil {
						t.Fatal(err)
					}
				}
			}
			if cause := r.HandbackCause(i18n.En); cause == nil || cause.Error() != reason || HandoffText(cause) != text {
				t.Fatalf("the supervisor gets %v (%s), want %s: %+v", cause, HandoffText(cause), text, r)
			}
		})
	}
	ctx = fresh()
	if StartUnsure(ctx, nil, true) || SuccessorStarted(ctx, nil) != nil || saved != 0 {
		t.Fatalf("a new Agent that came up changed the receipt: %+v", r)
	}
	// The manager stopped while the new Agent started.
	if err := PassToSuccessor(ctx); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Duration{0, confirmMost} { // its computer cannot be asked
		if _, err := r.Overdue(nil, time.Now().Add(at), i18n.En, func(_, _ *DecisionAnswerReceipt) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if cause := r.HandbackCause(i18n.En); cause == nil || cause.Error() != "claude: "+i18n.T(i18n.En, "assistant-reports.answer_start_unheard") ||
		HandoffText(cause) != "assistant-reports.decision_with_new_agent" {
		t.Fatalf("the supervisor gets %v: %+v", cause, r)
	}
	// A newer round took its place meanwhile: it is followed the same way, and nothing of it stays once the task is over.
	if err := PassToSuccessor(fresh()); err != nil {
		t.Fatal(err)
	}
	unseen := func(_ context.Context, _, _ string, _, out any) error {
		out.(*proto.SessionEchoStatus).State = proto.EchoKnownUnseen
		return nil
	}
	if hand, late := r.Follow(context.Background(), unseen, stopped, time.Now(), i18n.En); hand != nil || late {
		t.Fatalf("handed over at once (%v), or arrived (%v): %+v", hand, late, r)
	}
	hand, late := r.Follow(context.Background(), unseen, stopped, time.Now().Add(confirmAtRest), i18n.En)
	if hand == nil || late || HandoffText(hand) != "assistant-reports.decision_with_new_agent" || r.Delivery != "none" {
		t.Fatalf("the supervisor gets %v (arrived %v): %+v", hand, late, r)
	}
	if over := r.Over(hand); over.Delivery != "" {
		t.Fatalf("told as known, though nobody can say: %+v", over)
	}
	if err := SuccessorStarted(context.Background(), refused); !errors.Is(err, refused) || StartUnsure(context.Background(), refused, false) ||
		!StartUnsure(context.Background(), refused, true) {
		t.Fatalf("without a decision: %v", err)
	}
}
