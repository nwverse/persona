package link

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A planned manager stop closes the control link with 1001. While the manager is away, the hub answers new control
// handshakes with 503 assistant_offline. The link must not let the usual exponential backoff grow during that episode:
// the test wakes each wait immediately and checks the retry interval published to the UI.
func TestLinkKeepsPlannedManagerOutageRetriesShort(t *testing.T) {
	var attempts atomic.Int32
	const offlineAttempts = 8
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Header.Get("Authorization") != "Bearer jd_x" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		n := attempts.Add(1)
		if n == 1 {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_, _, _ = conn.Read(r.Context())
			_ = conn.Close(websocket.StatusGoingAway, "manager stopping")
			return
		}
		if n <= offlineAttempts {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"code":"assistant_offline","error":"the manager is not connected"}`)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	check := make(chan struct{}, 1)
	statuses := runAgainst(t, srv, "jd_x", Options{Check: check})
	for range offlineAttempts {
		status := waitFor(t, statuses, inState("waiting"))
		if status.Retry == nil {
			t.Fatalf("waiting status has no retry time: %+v", status)
		}
		if wait := time.Until(*status.Retry); wait > 2*time.Second {
			t.Fatalf("planned manager outage retry = %s, want a short bounded interval", wait)
		}
		select {
		case check <- struct{}{}:
		default:
		}
	}

	waitFor(t, statuses, inState("connected"))
	if got := attempts.Load(); got < offlineAttempts+1 {
		t.Fatalf("hub saw %d control attempts, want at least %d", got, offlineAttempts+1)
	}
}

func TestLinkReconnectsPromptlyAfterASeveralMinutePlannedOutage(t *testing.T) {
	prevRetry, prevJitter := managerOfflineRetry, managerOfflineJitter
	managerOfflineRetry = 10 * time.Millisecond
	managerOfflineJitter = 0
	t.Cleanup(func() { managerOfflineRetry, managerOfflineJitter = prevRetry, prevJitter })

	const offlineAttempts = 12
	var attempts atomic.Int32
	var recoveredAt atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Header.Get("Authorization") != "Bearer jd_x" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		// Model the hub's ~150 ms round trip while the manager is down and while it accepts the replacement.
		latency := time.NewTimer(150 * time.Millisecond)
		<-latency.C
		n := attempts.Add(1)
		if n == 1 {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_, _, _ = conn.Read(r.Context())
			_ = conn.Close(websocket.StatusGoingAway, "manager stopping")
			return
		}
		if n <= offlineAttempts {
			if n == offlineAttempts {
				recoveredAt.Store(time.Now().UnixNano())
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"code":"assistant_offline"}`)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	statuses := runAgainst(t, srv, "jd_x", Options{})
	waitCondition(t, 5*time.Second, "the planned outage attempts", func() bool {
		return attempts.Load() >= offlineAttempts
	})
	recovery := time.Unix(0, recoveredAt.Load())
	var connectedAt time.Time
	for {
		select {
		case status := <-statuses:
			if status.State == "connected" && status.Since != nil && !status.Since.Before(recovery) {
				connectedAt = *status.Since
				goto done
			}
		case <-time.After(5 * time.Second):
			t.Fatal("link did not reconnect after the manager returned")
		}
	}
done:
	if elapsed := connectedAt.Sub(recovery); elapsed > 2*time.Second {
		t.Fatalf("reconnected %s after manager recovery, want well under 15 seconds", elapsed)
	}
}

