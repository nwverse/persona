package hub

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestHubBackfillClassification(t *testing.T) {
	if !isBackfillDeviceCall("session.items", true) || isBackfillDeviceCall("session.items", false) || isBackfillDeviceCall("session.image", true) {
		t.Fatal("only explicit Backfill=true on session.items may enter backfill gate")
	}
	for _, raw := range []string{
		`{"session_id":"s1","after_seq":0,"limit":500,"lazy_images":true}`,
		`{"session_id":"s1","after_seq":500,"limit":500,"lazy_images":true}`,
		`{"session_id":"s1","after_seq":0,"lazy_images":true}`,
		`{"session_id":"s1","after_seq":120,"lazy_images":true}`,
		`{"session_id":"s1","turns":15,"fold_work":true,"lazy_images":true}`,
		`{"session_id":"s1","user_inputs":true,"meta_only":true}`,
		`{"session_id":"s1","after_seq":0,"limit":500,"strict_read":true}`,
	} {
		if !isForegroundDeviceCallRead("session.items", json.RawMessage(raw)) {
			t.Errorf("expected foreground for %s", raw)
		}
	}
	if isForegroundDeviceCallRead("session.items", json.RawMessage(`{"session_id":"s1","before_seq":1,"limit":1,"lazy_images":true}`)) ||
		!isForegroundDeviceCallRead("session.watch", json.RawMessage(`{"session_id":"s1"}`)) {
		t.Fatal("generation probe must not enter foreground gate; session.watch must")
	}
}

func startSessionImage(h *Hub, m *Machine) chan int {
	done := make(chan int, 1)
	go func() {
		r := httptest.NewRequest("GET", "/api/v1/sessions/"+m.cfg.ID+"/s1/items/img1/image", nil)
		r.SetPathValue("sid", "s1")
		r.SetPathValue("iid", "img1")
		w := httptest.NewRecorder()
		h.sessionImage(w, r, m)
		done <- w.Code
	}()
	return done
}

func recordPeak(active, peak *atomic.Int32) func() {
	cur := active.Add(1)
	for prev := peak.Load(); cur > prev && !peak.CompareAndSwap(prev, cur); prev = peak.Load() {
	}
	return func() { active.Add(-1) }
}

func waitSig[T any](t *testing.T, ch <-chan T, msg string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal(msg)
		return *new(T)
	}
}

func startBGCall(ctx context.Context, h *Hub, id, sid string, done chan error) {
	go func() {
		_, err := assistantLink{h}.deviceCallFrom(ctx, devicesOwner, assistantwire.DeviceCall{
			Device: id, Method: "session.items", Backfill: true,
			Params: json.RawMessage(`{"session_id":"` + sid + `","after_seq":0,"limit":500,"lazy_images":true}`),
		})
		done <- err
	}()
}

func TestHubBackfillYieldsAndInteractiveItemsNotStarved(t *testing.T) {
	var bgActive, bgPeak atomic.Int32
	var bg2Entered atomic.Bool
	bg1Entered, bg1Release, imgEntered, imgRelease := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var bg1Once, imgOnce sync.Once
	m := wireNodeRPC(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "session.image" {
			imgOnce.Do(func() { close(imgEntered) })
			<-imgRelease
			return map[string]any{"data": "aGVsbG8=", "media_type": "image/png"}, nil
		}
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.SessionID == "s-bg-1" || p.SessionID == "s-bg-2" {
			defer recordPeak(&bgActive, &bgPeak)()
			if p.SessionID == "s-bg-1" {
				bg1Once.Do(func() { close(bg1Entered) })
				<-bg1Release
			} else {
				bg2Entered.Store(true)
			}
		}
		return map[string]any{"items": []any{}, "history": "h1", "from_seq": 0, "to_seq": 500, "more_after": true}, nil
	})
	h := withHubRoster(&Hub{}, map[string]*Machine{"m1": m}, []*Machine{m})
	m.hub, m.cfg.ID = h, "m1"
	link := assistantLink{h}
	bg1Done, bg2Done, bg3Done := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	startBGCall(context.Background(), h, "m1", "s-bg-1", bg1Done)
	<-bg1Entered
	startBGCall(context.Background(), h, "m1", "s-bg-2", bg2Done)
	cancelCtx, cancel := context.WithCancel(context.Background())
	startBGCall(cancelCtx, h, "m1", "s-bg-3", bg3Done)

	imgDone := startSessionImage(h, m)
	waitSig(t, imgEntered, "foreground session.image blocked behind backfill")
	for _, params := range []string{
		`{"session_id":"s-fg","after_seq":120,"limit":500,"lazy_images":true}`,
		`{"session_id":"s-fg","after_seq":120,"lazy_images":true}`,
		`{"session_id":"s-fg","after_seq":0,"limit":500,"lazy_images":true}`,
	} {
		ctx, c := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := link.deviceCallFrom(ctx, devicesOwner, assistantwire.DeviceCall{Device: "m1", Method: "session.items", Params: json.RawMessage(params)})
		c()
		if err != nil {
			t.Fatalf("interactive session.items (%s) starved by session.image: %v", params, err)
		}
	}
	cancel()
	if err := waitSig(t, bg3Done, "cancelled backfill stuck"); err == nil {
		t.Fatal("cancelled waiting backfill must fail")
	}
	close(bg1Release)
	if err := waitSig(t, bg1Done, "bg1 stuck"); err != nil || bg2Entered.Load() {
		t.Fatalf("bg1 err=%v bg2Entered=%v, want nil/false", err, bg2Entered.Load())
	}
	close(imgRelease)
	if code := waitSig(t, imgDone, "session.image stuck"); code != 200 {
		t.Fatalf("session.image status = %d, want 200", code)
	}
	if err := waitSig(t, bg2Done, "bg2 starved"); err != nil || bgPeak.Load() != 1 {
		t.Fatalf("bg2 err=%v peak=%d, want nil/1", err, bgPeak.Load())
	}
}

