package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type laneTestHarness struct {
	d        *Devices
	m        *Machine
	mu       sync.Mutex
	handlers map[string]func(ctx context.Context, params json.RawMessage) (any, error)
}

func startLaneTestHarness(t *testing.T) *laneTestHarness {
	t.Helper()
	host := &fakeHost{}
	d := New(Options{Hub: host, Store: newMemStore()})
	caps := append(slices.Clone(nodeproto.Required), nodeproto.SessionRoutes, nodeproto.SessionRouteLeases, nodeproto.SessionRouteFencing)

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	mgrPeer := rpc.New("m", c2sW)
	nodePeer := rpc.New("n", s2cW)

	h := &laneTestHarness{
		d:        d,
		handlers: map[string]func(ctx context.Context, params json.RawMessage) (any, error){},
	}
	nodePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		h.mu.Lock()
		fn := h.handlers[method]
		h.mu.Unlock()
		if fn != nil {
			return fn(ctx, params)
		}
		return map[string]any{"ok": true}, nil
	}

	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	m.mu.Lock()
	m.peer = mgrPeer
	m.online = true
	m.info = proto.NodeInfo{Hostname: "box", Version: "dev", Protocol: nodeproto.Version, Capabilities: caps}
	m.mu.Unlock()
	mgrPeer.OnEvent = m.onEvent

	d.mu.Lock()
	d.byID["box"] = m
	d.entries = []*Machine{m}
	d.mu.Unlock()
	h.m = m

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = mgrPeer.Serve(ctx, s2cR) }()
	go func() { _ = nodePeer.Serve(ctx, c2sR) }()
	t.Cleanup(func() {
		cancel()
		_ = c2sW.Close()
		_ = s2cW.Close()
		_ = c2sR.Close()
		_ = s2cR.Close()
		mgrPeer.Close(nil)
		nodePeer.Close(nil)
	})
	return h
}

func (h *laneTestHarness) on(method string, fn func(ctx context.Context, params json.RawMessage) (any, error)) {
	h.mu.Lock()
	h.handlers[method] = fn
	h.mu.Unlock()
}

func TestSessionLanesMessageFIFOAndOneInFlight(t *testing.T) {
	h := startLaneTestHarness(t)

	send1Started := make(chan struct{})
	releaseSend1 := make(chan struct{})
	var mu sync.Mutex
	var order []string
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		order = append(order, p.Text)
		mu.Unlock()
		if p.Text == "first" {
			close(send1Started)
			<-releaseSend1
		}
		return map[string]any{"ok": true}, nil
	})

	err1 := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s1","text":"first","client_msg_id":"op-1"}`),
		})
		err1 <- err
	}()
	<-send1Started

	err2 := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s1","text":"second","client_msg_id":"op-2"}`),
		})
		err2 <- err
	}()

	// Duplicate op_id while op-1 is in flight is refused immediately with duplicate_op + delivered:"none".
	_, dupErr := h.d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "box",
		Method:    "session.send",
		Params:    json.RawMessage(`{"session_id":"s1","text":"first","client_msg_id":"op-1"}`),
	})
	var re *rpc.Error
	if !errors.As(dupErr, &re) || re.Code != proto.CodeDuplicateOp {
		t.Fatalf("duplicate in-flight op err = %v, want rpc.Error %s", dupErr, proto.CodeDuplicateOp)
	}
	var dupData struct {
		Delivered string `json:"delivered"`
	}
	if json.Unmarshal(re.Data, &dupData) != nil || dupData.Delivered != "none" {
		t.Fatalf("duplicate op data = %s, want delivered:none", string(re.Data))
	}

	close(releaseSend1)
	if err := <-err1; err != nil {
		t.Fatalf("send 1 failed: %v", err)
	}
	if err := <-err2; err != nil {
		t.Fatalf("send 2 failed: %v", err)
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("max concurrent message-lane sends = %d, want 1", maxInFlight.Load())
	}
	mu.Lock()
	gotOrder := slices.Clone(order)
	mu.Unlock()
	if !slices.Equal(gotOrder, []string{"first", "second"}) {
		t.Fatalf("message lane order = %v, want [first second]", gotOrder)
	}
}

