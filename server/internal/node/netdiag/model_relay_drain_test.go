package netdiag

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestModelRelayActiveTrackingStreamingAndIdleNotify(t *testing.T) {
	firstChunkSent := make(chan struct{})
	releaseStream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: chunk-1\n\n")
		flusher.Flush()
		close(firstChunkSent)
		select {
		case <-releaseStream:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, "data: chunk-2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	p := NewModelRelayProxy(nil)
	defer p.Close()
	bindFakeModelRelayManager(t, p, upstream, true)

	idleSignals := make(chan struct{}, 4)
	p.SetIdleNotifier(func() {
		select {
		case idleSignals <- struct{}{}:
		default:
		}
	})

	routeURL := p.RouteURL("claude_stream")
	if routeURL == "" {
		t.Fatal("RouteURL returned empty")
	}

	if got := p.ActiveRequests(); got != 0 {
		t.Fatalf("initial ActiveRequests = %d, want 0", got)
	}

	reqDone := make(chan error, 1)
	var body string
	go func() {
		resp, err := http.Get(routeURL + "/v1/messages")
		if err != nil {
			reqDone <- err
			return
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		body = string(raw)
		if err != nil {
			reqDone <- err
			return
		}
		if resp.StatusCode != http.StatusOK {
			reqDone <- fmt.Errorf("status = %d, want 200", resp.StatusCode)
			return
		}
		reqDone <- nil
	}()

	select {
	case <-firstChunkSent:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upstream SSE first chunk")
	}

	if got := p.ActiveRequests(); got != 1 {
		t.Fatalf("ActiveRequests during streaming = %d, want 1", got)
	}
	if p.TryFreezeAdmission(true) {
		t.Fatal("TryFreezeAdmission(true) succeeded while a streaming request was active")
	}

	waitDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		waitDone <- p.WaitIdle(ctx)
	}()

	select {
	case err := <-waitDone:
		t.Fatalf("WaitIdle returned early while stream was active: %v", err)
	default:
	}

	close(releaseStream)

	if err := <-reqDone; err != nil {
		t.Fatalf("streaming request failed: %v", err)
	}
	if !strings.Contains(body, "chunk-1") || !strings.Contains(body, "chunk-2") {
		t.Fatalf("stream body = %q, want both chunk-1 and chunk-2", body)
	}
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("WaitIdle failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WaitIdle did not return after stream ended")
	}
	select {
	case <-idleSignals:
	case <-time.After(time.Second):
		t.Fatal("idle notifier was not invoked when active requests reached zero")
	}
	if got := p.ActiveRequests(); got != 0 {
		t.Fatalf("ActiveRequests after stream completion = %d, want 0", got)
	}
	if !p.TryFreezeAdmission(true) {
		t.Fatal("TryFreezeAdmission(true) failed after all requests drained")
	}
}