func TestPlannedOutageRetriesFallBackToBackoffAfterBudget(t *testing.T) {
	prevRetry, prevJitter, prevMax := managerOfflineRetry, managerOfflineJitter, plannedOutageMax
	managerOfflineRetry = 10 * time.Millisecond
	managerOfflineJitter = 0
	plannedOutageMax = time.Hour
	t.Cleanup(func() {
		managerOfflineRetry, managerOfflineJitter, plannedOutageMax = prevRetry, prevJitter, prevMax
	})

	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Header.Get("Authorization") != "Bearer jd_x" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		n := attempts.Add(1)
		if n == 1 {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_, _, _ = conn.Read(r.Context())
			_ = conn.Close(websocket.StatusGoingAway, "manager stopping")
			return
		}
		if n <= 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"code":"assistant_offline"}`)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	check := make(chan struct{}, 1)
	statuses := runAgainst(t, srv, "jd_x", Options{Check: check})
	first := waitFor(t, statuses, inState("waiting"))
	if first.Retry == nil || time.Until(*first.Retry) > 2*time.Second {
		t.Fatalf("planned outage retry = %+v, want short bounded interval", first.Retry)
	}

	plannedOutageMax = -time.Second // the outage budget has elapsed
	select {
	case check <- struct{}{}:
	default:
	}
	expired := waitFor(t, statuses, inState("waiting"))
	if expired.Retry == nil || time.Until(*expired.Retry) < 400*time.Millisecond {
		t.Fatalf("retry after outage budget = %+v, want ordinary exponential backoff", expired.Retry)
	}

	select {
	case check <- struct{}{}:
	default:
	}
	waitFor(t, statuses, inState("connected"))
}

func TestPlannedOutageCloseRefusedUsesOrdinaryBackoff(t *testing.T) {
	prevRetry, prevJitter := managerOfflineRetry, managerOfflineJitter
	managerOfflineRetry = 10 * time.Millisecond
	managerOfflineJitter = 0
	t.Cleanup(func() { managerOfflineRetry, managerOfflineJitter = prevRetry, prevJitter })

	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Header.Get("Authorization") != "Bearer jd_x" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		n := attempts.Add(1)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
		if n == 1 {
			_ = conn.Close(websocket.StatusGoingAway, "manager stopping")
		} else {
			_ = conn.Close(CloseRefused, "hello refused")
		}
	}))
	t.Cleanup(srv.Close)

	check := make(chan struct{}, 1)
	statuses := runAgainst(t, srv, "jd_x", Options{Check: check})
	waitFor(t, statuses, inState("waiting"))
	var waits []time.Duration
	for range 4 {
		select {
		case check <- struct{}{}:
		default:
		}
		status := waitFor(t, statuses, inState("waiting"))
		if status.Retry == nil {
			t.Fatalf("waiting status has no retry: %+v", status)
		}
		waits = append(waits, time.Until(*status.Retry))
	}
	if waits[len(waits)-1] < 4*time.Second || waits[len(waits)-1] >= refusedWait {
		t.Fatalf("4003 backoff waits = %v, want ordinary growing backoff below %s", waits, refusedWait)
	}
}

func TestStreamDialRetryableClassification(t *testing.T) {
	retry5s := 5 * time.Second
	retry10s := 10 * time.Second
	for _, tc := range []struct {
		name      string
		err       error
		he        *httpError
		want      bool
		wantRetry time.Duration
	}{
		{"timeout", context.DeadlineExceeded, nil, true, 0},
		{"network reset", &net.OpError{Err: io.EOF}, nil, true, 0},
		{"http 503", nil, &httpError{status: http.StatusServiceUnavailable, retry: retry5s}, true, retry5s},
		{"http 429", nil, &httpError{status: http.StatusTooManyRequests, retry: retry10s}, true, retry10s},
		{"http 401", nil, &httpError{status: http.StatusUnauthorized}, false, 0},
		{"http 404 with retry hint", nil, &httpError{status: http.StatusNotFound, retry: time.Hour}, false, 0},
		{"proxy 503", &proxyError{status: http.StatusServiceUnavailable, key: "entry_no_hub"}, nil, true, 0},
		{"proxy 429", &proxyError{status: http.StatusTooManyRequests, key: "entry_busy", retry: retry10s}, nil, true, retry10s},
		{"proxy auth", &proxyError{status: http.StatusProxyAuthRequired, key: "proxy_rejected"}, nil, false, 0},
		{"pin", errPin, nil, false, 0},
		{"certificate", &tls.CertificateVerificationError{}, nil, false, 0},
		{"url-wrapped proxy rejection", &url.Error{Op: "Get", URL: "https://proxy.example", Err: &proxyError{status: http.StatusProxyAuthRequired, key: "proxy"}}, nil, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, retryAfter := streamDialRetryable(tc.err, tc.he)
			if got != tc.want {
				t.Fatalf("streamDialRetryable(%v, %+v) = %v, want %v", tc.err, tc.he, got, tc.want)
			}
			if retryAfter != tc.wantRetry {
				t.Fatalf("Retry-After = %s, want %s", retryAfter, tc.wantRetry)
			}
		})
	}
}

func TestPlannedOutageStillRelevantRelayErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"gateway timeout", &proxyError{status: http.StatusGatewayTimeout, key: "entry_no_hub"}, true},
		{"service unavailable", &proxyError{status: http.StatusServiceUnavailable, key: "entry_no_hub"}, true},
		{"too many requests", &proxyError{status: http.StatusTooManyRequests, key: "entry_busy"}, true},
		{"proxy auth", &proxyError{status: http.StatusProxyAuthRequired, key: "proxy_rejected"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := plannedOutageStillRelevant(tc.err); got != tc.want {
				t.Fatalf("plannedOutageStillRelevant(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestManagerOfflineJoinedRetryHint(t *testing.T) {
	err := errors.Join(
		&httpError{status: http.StatusNotFound},
		&httpError{status: http.StatusServiceUnavailable, code: assistantwire.CodeAssistantOffline, retry: 7 * time.Second},
	)
	if got := managerRetryWait(err); got != 7*time.Second {
		t.Fatalf("managerRetryWait = %s, want 7s hint", got)
	}
}

func TestManagerOfflineErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"assistant offline", &httpError{status: http.StatusServiceUnavailable, code: "assistant_offline"}, true},
		{"other 503", &httpError{status: http.StatusServiceUnavailable}, false},
		{"rate limited", &httpError{status: http.StatusTooManyRequests}, false},
		{"joined", fmt.Errorf("routes: %w", &httpError{status: http.StatusServiceUnavailable, code: "assistant_offline"}), true},
		{"joined after 404", errors.Join(
			&httpError{status: http.StatusNotFound},
			&httpError{status: http.StatusServiceUnavailable, code: assistantwire.CodeAssistantOffline, retry: 5 * time.Second},
		), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := managerOffline(tc.err); got != tc.want {
				t.Fatalf("managerOffline(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
