package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestA2AQueuedRequestDeliversOnNextIdleAfterRestart(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusWorking)
	task, err := s.a2aStart(t.Context(), st, cfg, parent, child, "busy-request", "", "Queued work.", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	if len(h.sentCalls()) != 0 || task.State != a2aSubmitted || task.Events[0].Delivery != a2aQueued || task.Events[0].WaitingSince.IsZero() {
		t.Fatalf("busy recipient did not retain queued input: %+v", task)
	}
	// Even an old request gets its next idle opportunity before timing out.
	task.Events[0].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
	if err := s.a2aSave(t.Context(), st, task); err != nil {
		t.Fatal(err)
	}
	restarted := New(Options{Hub: h, Store: func() Store { return st }})
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusDone)
	task = a2aProcessOne(t, restarted, st, cfg, task.ID)
	a2aProcessOne(t, restarted, st, cfg, task.ID)
	calls := h.sentCalls()
	if len(calls) != 1 || task.State != a2aWorking || task.Events[0].Delivery != a2aDelivered ||
		!strings.Contains(string(calls[0].Params), a2aDeliveryID(task.ID, 1)) {
		t.Fatalf("queued request did not deliver exactly once on idle: %+v, %+v", task, calls)
	}
}

func TestA2ARecipientClearsUndeliveredRequests(t *testing.T) {
	for _, state := range []string{a2aFailed, a2aComplete} {
		for _, queued := range []bool{false, true} {
			t.Run(state+"/queued="+map[bool]string{false: "false", true: "true"}[queued], func(t *testing.T) {
				s, h, st, cfg, parent, child := a2aFixture(t)
				ctx := t.Context()
				first, err := s.a2aStart(ctx, st, cfg, parent, child, "first", "", "First work.", true, nil)
				if err != nil {
					t.Fatal(err)
				}
				second, err := s.a2aStart(ctx, st, cfg, a2aCaller{Owner: "device:second-sender"}, child, "second", "", "Second work.", false, nil)
				if err != nil || second.State != a2aQueued {
					t.Fatalf("another sender was refused: %+v %v", second, err)
				}
				target := first
				if queued {
					target = second
				}
				args, _ := json.Marshal(a2aToolArgs{Task: target.ID, ID: "clear", State: "progress", Text: "Cannot receive this request."})
				result := s.a2aTool(ctx, child, "a2a_report", args)
				if !result.IsError || !strings.Contains(resultText(result), "report failed or completed to clear it") {
					t.Fatalf("queued progress lacks actionable error: %s", resultText(result))
				}
				args, _ = json.Marshal(a2aToolArgs{Task: target.ID, ID: "clear", State: state, Text: "Cleared by the recipient."})
				for range 2 {
					result = s.a2aTool(ctx, child, "a2a_report", args)
					if result.IsError {
						t.Fatalf("recipient cannot clear queued work idempotently: %s", resultText(result))
					}
				}
				got := a2aProcessOne(t, s, st, cfg, target.ID)
				if got.State != state || got.Events[0].Delivery != a2aDiscarded || len(h.sentCalls()) != 0 {
					t.Fatalf("cleared request was delivered or falsely receipted: %+v", got)
				}
				if queued {
					first, err = decodeA2A(st.A2AGet(ctx, first.ID))
					if err != nil || first.State != a2aSubmitted {
						t.Fatalf("clearing FIFO tail disturbed the head: %+v %v", first, err)
					}
				} else {
					second = a2aProcessOne(t, s, st, cfg, second.ID)
					if second.State != a2aWorking || len(h.sentCalls()) != 1 {
						t.Fatalf("recipient cleanup did not drain another sender: %+v", second)
					}
				}
			})
		}
	}
}

