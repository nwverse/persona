package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestDevicesReadPriorityGateBackfillYieldsToForeground(t *testing.T) {
	d := &Devices{}
	m := &Machine{d: d}

	// Acquire backfill slot 1 on machine m.
	rel1, err := d.acquireBackfillRead(context.Background(), m)
	if err != nil {
		t.Fatalf("acquire first backfill: %v", err)
	}

	// Second backfill on the same machine must wait behind rel1.
	bg2Acquired := make(chan func(), 1)
	go func() {
		rel, err := d.acquireBackfillRead(context.Background(), m)
		if err != nil {
			t.Errorf("bg2 acquire: %v", err)
			return
		}
		bg2Acquired <- rel
	}()

	// Foreground read enters immediately without waiting for bg1.
	leaveFG := d.enterForegroundRead(m)

	// Releasing bg1 while foreground is active must keep bg2 blocked.
	rel1()
	select {
	case rel := <-bg2Acquired:
		rel()
		t.Fatal("bg2 acquired while foreground read was active")
	default:
	}

	// A cancelled waiter exits promptly without leaking.
	cctx, cancel := context.WithCancel(context.Background())
	waiterDone := make(chan error, 1)
	go func() {
		_, err := d.acquireBackfillRead(cctx, m)
		waiterDone <- err
	}()
	cancel()
	select {
	case err := <-waiterDone:
		if err == nil {
			t.Fatal("cancelled context should fail acquireBackfillRead")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled waiter did not exit promptly")
	}

	// Ending foreground immediately unblocks bg2.
	leaveFG()
	select {
	case rel2 := <-bg2Acquired:
		rel2()
	case <-time.After(3 * time.Second):
		t.Fatal("bg2 did not unblock after foreground ended")
	}
}

func TestDevicesReadPriorityCrossMachineIsolation(t *testing.T) {
	d := &Devices{}
	mA := &Machine{d: d}
	mB := &Machine{d: d}
	mC := &Machine{d: d}

	// Case 1: Machine A holds a hung foreground read; Machine B foreground and backfill both proceed with zero wait.
	leaveFGA := d.enterForegroundRead(mA)
	defer leaveFGA()

	leaveFGB := d.enterForegroundRead(mB)
	leaveFGB()

	relB, err := d.acquireBackfillRead(context.Background(), mB)
	if err != nil {
		t.Fatalf("machine B backfill blocked by machine A foreground: %v", err)
	}
	relB()

	// Case 2: All three machines run explicit backfills concurrently (no global cross-machine cap).
	leaveFGA() // clear mA foreground so mA can also acquire backfill
	var active atomic.Int32
	var peak atomic.Int32
	entered := make(chan struct{}, 3)
	release := make(chan struct{})

	var wg sync.WaitGroup
	for _, machine := range []*Machine{mA, mB, mC} {
		m := machine
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := d.acquireBackfillRead(context.Background(), m)
			if err != nil {
				t.Errorf("acquire backfill: %v", err)
				return
			}
			cur := active.Add(1)
			for {
				prev := peak.Load()
				if cur <= prev || peak.CompareAndSwap(prev, cur) {
					break
				}
			}
			entered <- struct{}{}
			<-release
			active.Add(-1)
			rel()
		}()
	}

	for range 3 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("machine backfill was blocked by another machine's backfill")
		}
	}
	close(release)
	wg.Wait()
	if got := peak.Load(); got != 3 {
		t.Fatalf("concurrent per-machine backfill peak = %d, want 3", got)
	}
}