func TestSessionLanesControlBypassesMessageAndChecksFreshness(t *testing.T) {
	h := startLaneTestHarness(t)

	sendStarted := make(chan struct{})
	releaseSend := make(chan struct{})
	var interruptCalls atomic.Int32
	var answerCalls atomic.Int32

	h.on("session.send", func(_ context.Context, _ json.RawMessage) (any, error) {
		close(sendStarted)
		<-releaseSend
		return map[string]any{"ok": true}, nil
	})
	h.on("session.interrupt", func(_ context.Context, _ json.RawMessage) (any, error) {
		interruptCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	h.on("codex.answer", func(_ context.Context, _ json.RawMessage) (any, error) {
		answerCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})

	// Put session s1 in working state with a pending interaction.
	pushSessions(t, h.m, proto.Session{
		SessionID:           "s1",
		Status:              proto.StatusWorking,
		PendingInteractions: 1,
	})

	sendDone := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s1","text":"long send"}`),
		})
		sendDone <- err
	}()
	<-sendStarted

	// Control lane (interrupt + answer) runs immediately while message lane is blocked!
	if _, err := h.d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "box",
		Method:    "session.interrupt",
		Params:    json.RawMessage(`{"session_id":"s1"}`),
	}); err != nil {
		t.Fatalf("interrupt while message in flight failed: %v", err)
	}
	if _, err := h.d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "box",
		Method:    "codex.answer",
		Params:    json.RawMessage(`{"session_id":"s1","id":"ix-1"}`),
	}); err != nil {
		t.Fatalf("first codex.answer failed: %v", err)
	}
	if interruptCalls.Load() != 1 || answerCalls.Load() != 1 {
		t.Fatalf("control calls = (interrupt=%d, answer=%d), want (1, 1)", interruptCalls.Load(), answerCalls.Load())
	}

	// Answering the already-settled interaction ix-1 again is refused locally before reaching the node.
	_, staleIxErr := h.d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "box",
		Method:    "codex.answer",
		Params:    json.RawMessage(`{"session_id":"s1","id":"ix-1"}`),
	})
	var re *rpc.Error
	if !errors.As(staleIxErr, &re) || re.Code != proto.CodeStaleInteraction {
		t.Fatalf("stale interaction err = %v, want %s", staleIxErr, proto.CodeStaleInteraction)
	}
	if answerCalls.Load() != 1 {
		t.Fatalf("stale interaction reached node: answerCalls = %d, want 1", answerCalls.Load())
	}

	close(releaseSend)
	if err := <-sendDone; err != nil {
		t.Fatalf("send failed: %v", err)
	}

	// Session moves to done: a control call targeting an older expected_turn_id is refused with turn_over_background.
	pushSessions(t, h.m, proto.Session{SessionID: "s1", Status: proto.StatusDone}, proto.Session{SessionID: "s-fresh-done", Status: proto.StatusDone})
	for _, sid := range []string{"s1", "s-fresh-done"} {
		_, staleTurnErr := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.interrupt",
			Params:    json.RawMessage(`{"session_id":"` + sid + `","expected_turn_id":"turn-old"}`),
		})
		if !errors.As(staleTurnErr, &re) || re.Code != proto.CodeTurnOverBackground {
			t.Fatalf("%s stale turn interrupt err = %v, want %s", sid, staleTurnErr, proto.CodeTurnOverBackground)
		}
	}
	if interruptCalls.Load() != 1 {
		t.Fatalf("stale turn interrupt reached node: interruptCalls = %d, want 1", interruptCalls.Load())
	}
}

