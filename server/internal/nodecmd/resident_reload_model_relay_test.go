package nodecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

func bindReloadModelRelayProxy(t *testing.T, proxy *netdiag.ModelRelayProxy, upstream *httptest.Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2mR, n2mW := io.Pipe()
	m2nR, m2nW := io.Pipe()

	nodePeer := rpc.New("node", n2mW)
	nodeMux := streams.New(nodePeer.Notify)
	mgrPeer := rpc.New("mgr", m2nW)
	mgrMux := streams.New(mgrPeer.Notify)

	mgrPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != nodeproto.MethodModelRelayDial {
			return nil, &rpc.Error{Code: "unknown", Message: method}
		}
		var req nodeproto.ModelRelayDial
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &rpc.Error{Code: "bad_request", Message: err.Error()}
		}
		rawConn, err := net.DialTimeout("tcp", upstream.Listener.Addr().String(), 2*time.Second)
		if err != nil {
			return nil, &rpc.Error{Code: "failed", Message: err.Error()}
		}
		tc := rawConn.(*net.TCPConn)
		if err := mgrMux.Open(string(req.ID)); err != nil {
			_ = tc.Close()
			return nil, &rpc.Error{Code: "failed", Message: err.Error()}
		}
		mgrMux.StartHalfClose(string(req.ID), tc, false)
		return nodeproto.ModelRelayDialReply{StreamVersion: nodeproto.ModelStreamVersion}, nil
	}
	mgrPeer.OnEvent = func(ev string, p json.RawMessage) { mgrMux.Event(ev, p) }
	nodePeer.OnEvent = func(ev string, p json.RawMessage) { nodeMux.Event(ev, p) }

	go func() { _ = nodePeer.Serve(ctx, m2nR) }()
	go func() { _ = mgrPeer.Serve(ctx, n2mR) }()

	conn := netdiag.NewModelRelayConn(nodeMux, nodePeer, func() bool { return true })
	proxy.Bind(conn)

	t.Cleanup(func() {
		proxy.Unbind(conn)
		cancel()
		nodeMux.CloseAll()
		mgrMux.CloseAll()
		_ = n2mW.Close()
		_ = m2nW.Close()
		_ = n2mR.Close()
		_ = m2nR.Close()
	})
}

func waitUntilReload(t *testing.T, label string, cond func() bool) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	for !cond() {
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", label)
		}
	}
}