func TestHubPerMachineBackfillIsolationAcrossMachines(t *testing.T) {
	var active, peak atomic.Int32
	entered, release := make(chan string, 3), make(chan struct{})
	m1FGEntered, m1FGRelease := make(chan struct{}), make(chan struct{})
	var m1Once sync.Once
	h := withHubRoster(&Hub{}, map[string]*Machine{}, nil)
	for _, mid := range []string{"m1", "m2", "m3"} {
		id := mid
		m := wireNodeRPC(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "session.image" && id == "m1" {
				m1Once.Do(func() { close(m1FGEntered) })
				<-m1FGRelease
				return map[string]any{"data": "aGVsbG8=", "media_type": "image/png"}, nil
			}
			defer recordPeak(&active, &peak)()
			entered <- id
			<-release
			return map[string]any{"items": []any{}, "history": "h1", "from_seq": 0, "to_seq": 10}, nil
		})
		m.hub, m.cfg.ID = h, id
		h.reg().AddRosterMachine(id, m)
	}
	fgDone := startSessionImage(h, h.reg().MachineByID("m1"))
	waitSig(t, m1FGEntered, "m1 session.image did not enter")
	done := make(chan error, 3)
	startBGCall(context.Background(), h, "m2", "s1", done)
	startBGCall(context.Background(), h, "m3", "s1", done)
	for range 2 {
		waitSig(t, entered, "healthy machine backfill blocked by m1 foreground read")
	}
	close(m1FGRelease)
	if code := waitSig(t, fgDone, "m1 session.image stuck"); code != 200 {
		t.Fatalf("m1 sessionImage = %d, want 200", code)
	}
	startBGCall(context.Background(), h, "m1", "s1", done)
	waitSig(t, entered, "m1 backfill blocked by m2/m3 backfills")
	close(release)
	for range 3 {
		if err := waitSig(t, done, "backfill timed out"); err != nil {
			t.Fatalf("backfill failed: %v", err)
		}
	}
	if got := peak.Load(); got != 3 {
		t.Fatalf("cross-machine backfill peak = %d, want 3", got)
	}
}

func TestHubPropagatesBackfillFlagToBusManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		var mu sync.Mutex
		var got []devicewire.NodeCall
		playManager(t, h, func(_ context.Context, busMethod string, raw json.RawMessage) (any, error) {
			if busMethod == devicewire.MethodReadCall || busMethod == devicewire.MethodCall {
				var nc devicewire.NodeCall
				if err := json.Unmarshal(raw, &nc); err != nil {
					return nil, err
				}
				mu.Lock()
				got = append(got, nc)
				mu.Unlock()
			}
			return map[string]any{"items": []any{}, "history": "h1", "from_seq": 0, "to_seq": 10}, nil
		})
		setBusNodeReady(h)
		m := h.reg().MachineByID("m1")
		m.peer = &busNode{h: h, id: m.cfg.ID}
		link, params := assistantLink{h}, json.RawMessage(`{"session_id":"s1","after_seq":0,"limit":500,"lazy_images":true}`)
		for _, bf := range []bool{false, true} {
			if _, err := link.deviceCallFrom(context.Background(), devicesOwner, assistantwire.DeviceCall{Device: "m1", Method: "session.items", Params: params, Backfill: bf}); err != nil {
				t.Fatalf("backfill=%v deviceCallFrom: %v", bf, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 2 || got[0].Backfill || !got[1].Backfill {
			t.Fatalf("propagated backfill flags = %+v, want [false, true]", got)
		}
	})
}