func TestSessionLanesConcurrentDuplicateAnswerAndCancelCleanup(t *testing.T) {
	h := startLaneTestHarness(t)

	ansStarted := make(chan struct{})
	releaseAns := make(chan struct{})
	var ansCalls atomic.Int32
	h.on("codex.answer", func(_ context.Context, _ json.RawMessage) (any, error) {
		ansCalls.Add(1)
		close(ansStarted)
		<-releaseAns
		return map[string]any{"ok": true}, nil
	})

	ans1Done := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "codex.answer",
			Params:    json.RawMessage(`{"session_id":"s-ix","id":"ix-concurrent"}`),
		})
		ans1Done <- err
	}()
	<-ansStarted

	// A simultaneous second answer for the same interaction is rejected while the first is still in flight.
	_, dupAnsErr := h.d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "box",
		Method:    "codex.answer",
		Params:    json.RawMessage(`{"session_id":"s-ix","id":"ix-concurrent"}`),
	})
	var re *rpc.Error
	if !errors.As(dupAnsErr, &re) || re.Code != proto.CodeStaleInteraction {
		t.Fatalf("concurrent duplicate answer err = %v, want %s", dupAnsErr, proto.CodeStaleInteraction)
	}
	close(releaseAns)
	if err := <-ans1Done; err != nil {
		t.Fatalf("first answer failed: %v", err)
	}
	if ansCalls.Load() != 1 {
		t.Fatalf("answer calls = %d, want 1", ansCalls.Load())
	}

	// Context cancellation of a queued message cleans up its op_id so a retry with the same op_id succeeds.
	send1Started := make(chan struct{})
	releaseSend1 := make(chan struct{})
	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		if parseLaneTarget("session.send", params).opID == "op-hold" {
			close(send1Started)
			<-releaseSend1
		}
		return map[string]any{"ok": true}, nil
	})

	holdDone := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s-cancel","text":"hold","client_msg_id":"op-hold"}`),
		})
		holdDone <- err
	}()
	<-send1Started

	ctx, cancel := context.WithCancel(context.Background())
	queuedDone := make(chan error, 1)
	go func() {
		_, err := h.d.Call(ctx, devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s-cancel","text":"queued","client_msg_id":"op-retry"}`),
		})
		queuedDone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.m.lanes.mu.Lock()
		e := h.m.lanes.sessions["s-cancel"]
		n := 0
		if e != nil {
			n = len(e.msgQueue)
		}
		h.m.lanes.mu.Unlock()
		if n == 1 {
			break
		}
		runtime.Gosched()
	}
	cancel()
	if err := <-queuedDone; err == nil || !errors.As(err, &re) || re.Message != context.Canceled.Error() {
		t.Fatalf("canceled queued send err = %v, want rpc.Error(%q)", err, context.Canceled.Error())
	}
	close(releaseSend1)
	if err := <-holdDone; err != nil {
		t.Fatalf("hold send failed: %v", err)
	}
	// Retrying op-retry now succeeds because cancellation removed it from activeOpIDs.
	if _, err := h.d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "box",
		Method:    "session.send",
		Params:    json.RawMessage(`{"session_id":"s-cancel","text":"retried","client_msg_id":"op-retry"}`),
	}); err != nil {
		t.Fatalf("retry after canceled queued op failed: %v", err)
	}
}

func TestParseLaneTargetIgnoresNestedAndTextStrings(t *testing.T) {
	raw := json.RawMessage(`{"text":"ignore \"session_id\":\"fake\" and \"client_msg_id\":\"bad\"","nested":{"session_id":"nested"},"session_id":"real-s","client_msg_id":"op-real"}`)
	got := parseLaneTarget("session.send", raw)
	if got.lane != sessionLaneMessage || got.sessionID != "real-s" || got.opID != "op-real" {
		t.Fatalf("parseLaneTarget = %+v, want sessionID=real-s opID=op-real", got)
	}
	resume := parseLaneTarget("session.start", json.RawMessage(`{"resume_session_id":"r-1","prompt":"hi"}`))
	if resume.lane != sessionLaneLifecycle || resume.sessionID != "r-1" {
		t.Fatalf("resume target = %+v, want lifecycle r-1", resume)
	}
	fresh := parseLaneTarget("session.start", json.RawMessage(`{"prompt":"hi"}`))
	if fresh.lane != sessionLaneNone {
		t.Fatalf("fresh start target = %+v, want none", fresh)
	}
}