func TestDevicesReadClassification(t *testing.T) {
	// Only explicit backfill on session.items enters the backfill gate.
	if !isBackfillRead("session.items", true) {
		t.Fatal("explicit backfill on session.items must be classified as backfill")
	}
	if isBackfillRead("session.items", false) {
		t.Fatal("unmarked session.items must never be classified as backfill")
	}
	if isBackfillRead("session.image", true) || isBackfillRead("session.item", true) {
		t.Fatal("non-session.items methods must not be classified as backfill")
	}

	// Interactive foreground session.items shapes — including catchUpHistoryDelta (limit=500),
	// live after_seq polling, and after_seq=0 initial loads — must all be foreground.
	fgParams := []struct {
		name string
		raw  string
	}{
		{"after_seq zero limit 500", `{"session_id":"s1","after_seq":0,"limit":500,"lazy_images":true}`},
		{"after_seq catch-up limit 500", `{"session_id":"s1","after_seq":120,"limit":500,"lazy_images":true}`},
		{"after_seq zero no limit", `{"session_id":"s1","after_seq":0,"lazy_images":true}`},
		{"turns fold_work", `{"session_id":"s1","turns":15,"fold_work":true}`},
		{"user_inputs", `{"session_id":"s1","user_inputs":true,"meta_only":true}`},
		{"before_seq paging", `{"session_id":"s1","before_seq":200,"turns":10}`},
		{"strict read", `{"session_id":"s1","after_seq":0,"limit":500,"strict_read":true}`},
	}
	for _, tc := range fgParams {
		if !isForegroundCallNodeRead("session.items", json.RawMessage(tc.raw)) {
			t.Errorf("%s: expected isForegroundCallNodeRead=true", tc.name)
		}
		if !isForegroundRelayMethod("session.items", json.RawMessage(tc.raw)) {
			t.Errorf("%s: expected isForegroundRelayMethod=true", tc.name)
		}
	}

	if isForegroundCallNodeRead("session.items", json.RawMessage(`{"session_id":"s1","before_seq":1,"limit":1}`)) {
		t.Fatal("before_seq=1 generation probe must not block backfills as foreground")
	}
	if isForegroundRelayMethod("session.items", json.RawMessage(`{"session_id":"s1","before_seq":1,"limit":1,"lazy_images":true}`)) {
		t.Fatal("relayed before_seq=1 generation probe must not enter foreground gate")
	}
	if !isForegroundCallNodeRead("session.watch", json.RawMessage(`{"session_id":"s1"}`)) {
		t.Fatal("session.watch must be foreground")
	}
	if !isForegroundRelayMethod("session.item", json.RawMessage(`{"session_id":"s1","item_id":"1#0"}`)) {
		t.Fatal("relayed session.item must enter foreground gate")
	}
	if !isForegroundRelayMethod("session.image", json.RawMessage(`{"session_id":"s1","item_id":"1#0"}`)) {
		t.Fatal("relayed session.image must enter foreground gate")
	}
}

func wireTestMachine(t *testing.T, d *Devices, id string, answer func(method string, params json.RawMessage) (any, error)) *Machine {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h-"+id, h2nW), rpc.New("n-"+id, n2hW)
	nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return answer(method, params)
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(d, MachineConfig{ID: id, Name: id})
	m.peer, m.online = hubSide, true
	m.info = proto.NodeInfo{OS: "linux", Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}
	d.addEntry(m)
	return m
}