func TestResidentReloadPrepareWaitsForActiveModelRelayStreamAndFreezes(t *testing.T) {
	firstChunk := make(chan struct{})
	releaseStream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: token-1\n\n")
		flusher.Flush()
		select {
		case <-firstChunk:
		default:
			close(firstChunk)
		}
		select {
		case <-releaseStream:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, "data: token-2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	proxy := netdiag.NewModelRelayProxy(nil)
	defer proxy.Close()
	bindReloadModelRelayProxy(t, proxy, upstream)
	routeURL := proxy.RouteURL("claude_gw")
	if routeURL == "" {
		t.Fatal("RouteURL returned empty")
	}

	reload := &node.ResidentReload{}
	reload.SetGrace(5 * time.Second)
	reload.SetModelRelay(proxy)
	reload.SetUpdateDraining("tx-model-relay-1", "v2.0.0")

	streamErr := make(chan error, 1)
	var streamBody string
	go func() {
		resp, err := http.Get(routeURL + "/v1/messages")
		if err != nil {
			streamErr <- err
			return
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		streamBody = string(raw)
		if err != nil {
			streamErr <- err
			return
		}
		if resp.StatusCode != http.StatusOK {
			streamErr <- fmt.Errorf("status = %d, want 200", resp.StatusCode)
			return
		}
		streamErr <- nil
	}()

	select {
	case <-firstChunk:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE stream start")
	}

	// Freeze(true) must refuse while an active ModelRelay request is running.
	if reload.Freeze(true) {
		t.Fatal("Freeze(true) succeeded while a ModelRelay stream was active")
	}

	prepared := make(chan error, 1)
	go func() { prepared <- reload.Prepare(context.Background()) }()

	waitUntilReload(t, "Prepare to enter preparing state", reload.Preparing)
	if got := reload.UpdateDraining(); got == nil || string(got.ID) != "tx-model-relay-1" || got.Target != "v2.0.0" {
		t.Fatalf("UpdateDraining while waiting on ModelRelay = %+v, want tx-model-relay-1/v2.0.0", got)
	}
	select {
	case err := <-prepared:
		t.Fatalf("Prepare returned while ModelRelay stream was still active: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// Finish the stream; Prepare must wake up promptly and return nil.
	releaseAt := time.Now()
	close(releaseStream)

	if err := <-streamErr; err != nil {
		t.Fatalf("ModelRelay stream failed: %v", err)
	}
	if !strings.Contains(streamBody, "token-1") || !strings.Contains(streamBody, "token-2") {
		t.Fatalf("streamBody = %q, want both token-1 and token-2", streamBody)
	}

	select {
	case err := <-prepared:
		if err != nil {
			t.Fatalf("Prepare failed after stream ended: %v", err)
		}
		if elapsed := time.Since(releaseAt); elapsed > 2*time.Second {
			t.Fatalf("Prepare took too long after stream ended: %s", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Prepare did not finish after ModelRelay stream drained")
	}

	// After Prepare freezes admission, new ModelRelay probes must be rejected with 503 + Retry-After: 2.
	resp, err := http.Get(routeURL + "/v1/probe")
	if err != nil {
		t.Fatalf("post-Prepare probe request error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("post-Prepare ModelRelay probe status = %d, want 503", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("post-Prepare ModelRelay probe Retry-After = %q, want %q", got, "2")
	}

	// Resume restores ModelRelay admission (for rolled-back/canceled handovers).
	reload.Resume()
	resp, err = http.Get(routeURL + "/v1/probe")
	if err != nil {
		t.Fatalf("post-Resume probe request error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post-Resume ModelRelay probe status = %d, want 200", resp.StatusCode)
	}
}

func TestResidentReloadPrepareGraceTimeoutUnblocksWithActiveModelRelay(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "open\n")
		flusher.Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)

	proxy := netdiag.NewModelRelayProxy(nil)
	defer proxy.Close()
	bindReloadModelRelayProxy(t, proxy, upstream)
	routeURL := proxy.RouteURL("claude_slow")

	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, routeURL+"/v1/messages", nil)
		if err != nil {
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for slow stream")
	}

	reload := &node.ResidentReload{}
	reload.SetGrace(120 * time.Millisecond)
	reload.SetModelRelay(proxy)

	begin := time.Now()
	if err := reload.Prepare(context.Background()); err != nil {
		t.Fatalf("Prepare with bounded grace failed: %v", err)
	}
	elapsed := time.Since(begin)
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("Prepare elapsed = %s, want around 120ms grace", elapsed)
	}

	// Admission is paused after grace expiry so new probes cannot prolong handover.
	resp, err := http.Get(routeURL + "/v1/probe")
	if err != nil {
		t.Fatalf("probe after grace expiry failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("probe status after grace expiry = %d, want 503", resp.StatusCode)
	}

	// Canceling the in-flight stream must still return ActiveRequests cleanly to 0.
	reqCancel()
	wg.Wait()
	waitUntilReload(t, "ModelRelay active count to return to zero", func() bool {
		return proxy.ActiveRequests() == 0
	})
}

func TestResidentReloadPrepareZeroGraceAndContextCancelWithModelRelay(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/probe" {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "ok")
			return
		}
		flusher := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "open\n")
		flusher.Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)

	proxy := netdiag.NewModelRelayProxy(nil)
	defer proxy.Close()
	bindReloadModelRelayProxy(t, proxy, upstream)
	routeURL := proxy.RouteURL("claude_zero_grace")

	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, routeURL+"/v1/messages", nil)
		if err != nil {
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stream start")
	}

	reload := &node.ResidentReload{}
	reload.SetGrace(0)
	reload.SetModelRelay(proxy)

	prepCtx, prepCancel := context.WithCancel(context.Background())
	prepared := make(chan error, 1)
	go func() { prepared <- reload.Prepare(prepCtx) }()

	waitUntilReload(t, "Prepare to wait under grace=0", reload.Preparing)
	select {
	case err := <-prepared:
		t.Fatalf("Prepare returned under grace=0 while ModelRelay stream was active: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	prepCancel()
	select {
	case err := <-prepared:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Prepare err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Prepare did not exit on context cancel")
	}

	// After cancellation, Resume must restore ModelRelay admission to 200.
	resp, err := http.Get(routeURL + "/v1/probe")
	if err != nil {
		t.Fatalf("post-cancel probe request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post-cancel probe status = %d, want 200", resp.StatusCode)
	}
	if !reload.Freeze(false) {
		t.Fatal("Freeze(false) unexpectedly failed")
	}
	reload.Resume()

	reqCancel()
	wg.Wait()
	waitUntilReload(t, "ModelRelay active count to return to zero", func() bool {
		return proxy.ActiveRequests() == 0
	})
}

// Regression test (#53367): overlapping Model Relay requests arriving from concurrent agents while Prepare is
// draining must be immediately rejected with 503 + Retry-After: 2 rather than starving drain until handoff grace
// expires, while already-admitted SSE streams complete cleanly and unblock Prepare immediately.
func TestResidentReloadPreparePreventsModelRelayDrainStarvation(t *testing.T) {
	firstChunk := make(chan struct{})
	releaseStream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/overlap" {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "overlap-ok")
			return
		}
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: part-1\n\n")
		flusher.Flush()
		select {
		case <-firstChunk:
		default:
			close(firstChunk)
		}
		select {
		case <-releaseStream:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, "data: part-2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	proxy := netdiag.NewModelRelayProxy(nil)
	defer proxy.Close()
	bindReloadModelRelayProxy(t, proxy, upstream)
	routeURL := proxy.RouteURL("claude_busy_node")

	// Start an existing in-flight SSE stream before Prepare enters drain.
	streamDone := make(chan error, 1)
	var streamBody string
	go func() {
		resp, err := http.Get(routeURL + "/v1/messages")
		if err != nil {
			streamDone <- err
			return
		}
		defer resp.Body.Close()
		raw, rerr := io.ReadAll(resp.Body)
		streamBody = string(raw)
		if rerr != nil {
			streamDone <- rerr
			return
		}
		if resp.StatusCode != http.StatusOK {
			streamDone <- fmt.Errorf("in-flight status = %d, want 200", resp.StatusCode)
			return
		}
		streamDone <- nil
	}()

	select {
	case <-firstChunk:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial SSE stream")
	}

	reload := &node.ResidentReload{}
	reload.SetGrace(10 * time.Second)
	reload.SetModelRelay(proxy)

	prepared := make(chan error, 1)
	go func() { prepared <- reload.Prepare(context.Background()) }()
	waitUntilReload(t, "Prepare to enter preparing state", reload.Preparing)

	// Wait until Prepare has paused new ModelRelay admission, then hammer overlapping requests from multiple
	// concurrent agents: every one must get 503 with Retry-After: 2 and never increment active above 1.
	waitUntilReload(t, "Prepare to pause new ModelRelay admission", func() bool {
		resp, err := http.Get(routeURL + "/v1/overlap")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") == "2"
	})

	const overlapAgents = 4
	var overlapWG sync.WaitGroup
	overlapErrs := make(chan error, overlapAgents*5)
	for range overlapAgents {
		overlapWG.Add(1)
		go func() {
			defer overlapWG.Done()
			for range 5 {
				resp, err := http.Get(routeURL + "/v1/overlap")
				if err != nil {
					overlapErrs <- err
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusServiceUnavailable {
					overlapErrs <- fmt.Errorf("overlapping status = %d, want 503", resp.StatusCode)
					return
				}
				if got := resp.Header.Get("Retry-After"); got != "2" {
					overlapErrs <- fmt.Errorf("overlapping Retry-After = %q, want %q", got, "2")
					return
				}
			}
		}()
	}
	overlapWG.Wait()
	close(overlapErrs)
	for err := range overlapErrs {
		t.Fatal(err)
	}

	// Prepare must still be waiting for the already-admitted SSE stream.
	select {
	case err := <-prepared:
		t.Fatalf("Prepare returned before in-flight SSE stream finished: %v", err)
	default:
	}
	if got := proxy.ActiveRequests(); got != 1 {
		t.Fatalf("ActiveRequests during overlapping arrivals = %d, want 1", got)
	}

	// Finish the original SSE stream; Prepare must complete immediately rather than waiting for the 10s grace.
	releaseAt := time.Now()
	close(releaseStream)
	if err := <-streamDone; err != nil {
		t.Fatalf("in-flight SSE stream failed: %v", err)
	}
	if !strings.Contains(streamBody, "part-1") || !strings.Contains(streamBody, "part-2") {
		t.Fatalf("in-flight SSE body = %q, want part-1 and part-2", streamBody)
	}

	select {
	case err := <-prepared:
		if err != nil {
			t.Fatalf("Prepare failed after in-flight stream completed: %v", err)
		}
		if elapsed := time.Since(releaseAt); elapsed > 2*time.Second {
			t.Fatalf("Prepare took %s after in-flight stream finished (starved toward 10s grace)", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Prepare did not unblock after in-flight SSE stream finished")
	}
}

func TestResidentReloadPrepareWithoutModelRelayUnchanged(t *testing.T) {
	reload := &node.ResidentReload{}
	reload.SetGrace(time.Second)

	if err := reload.Prepare(context.Background()); err != nil {
		t.Fatalf("Prepare without ModelRelay failed: %v", err)
	}
	if reload.Freeze(true) {
		reload.Resume()
	} else {
		reload.Resume()
	}
}

// Property test (#53367, REVIEW.md / server/REVIEW.md): verifies ResidentReload + ModelRelayProxy drain protocol
// across randomized sequences of Freeze(onlyIdle), Prepare(cancel / grace expiry / natural drain), Resume, and
// concurrent probe requests.
func TestResidentReloadModelRelayProtocolRapid(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/hold" {
			flusher := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "open\n")
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer upstream.Close()

	proxy := netdiag.NewModelRelayProxy(nil)
	defer proxy.Close()
	bindReloadModelRelayProxy(t, proxy, upstream)
	routeURL := proxy.RouteURL("rapid_gw")

	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   3 * time.Second,
	}

	probe := func() (int, string, error) {
		resp, err := client.Get(routeURL + "/v1/probe")
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, resp.Header.Get("Retry-After"), nil
	}

	rapid.Check(t, func(rt *rapid.T) {
		reload := &node.ResidentReload{}
		reload.SetModelRelay(proxy)
		reload.Resume()

		var activeCancels []context.CancelFunc
		var activeWG sync.WaitGroup
		defer func() {
			for _, c := range activeCancels {
				c()
			}
			activeWG.Wait()
			reload.Resume()
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			deadline := time.After(2 * time.Second)
			for proxy.ActiveRequests() != 0 {
				select {
				case <-ticker.C:
				case <-deadline:
					rt.Fatalf("cleanup leaked ActiveRequests = %d", proxy.ActiveRequests())
				}
			}
		}()

		frozen := false
		steps := rapid.IntRange(4, 12).Draw(rt, "steps")
		for step := range steps {
			op := rapid.SampledFrom([]string{
				"start_stream",
				"stop_stream",
				"freeze_idle",
				"resume",
				"prepare_cancel",
				"prepare_complete",
			}).Draw(rt, fmt.Sprintf("op_%d", step))

			switch op {
			case "start_stream":
				if frozen {
					status, retryAfter, err := probe()
					if err != nil {
						rt.Fatalf("probe while frozen failed: %v", err)
					}
					if status != http.StatusServiceUnavailable || retryAfter != "2" {
						rt.Fatalf("probe while frozen = (%d, %q), want (503, \"2\")", status, retryAfter)
					}
					continue
				}
				before := proxy.ActiveRequests()
				reqCtx, reqCancel := context.WithCancel(context.Background())
				started := make(chan struct{})
				activeWG.Add(1)
				go func() {
					defer activeWG.Done()
					req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, routeURL+"/v1/hold", nil)
					if err != nil {
						close(started)
						return
					}
					resp, err := client.Do(req)
					if err != nil {
						close(started)
						return
					}
					defer resp.Body.Close()
					var one [1]byte
					_, _ = resp.Body.Read(one[:])
					close(started)
					_, _ = io.Copy(io.Discard, resp.Body)
				}()
				<-started
				activeCancels = append(activeCancels, reqCancel)
				if got := proxy.ActiveRequests(); got != before+1 {
					rt.Fatalf("ActiveRequests after start_stream = %d, want %d", got, before+1)
				}

			case "stop_stream":
				if len(activeCancels) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(activeCancels)-1).Draw(rt, fmt.Sprintf("stop_%d", step))
				cancel := activeCancels[idx]
				activeCancels = append(activeCancels[:idx], activeCancels[idx+1:]...)
				cancel()
				ticker := time.NewTicker(5 * time.Millisecond)
				deadline := time.After(2 * time.Second)
				for proxy.ActiveRequests() != len(activeCancels) {
					select {
					case <-ticker.C:
					case <-deadline:
						ticker.Stop()
						rt.Fatalf("ActiveRequests = %d, want %d", proxy.ActiveRequests(), len(activeCancels))
					}
				}
				ticker.Stop()

			case "freeze_idle":
				got := reload.Freeze(true)
				if len(activeCancels) > 0 {
					if got {
						rt.Fatal("Freeze(true) succeeded while streams were active")
					}
				} else {
					if !got {
						rt.Fatal("Freeze(true) failed while idle")
					}
					frozen = true
				}

			case "resume":
				reload.Resume()
				frozen = false
				status, _, err := probe()
				if err != nil {
					rt.Fatalf("probe after Resume failed: %v", err)
				}
				if status != http.StatusOK {
					rt.Fatalf("probe after Resume = %d, want 200", status)
				}

			case "prepare_cancel":
				if len(activeCancels) == 0 {
					continue
				}
				reload.SetGrace(0)
				pctx, pcancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- reload.Prepare(pctx) }()
				// Wait until Prepare has paused new admission, verify 503 + Retry-After: 2, then cancel.
				ticker := time.NewTicker(5 * time.Millisecond)
				deadline := time.After(2 * time.Second)
				for {
					status, retryAfter, err := probe()
					if err == nil && status == http.StatusServiceUnavailable && retryAfter == "2" {
						break
					}
					select {
					case <-ticker.C:
					case <-deadline:
						ticker.Stop()
						rt.Fatalf("Prepare did not pause admission; last probe = (%d, %q, %v)", status, retryAfter, err)
					}
				}
				ticker.Stop()
				pcancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					rt.Fatalf("canceled Prepare err = %v, want context.Canceled", err)
				}
				// Canceled Prepare must always Resume admission.
				frozen = false
				status, _, err := probe()
				if err != nil || status != http.StatusOK {
					rt.Fatalf("probe after canceled Prepare = (%d, %v), want (200, nil)", status, err)
				}

			case "prepare_complete":
				if len(activeCancels) == 0 {
					reload.SetGrace(time.Second)
					if err := reload.Prepare(context.Background()); err != nil {
						rt.Fatalf("idle Prepare failed: %v", err)
					}
				} else {
					// Bounded grace: Prepare must pause admission immediately and return cleanly at expiry.
					reload.SetGrace(30 * time.Millisecond)
					if err := reload.Prepare(context.Background()); err != nil {
						rt.Fatalf("grace-bounded Prepare failed: %v", err)
					}
				}
				frozen = true
				status, retryAfter, err := probe()
				if err != nil || status != http.StatusServiceUnavailable || retryAfter != "2" {
					rt.Fatalf("probe after completed Prepare = (%d, %q, %v), want (503, \"2\", nil)", status, retryAfter, err)
				}
			}
		}
	})
}