func TestSessionLanesLifecycleWaitsForMessageAndControl(t *testing.T) {
	h := startLaneTestHarness(t)

	msgStarted := make(chan struct{})
	releaseMsg := make(chan struct{})
	ctrlStarted := make(chan struct{})
	releaseCtrl := make(chan struct{})
	lifeStarted := make(chan struct{})
	releaseLife := make(chan struct{})

	var mu sync.Mutex
	var events []string
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		record("msg:" + p.Text + ":start")
		if p.Text == "before" {
			close(msgStarted)
			<-releaseMsg
		}
		record("msg:" + p.Text + ":end")
		return map[string]any{"ok": true}, nil
	})
	h.on("session.modes", func(_ context.Context, _ json.RawMessage) (any, error) {
		record("ctrl:start")
		close(ctrlStarted)
		<-releaseCtrl
		record("ctrl:end")
		return map[string]any{"ok": true}, nil
	})
	h.on("session.close", func(_ context.Context, _ json.RawMessage) (any, error) {
		record("life:start")
		close(lifeStarted)
		<-releaseLife
		record("life:end")
		return map[string]any{"ok": true}, nil
	})

	msg1Done := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s1","text":"before"}`),
		})
		msg1Done <- err
	}()
	<-msgStarted

	ctrlDone := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.modes",
			Params:    json.RawMessage(`{"session_id":"s1","effort":"high"}`),
		})
		ctrlDone <- err
	}()
	<-ctrlStarted

	// Start lifecycle close: must NOT begin until both msg1 and ctrl finish.
	lifeDone := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.close",
			Params:    json.RawMessage(`{"session_id":"s1"}`),
		})
		lifeDone <- err
	}()

	// Wait until lifecycle is queued on s1.
	waitQueued := func(wantLife int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			h.m.lanes.mu.Lock()
			e := h.m.lanes.sessions["s1"]
			n := 0
			if e != nil {
				n = len(e.lifeQueue)
			}
			h.m.lanes.mu.Unlock()
			if n >= wantLife {
				return
			}
			runtime.Gosched()
		}
		t.Fatal("lifecycle waiter did not enqueue")
	}
	waitQueued(1)

	select {
	case <-lifeStarted:
		t.Fatal("lifecycle started while message and control were still active")
	default:
	}

	// A message arriving behind lifecycle must wait until lifecycle finishes.
	msg2Done := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s1","text":"after"}`),
		})
		msg2Done <- err
	}()

	// Release msg1 first: lifecycle must still wait for ctrl!
	close(releaseMsg)
	if err := <-msg1Done; err != nil {
		t.Fatalf("msg1 failed: %v", err)
	}
	select {
	case <-lifeStarted:
		t.Fatal("lifecycle started while control was still active")
	default:
	}

	// Release ctrl: lifecycle starts now.
	close(releaseCtrl)
	if err := <-ctrlDone; err != nil {
		t.Fatalf("ctrl failed: %v", err)
	}
	<-lifeStarted

	// Release lifecycle: msg2 runs after life:end.
	close(releaseLife)
	if err := <-lifeDone; err != nil {
		t.Fatalf("lifecycle failed: %v", err)
	}
	if err := <-msg2Done; err != nil {
		t.Fatalf("msg2 failed: %v", err)
	}

	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	lifeIdx := slices.Index(got, "life:start")
	lifeEndIdx := slices.Index(got, "life:end")
	if lifeIdx < slices.Index(got, "msg:before:end") || lifeIdx < slices.Index(got, "ctrl:end") {
		t.Fatalf("lifecycle started before message/control ended: %v", got)
	}
	if slices.Index(got, "msg:after:start") < lifeEndIdx {
		t.Fatalf("msg:after started before lifecycle ended: %v", got)
	}
}