func TestA2ARepeatedBusyRequeuesFailAndReleaseNextSender(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	ctx := t.Context()
	first, err := s.a2aStart(ctx, st, cfg, parent, child, "stuck", "", "Stuck work.", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.sendErr = &rpc.Error{Code: "a2a_session_busy", Message: "private node output must not be persisted"}
	first = a2aProcessOne(t, s, st, cfg, first.ID)
	if first.Events[0].Delivery != a2aQueued || first.Events[0].DeliveryReason == "" {
		t.Fatalf("definite refusal lost its reason: %+v", first)
	}
	since := first.Events[0].WaitingSince
	first = a2aProcessOne(t, s, st, cfg, first.ID)
	if !first.Events[0].WaitingSince.Equal(since) {
		t.Fatal("busy retry reset the delivery deadline")
	}
	first.Events[0].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
	first.Events[0].At = first.Events[0].WaitingSince
	if err := s.a2aSave(ctx, st, first); err != nil {
		t.Fatal(err)
	}
	view := first.view()
	meta := first.wire(nil, false).Metadata
	if view.WaitingSeconds < 600 || view.WaitingReason == "" || (meta["personaWaitingSeconds"].(int64) < view.WaitingSeconds || meta["personaWaitingSeconds"].(int64) > view.WaitingSeconds+1) || meta["personaWaitingReason"] != view.WaitingReason {
		t.Fatalf("sender lacks waiting age/reason: %+v, %+v", view, meta)
	}
	second, err := s.a2aStart(ctx, st, cfg, a2aCaller{Owner: "device:another-sender"}, child, "next", "", "Next work.", false, nil)
	if err != nil || second.State != a2aQueued {
		t.Fatalf("another sender was refused by the stuck task: %+v %v", second, err)
	}
	restarted := New(Options{Hub: h, Store: func() Store { return st }})
	first = a2aProcessOne(t, restarted, st, cfg, first.ID)
	last := first.Events[len(first.Events)-1]
	if first.State != a2aFailed || first.Events[0].Delivery != a2aDiscarded || last.Delivery != a2aQueued ||
		!strings.Contains(last.Text, "ten minutes") || !strings.Contains(last.Text, "node could not accept") || strings.Contains(last.Text, "private") {
		t.Fatalf("busy requeue did not fail with a safe, durable reason: %+v", first)
	}
	h.sendErr = nil
	second = a2aProcessOne(t, restarted, st, cfg, second.ID)
	if second.State != a2aWorking || second.Events[0].Delivery != a2aDelivered {
		t.Fatalf("failed head did not release next sender: %+v", second)
	}
	setStatus(h.fakeHub, parent.Ref.Machine, parent.Ref.Session, proto.StatusDone)
	first = a2aProcessOne(t, restarted, st, cfg, first.ID)
	if first.Events[len(first.Events)-1].Delivery != a2aDelivered {
		t.Fatal("failure reason did not reach the sending session")
	}
}

func TestA2AQueuedDeliveryTimesOutWhileRecipientRemainsBusy(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusWorking)
	task, err := s.a2aStart(t.Context(), st, cfg, parent, child, "busy", "", "Work.", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	task.Events[0].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
	if err := s.a2aSave(t.Context(), st, task); err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	if task.State != a2aFailed || len(h.sentCalls()) != 0 || !strings.Contains(task.Events[len(task.Events)-1].Text, "live and idle") {
		t.Fatalf("busy recipient left a queued task stuck forever: %+v", task)
	}
}

func TestA2AQueuedResultStillWaitsForOfflineSender(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	task, err := s.a2aStart(t.Context(), st, cfg, parent, child, "request", "", "Work.", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	task, err = s.a2aMutate(t.Context(), st, cfg, a2aSessionCaller(child), task.ID, func(task *a2aTask) (bool, error) {
		return a2aReport(task, child, "done", a2aComplete, "Result must survive the sender being away.")
	})
	if err != nil {
		t.Fatal(err)
	}
	i := len(task.Events) - 1
	task.Events[i].At = time.Now().Add(-time.Hour)
	task.Events[i].WaitingSince = task.Events[i].At
	if err := s.a2aSave(t.Context(), st, task); err != nil {
		t.Fatal(err)
	}
	setStatus(h.fakeHub, parent.Ref.Machine, parent.Ref.Session, proto.StatusOffline)
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	if task.Events[i].Delivery != a2aQueued || len(h.sentCalls()) != 1 {
		t.Fatalf("inbound timeout discarded a queued result: %+v", task)
	}
	setStatus(h.fakeHub, parent.Ref.Machine, parent.Ref.Session, proto.StatusDone)
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	if task.Events[i].Delivery != a2aDelivered || len(h.sentCalls()) != 2 {
		t.Fatalf("old queued result did not reach the recovered sender: %+v", task)
	}
}

func TestA2AIdleNotificationBypassesBusyPollLease(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusWorking)
	task, err := s.a2aStart(t.Context(), st, cfg, parent, child, "leased", "", "Deliver on idle.", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A worker checked the busy target and left its next check eight seconds
	// away. An idle notification must make it due without waiting out that lease.
	rows, err := st.A2AClaim(t.Context(), 1)
	if err != nil || len(rows) != 1 || rows[0].ID != task.ID {
		t.Fatalf("claim: %+v %v", rows, err)
	}
	if rows, err := st.A2AClaim(t.Context(), 1); err != nil || len(rows) != 0 {
		t.Fatalf("busy check lease not held: %+v %v", rows, err)
	}
	loopCtx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.a2aLoop(loopCtx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("A2A loop did not stop")
		}
	})
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusDone)
	s.a2aRecipientIdle(t.Context(), child)
	waitFor(t, "idle notification to bypass the eight-second lease", func() bool {
		current, err := decodeA2A(st.A2AGet(t.Context(), task.ID))
		if err != nil {
			t.Fatal(err)
		}
		return current.State == a2aWorking
	})
	if len(h.sentCalls()) != 1 {
		t.Fatalf("idle request was not delivered exactly once: %+v", h.sentCalls())
	}
}