// TestDevicesForegroundImageDoesNotStarveInteractiveItems verifies that an active
// slow session.image on machine A does not block unmarked session.items reads
// (catchUpHistoryDelta limit=500, after_seq polling, after_seq=0) on the same
// machine, while an explicitly marked backfill DOES wait until the image read ends
// and an explicit backfill on machine B passes immediately.
func TestDevicesForegroundImageDoesNotStarveInteractiveItems(t *testing.T) {
	d := newTestDevices(t)

	imgStarted := make(chan struct{})
	imgRelease := make(chan struct{})
	var bgStartedOnA atomic.Bool

	wireTestMachine(t, d, "box-a", func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.image":
			close(imgStarted)
			<-imgRelease
			return map[string]any{"data": "abc", "media_type": "image/png"}, nil
		case "session.items":
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			if p.SessionID == "bg-a" {
				bgStartedOnA.Store(true)
			}
			return map[string]any{"items": []any{}, "history": "h1", "from_seq": 0, "to_seq": 10}, nil
		default:
			return map[string]any{}, nil
		}
	})
	wireTestMachine(t, d, "box-b", func(method string, _ json.RawMessage) (any, error) {
		return map[string]any{"items": []any{}, "history": "h1", "from_seq": 0, "to_seq": 10}, nil
	})

	// Hold a foreground session.image relay open on box-a.
	imgReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "box-a",
		Method:    "session.image",
		Params:    json.RawMessage(`{"session_id":"s1","item_id":"img#0"}`),
	})
	imgDone := make(chan error, 1)
	go func() {
		_, handled, err := d.Request(context.Background(), devicewire.MethodCall, imgReq)
		if err == nil && !handled {
			err = errors.New("session.image request was not handled")
		}
		imgDone <- err
	}()
	select {
	case <-imgStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("session.image on box-a did not start")
	}

	// Start an explicit backfill on box-a via CallNode (context) and via Request (wire Backfill: true).
	bgCallNodeDone := make(chan error, 1)
	go func() {
		_, err := d.CallNode(devicewire.WithBackfillRead(context.Background()), "box-a", "session.items",
			json.RawMessage(`{"session_id":"bg-a","after_seq":0,"limit":500,"lazy_images":true}`))
		bgCallNodeDone <- err
	}()
	bgRelayReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "box-a",
		Method:    "session.items",
		Params:    json.RawMessage(`{"session_id":"bg-a","after_seq":0,"limit":500,"lazy_images":true}`),
		Backfill:  true,
	})
	bgRelayDone := make(chan error, 1)
	go func() {
		_, handled, err := d.Request(context.Background(), devicewire.MethodCall, bgRelayReq)
		if err == nil && !handled {
			err = errors.New("backfill relay request was not handled")
		}
		bgRelayDone <- err
	}()

	// All interactive foreground session.items patterns on box-a must succeed immediately while session.image is held.
	interactiveCases := []struct {
		name   string
		params string
	}{
		{"catchUpHistoryDelta limit=500", `{"session_id":"s-fg","after_seq":120,"limit":500,"lazy_images":true}`},
		{"after_seq live poll", `{"session_id":"s-fg","after_seq":120,"lazy_images":true}`},
		{"after_seq=0 initial load", `{"session_id":"s-fg","after_seq":0,"limit":500,"lazy_images":true}`},
	}
	for _, tc := range interactiveCases {
		callCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if _, err := d.CallNode(callCtx, "box-a", "session.items", json.RawMessage(tc.params)); err != nil {
			cancel()
			t.Fatalf("CallNode %s blocked by same-machine session.image: %v", tc.name, err)
		}
		reqBytes, _ := json.Marshal(devicewire.NodeCall{
			MachineID: "box-a",
			Method:    "session.items",
			Params:    json.RawMessage(tc.params),
		})
		if _, handled, err := d.Request(callCtx, devicewire.MethodCall, reqBytes); err != nil || !handled {
			cancel()
			t.Fatalf("Request %s blocked by same-machine session.image: handled=%v err=%v", tc.name, handled, err)
		}
		cancel()
	}

	// Explicit backfill on box-b must proceed immediately with zero wait even while box-a holds foreground image.
	bCtx, bCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer bCancel()
	if _, err := d.CallNode(devicewire.WithBackfillRead(bCtx), "box-b", "session.items",
		json.RawMessage(`{"session_id":"bg-b","after_seq":0,"limit":500,"lazy_images":true}`)); err != nil {
		t.Fatalf("explicit backfill on box-b blocked by box-a foreground image: %v", err)
	}

	// Explicit backfills on box-a must still be waiting while session.image is active.
	if bgStartedOnA.Load() {
		t.Fatal("explicit backfill on box-a ran while same-machine session.image was active")
	}

	// Finish session.image: both explicit backfills on box-a must wake up and finish cleanly.
	close(imgRelease)
	for name, ch := range map[string]chan error{
		"session.image":     imgDone,
		"backfill CallNode": bgCallNodeDone,
		"backfill Request":  bgRelayDone,
	} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("%s failed: %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s did not complete after session.image ended", name)
		}
	}
}