func TestSessionLanesExternalTurnWaitOrSteer(t *testing.T) {
	h := startLaneTestHarness(t)

	sentCh := make(chan string, 4)
	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &p)
		sentCh <- p.SessionID
		return map[string]any{"ok": true}, nil
	})

	// 1. Non-steerable terminal session with external_turn=true: message lane waits until external turn clears.
	termRow := proto.Session{SessionID: "s-term", Host: "herdr", Status: proto.StatusWorking}
	termRow.SetExternalTurn(true)
	// 2. Steerable Codex app-server session with external_turn=true: message lane proceeds immediately to steer.
	codexRow := proto.Session{SessionID: "s-codex", SourceKind: "codex_app_server", Status: proto.StatusWorking}
	codexRow.SetExternalTurn(true)
	pushSessions(t, h.m, termRow, codexRow)

	// Steerable session sends right away.
	if _, err := h.d.Call(context.Background(), devicewire.NodeCall{
		MachineID: "box",
		Method:    "session.send",
		Params:    json.RawMessage(`{"session_id":"s-codex","text":"steer me"}`),
	}); err != nil {
		t.Fatalf("steerable external-turn send failed: %v", err)
	}
	if got := <-sentCh; got != "s-codex" {
		t.Fatalf("sent = %q, want s-codex", got)
	}

	// Non-steerable session waits behind external turn until sessions.changed clears ExternalTurn.
	termDone := make(chan error, 1)
	go func() {
		_, err := h.d.Call(context.Background(), devicewire.NodeCall{
			MachineID: "box",
			Method:    "session.send",
			Params:    json.RawMessage(`{"session_id":"s-term","text":"wait for ext"}`),
		})
		termDone <- err
	}()

	// Wait until s-term's message is queued on the lane.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.m.lanes.mu.Lock()
		e := h.m.lanes.sessions["s-term"]
		queued := e != nil && len(e.msgQueue) == 1
		h.m.lanes.mu.Unlock()
		if queued {
			break
		}
		runtime.Gosched()
	}
	select {
	case sid := <-sentCh:
		t.Fatalf("non-steerable send %q dispatched while external turn was still active", sid)
	default:
	}

	// Clear external turn via sessions.changed: queued message dispatches immediately.
	termDoneRow := proto.Session{SessionID: "s-term", Host: "herdr", Status: proto.StatusDone}
	pushSessions(t, h.m, termDoneRow, codexRow)
	if err := <-termDone; err != nil {
		t.Fatalf("term send after external turn ended failed: %v", err)
	}
	if got := <-sentCh; got != "s-term" {
		t.Fatalf("sent = %q, want s-term", got)
	}
}

func BenchmarkSingleRouteSend(b *testing.B) {
	host := &fakeHost{}
	d := New(Options{Hub: host})
	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	m.mu.Lock()
	m.info = proto.NodeInfo{
		Hostname:     "box",
		Version:      "dev",
		Protocol:     nodeproto.Version,
		Capabilities: append(slices.Clone(nodeproto.Required), nodeproto.SessionRoutes, nodeproto.SessionRouteLeases, nodeproto.SessionRouteFencing),
	}
	m.mu.Unlock()

	params := json.RawMessage(`{"session_id":"single-1","text":"hello world"}`)
	ctx := context.Background()
	noop := func(json.RawMessage) error { return nil }

	b.Run("direct_noop", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = noop(params)
		}
	})
	b.Run("laned_and_fenced_single_route", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := m.callWithSessionLane(ctx, "session.send", params, noop); err != nil {
				b.Fatal(err)
			}
		}
	})
}