func TestModelRelayActiveTrackingConcurrentCancelErrorAndPause(t *testing.T) {
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hold":
			flusher := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "open\n")
			flusher.Flush()
			started <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, "done\n")
			flusher.Flush()
		case "/bad-redirect":
			w.Header().Set("Location", "https://evil.example.com/steal")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "ok")
		}
	}))
	defer upstream.Close()

	p := NewModelRelayProxy(nil)
	defer p.Close()
	disconnect, _ := bindFakeModelRelayManager(t, p, upstream, true)
	routeURL := p.RouteURL("claude_multi")
	if routeURL == "" {
		t.Fatal("RouteURL returned empty")
	}

	// Start 3 concurrent streaming requests: cancel 1 client-side and let 2 finish normally.
	const total = 3
	cancelCtx, cancelOne := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var okCount atomic.Int32
	for i := range total {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			if idx == 0 {
				ctx = cancelCtx
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, routeURL+"/hold", nil)
			if err != nil {
				return
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if _, err := io.ReadAll(resp.Body); err == nil && resp.StatusCode == http.StatusOK {
				okCount.Add(1)
			}
		}(i)
	}

	for range total {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for concurrent streams to start")
		}
	}
	if got := p.ActiveRequests(); got != total {
		t.Fatalf("ActiveRequests with %d concurrent streams = %d", total, got)
	}

	// Cancel one request mid-stream and confirm active drops by 1 without leaking.
	cancelOne()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	for p.ActiveRequests() != total-1 {
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatalf("ActiveRequests after canceling one stream = %d, want %d", p.ActiveRequests(), total-1)
		}
	}

	// Release remaining two streams.
	close(release)
	wg.Wait()
	if okCount.Load() != total-1 {
		t.Fatalf("completed streams = %d, want %d", okCount.Load(), total-1)
	}
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer waitCancel()
	if err := p.WaitIdle(waitCtx); err != nil {
		t.Fatalf("WaitIdle after concurrent streams: %v", err)
	}
	if got := p.ActiveRequests(); got != 0 {
		t.Fatalf("ActiveRequests after all streams ended = %d, want 0", got)
	}

	// Trigger upstream ModifyResponse error (unsafe redirect -> 502) and verify active returns to 0.
	resp, err := http.Get(routeURL + "/bad-redirect")
	if err != nil {
		t.Fatalf("bad-redirect request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("bad-redirect status = %d, want 502", resp.StatusCode)
	}
	if got := p.ActiveRequests(); got != 0 {
		t.Fatalf("ActiveRequests after error response = %d, want 0", got)
	}

	// Verify PauseAdmission rejects new requests with 503 + Retry-After: 2 and ResumeAdmission restores 200.
	p.PauseAdmission()
	resp, err = http.Get(routeURL + "/ok")
	if err != nil {
		t.Fatalf("paused request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("paused status = %d, want 503", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("paused Retry-After = %q, want %q", got, "2")
	}
	if got := p.ActiveRequests(); got != 0 {
		t.Fatalf("ActiveRequests after paused rejection = %d, want 0", got)
	}

	p.ResumeAdmission()
	resp, err = http.Get(routeURL + "/ok")
	if err != nil {
		t.Fatalf("resumed request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resumed status = %d, want 200", resp.StatusCode)
	}

	// Disconnect manager link (503 via dialStream errModelRelayOffline) and verify active returns to 0.
	disconnect()
	resp, err = http.Get(routeURL + "/ok")
	if err != nil {
		t.Fatalf("offline request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("offline status = %d, want 503", resp.StatusCode)
	}
	if got := p.ActiveRequests(); got != 0 {
		t.Fatalf("ActiveRequests after offline 503 = %d, want 0", got)
	}
}

func TestModelRelayActiveTrackingPanicRecoversCount(t *testing.T) {
	p := NewModelRelayProxy(nil)
	defer p.Close()

	release, ok := p.enterRelayRequest()
	if !ok {
		t.Fatal("enterRelayRequest unexpectedly refused")
	}
	if got := p.ActiveRequests(); got != 1 {
		t.Fatalf("ActiveRequests = %d, want 1", got)
	}
	func() {
		defer func() { _ = recover() }()
		defer release()
		panic("simulated handler panic")
	}()
	if got := p.ActiveRequests(); got != 0 {
		t.Fatalf("ActiveRequests after panic = %d, want 0", got)
	}
}

// Property test (#53367, REVIEW.md / server/REVIEW.md): verifies ModelRelayProxy admission state machine invariants
// (enterRelayRequest, leaveRelayRequest, PauseAdmission, ResumeAdmission, TryFreezeAdmission(onlyIdle), WaitIdle,
// and idle notifier) across arbitrary sequences of transitions.
func TestModelRelayAdmissionStateMachineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := NewModelRelayProxy(nil)
		defer p.Close()

		var idleNotifies atomic.Int32
		p.SetIdleNotifier(func() {
			idleNotifies.Add(1)
		})

		var releases []func()
		paused := false
		expectedIdleNotifies := int32(0)

		steps := rapid.IntRange(10, 60).Draw(rt, "steps")
		for step := range steps {
			op := rapid.SampledFrom([]string{
				"enter",
				"leave",
				"pause",
				"resume",
				"try_freeze_idle",
				"try_freeze_force",
				"wait_idle",
			}).Draw(rt, fmt.Sprintf("op_%d", step))

			switch op {
			case "enter":
				rel, ok := p.enterRelayRequest()
				if paused {
					if ok || rel != nil {
						rt.Fatal("enterRelayRequest admitted request while paused")
					}
				} else {
					if !ok || rel == nil {
						rt.Fatal("enterRelayRequest refused request while unpaused")
					}
					releases = append(releases, rel)
				}

			case "leave":
				if len(releases) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(releases)-1).Draw(rt, fmt.Sprintf("leave_%d", step))
				rel := releases[idx]
				releases = append(releases[:idx], releases[idx+1:]...)
				rel()
				if len(releases) == 0 {
					expectedIdleNotifies++
				}

			case "pause":
				p.PauseAdmission()
				paused = true

			case "resume":
				p.ResumeAdmission()
				paused = false

			case "try_freeze_idle":
				got := p.TryFreezeAdmission(true)
				if len(releases) > 0 {
					if got {
						rt.Fatal("TryFreezeAdmission(true) succeeded with active requests")
					}
					// Must not mutate paused state when refusing due to active requests.
					p.mu.Lock()
					gotPaused := p.paused
					p.mu.Unlock()
					if gotPaused != paused {
						rt.Fatalf("TryFreezeAdmission(true) mutated paused from %v to %v while active", paused, gotPaused)
					}
				} else {
					if !got {
						rt.Fatal("TryFreezeAdmission(true) failed when idle")
					}
					paused = true
				}

			case "try_freeze_force":
				if !p.TryFreezeAdmission(false) {
					rt.Fatal("TryFreezeAdmission(false) unexpectedly failed")
				}
				paused = true

			case "wait_idle":
				if len(releases) == 0 {
					if err := p.WaitIdle(context.Background()); err != nil {
						rt.Fatalf("WaitIdle while idle returned %v", err)
					}
				} else {
					cctx, cancel := context.WithCancel(context.Background())
					cancel()
					if err := p.WaitIdle(cctx); err == nil {
						rt.Fatal("WaitIdle with canceled context succeeded while active")
					}
				}
			}

			if got := p.ActiveRequests(); got != len(releases) {
				rt.Fatalf("ActiveRequests = %d, want %d", got, len(releases))
			}
			if got := idleNotifies.Load(); got != expectedIdleNotifies {
				rt.Fatalf("idleNotifies = %d, want %d", got, expectedIdleNotifies)
			}
			p.mu.Lock()
			gotPaused := p.paused
			gotIdleChanNil := p.activeIdle == nil
			p.mu.Unlock()
			if gotPaused != paused {
				rt.Fatalf("paused = %v, want %v", gotPaused, paused)
			}
			if len(releases) == 0 && !gotIdleChanNil {
				rt.Fatal("activeIdle must be nil when idle")
			}
			if len(releases) > 0 && gotIdleChanNil {
				rt.Fatal("activeIdle must be non-nil while active")
			}
		}

		// Drain remaining active requests concurrently with WaitIdle.
		if len(releases) > 0 {
			waitDone := make(chan error, 1)
			go func() {
				wctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				waitDone <- p.WaitIdle(wctx)
			}()
			for _, rel := range releases {
				rel()
			}
			releases = nil
			expectedIdleNotifies++
			select {
			case err := <-waitDone:
				if err != nil {
					rt.Fatalf("final WaitIdle failed: %v", err)
				}
			case <-time.After(2 * time.Second):
				rt.Fatal("final WaitIdle deadlocked")
			}
		}
		if got := p.ActiveRequests(); got != 0 {
			rt.Fatalf("final ActiveRequests = %d, want 0", got)
		}
		if got := idleNotifies.Load(); got != expectedIdleNotifies {
			rt.Fatalf("final idleNotifies = %d, want %d", got, expectedIdleNotifies)
		}
	})
}