func TestDevicesMachineReplacementLifecycleIsolation(t *testing.T) {
	d := &Devices{}
	oldMachine := &Machine{d: d}
	newMachine := &Machine{d: d}

	// Even if a replaced *Machine still has leaked/in-flight fg or bg holds,
	// the replacement *Machine owns its own readPriorityGate and starts clean.
	leaveOldFG := d.enterForegroundRead(oldMachine)
	defer leaveOldFG()

	relNew, err := d.acquireBackfillRead(context.Background(), newMachine)
	if err != nil {
		t.Fatalf("replacement machine blocked by old machine gate: %v", err)
	}
	relNew()
}

func TestDevicesReadPriorityGateRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const numMachines = 3
		d := &Devices{}
		machines := make([]*Machine, numMachines)
		for i := range machines {
			machines[i] = &Machine{d: d}
		}

		fgHolds := make([][]func(), numMachines)
		bgHolds := make([][]func(), numMachines)

		steps := rapid.IntRange(10, 80).Draw(rt, "steps")
		for range steps {
			mIdx := rapid.IntRange(0, numMachines-1).Draw(rt, "machine")
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			m := machines[mIdx]

			switch op {
			case 0: // enterFG — never blocks
				fgHolds[mIdx] = append(fgHolds[mIdx], d.enterForegroundRead(m))
			case 1: // leaveFG (with idempotent double-call check)
				if len(fgHolds[mIdx]) > 0 {
					last := len(fgHolds[mIdx]) - 1
					rel := fgHolds[mIdx][last]
					fgHolds[mIdx] = fgHolds[mIdx][:last]
					rel()
					rel() // idempotent
				}
			case 2: // tryAcquireBG — succeeds iff THIS machine has fg==0 && bg<limit
				rel, _ := m.readSched.tryAcquireBackfill(machineBackfillLimit)
				wantOK := len(fgHolds[mIdx]) == 0 && len(bgHolds[mIdx]) < machineBackfillLimit
				if (rel != nil) != wantOK {
					rt.Fatalf("machine %d tryAcquireBackfill: got=%v want=%v (fg=%d bg=%d)",
						mIdx, rel != nil, wantOK, len(fgHolds[mIdx]), len(bgHolds[mIdx]))
				}
				if rel != nil {
					bgHolds[mIdx] = append(bgHolds[mIdx], rel)
				}
			case 3: // releaseBG (with idempotent double-call check)
				if len(bgHolds[mIdx]) > 0 {
					last := len(bgHolds[mIdx]) - 1
					rel := bgHolds[mIdx][last]
					bgHolds[mIdx] = bgHolds[mIdx][:last]
					rel()
					rel() // idempotent
				}
			case 4: // cross-machine independence check
				for other := range numMachines {
					if len(fgHolds[other]) == 0 && len(bgHolds[other]) == 0 {
						rel, _ := machines[other].readSched.tryAcquireBackfill(machineBackfillLimit)
						if rel == nil {
							rt.Fatalf("idle machine %d blocked while other machines active", other)
						}
						rel()
					}
				}
			case 5: // cancelled context never acquires when blocked
				if len(fgHolds[mIdx]) > 0 || len(bgHolds[mIdx]) >= machineBackfillLimit {
					cctx, cancel := context.WithCancel(context.Background())
					cancel()
					if _, err := d.acquireBackfillRead(cctx, m); err == nil {
						rt.Fatalf("machine %d acquired backfill with cancelled context", mIdx)
					}
				}
			}
		}

		// Drain all holds and verify every machine returns to clean idle state.
		for i := range numMachines {
			for _, rel := range fgHolds[i] {
				rel()
			}
			for _, rel := range bgHolds[i] {
				rel()
			}
			rel, _ := machines[i].readSched.tryAcquireBackfill(machineBackfillLimit)
			if rel == nil {
				rt.Fatalf("machine %d leaked gate state after draining all holds", i)
			}
			rel()
		}
	})
}
