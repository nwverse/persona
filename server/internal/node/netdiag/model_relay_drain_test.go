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