func TestA2ASendToOfflineTargetStatesNoWakeAndTenMinuteTimeout(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	h.wakes = make(chan DeviceCall, 1)
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusOffline)
	h.sessions[child.Machine][0].Capabilities = &proto.SessionCapabilities{
		Send: true, Read: true, A2AWakeOnSend: true, StopCause: proto.StopIdle,
	}

	args, _ := json.Marshal(a2aToolArgs{a2aRef: child, ID: "offline-req", Text: "Please check this."})
	res := s.a2aTool(t.Context(), parent.Ref, "a2a_send", args)
	if res.IsError {
		t.Fatalf("a2a_send to offline target failed unexpectedly: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatalf("decode view: %v (%s)", err, resultText(res))
	}
	for _, want := range []string{"offline", "do not wake", "10 minutes"} {
		if !strings.Contains(view.WaitingReason, want) {
			t.Fatalf("waiting_reason = %q, want %q", view.WaitingReason, want)
		}
	}

	// A second queued task behind it in FIFO also reports the offline non-wake warning.
	args2, _ := json.Marshal(a2aToolArgs{a2aRef: child, ID: "offline-req-2", Text: "Second queued."})
	res2 := s.a2aTool(t.Context(), parent.Ref, "a2a_send", args2)
	if res2.IsError {
		t.Fatalf("second a2a_send failed: %s", resultText(res2))
	}
	var view2 a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res2)), &view2); err != nil {
		t.Fatalf("decode view2: %v", err)
	}
	if !view2.Queued || !strings.Contains(view2.WaitingReason, "FIFO") || !strings.Contains(view2.WaitingReason, "do not wake") || !strings.Contains(view2.WaitingReason, "10 minutes") {
		t.Fatalf("queued offline waiting_reason = %q, want FIFO + offline no-wake + 10 minutes", view2.WaitingReason)
	}

	// Processing must not wake the offline session; after 10 minutes it fails with the offline explanation.
	task := a2aProcessOne(t, s, st, cfg, view.ID)
	if len(h.sentCalls()) != 0 || len(h.wakes) != 0 {
		t.Fatalf("offline message triggered send/wake: sends=%+v wakes=%d", h.sentCalls(), len(h.wakes))
	}
	if task.State != a2aSubmitted || task.Events[0].Delivery != a2aQueued {
		t.Fatalf("unexpected task state while waiting: %+v", task)
	}
	task.Events[0].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
	if err := s.a2aSave(t.Context(), st, task); err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	last := task.Events[len(task.Events)-1]
	if task.State != a2aFailed || !strings.Contains(last.Text, "ten minutes") || !strings.Contains(last.Text, "offline") || !strings.Contains(last.Text, "do not wake") {
		t.Fatalf("expired offline task = %+v", task)
	}
}

func TestA2AOfflineReasonClearsWhenTargetReturnsAndAppliesToReplies(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	ctx := t.Context()

	// Start while offline, then target comes back online and busy -> reason reverts to generic live-and-idle.
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusOffline)
	task, err := s.a2aStart(ctx, st, cfg, parent, child, "recover-req", "", "Work.", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(task.view().WaitingReason, "do not wake") {
		t.Fatalf("initial waiting_reason = %q, want offline no-wake warning", task.view().WaitingReason)
	}
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusWorking)
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	if got := task.view().WaitingReason; got != "Waiting for the receiving session to become live and idle." {
		t.Fatalf("busy waiting_reason after return = %q, want generic live-and-idle reason", got)
	}

	// Deliver, transition to input_required, then target goes offline before reply.
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusIdle)
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	task, err = s.a2aMutate(ctx, st, cfg, a2aSessionCaller(child), task.ID, func(task *a2aTask) (bool, error) {
		return a2aReport(task, child, "need-input", a2aInput, "Which option?")
	})
	if err != nil {
		t.Fatal(err)
	}
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusOffline)
	replyArgs, _ := json.Marshal(a2aToolArgs{Task: task.ID, ID: "reply-offline", Text: "Use option A."})
	res := s.a2aTool(ctx, parent.Ref, "a2a_send", replyArgs)
	if res.IsError {
		t.Fatalf("reply to offline target failed: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatalf("decode reply view: %v", err)
	}
	if !strings.Contains(view.WaitingReason, "do not wake") || !strings.Contains(view.WaitingReason, "10 minutes") {
		t.Fatalf("reply waiting_reason = %q, want offline no-wake + 10 minutes", view.WaitingReason)
	}

	// Tool description mentions offline non-wake and 10-minute timeout in all languages.
	for _, lang := range []string{"", "zh-Hans", "en", "ja"} {
		desc := prompts.Tool("a2a_send", lang).Description
		if !strings.Contains(desc, "does not wake it if it is offline") || !strings.Contains(desc, "10 minutes") {
			t.Errorf("a2a_send/%q description missing offline non-wake / 10-minute guidance: %q", lang, desc)
		}
	}
}
