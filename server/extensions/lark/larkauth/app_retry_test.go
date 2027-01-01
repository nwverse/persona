package larkauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
	"pgregory.net/rapid"
)

func stubTenantTokenSleep(t *testing.T, fn func(context.Context, time.Duration) error) {
	t.Helper()
	prev := tenantTokenSleep
	tenantTokenSleep = fn
	t.Cleanup(func() { tenantTokenSleep = prev })
}

func TestPermanentTenantTokenCode(t *testing.T) {
	for _, code := range []int{10003, 10014, 20001, 99991660, 99991665} {
		if !PermanentTenantTokenCode(code) {
			t.Errorf("PermanentTenantTokenCode(%d) = false, want true", code)
		}
	}
	for _, code := range []int{0, 99991661, 99991663, 99991664, 99991400, 99991403, 99991500, 230429, 429, 500} {
		if PermanentTenantTokenCode(code) {
			t.Errorf("PermanentTenantTokenCode(%d) = true, want false", code)
		}
	}
}

func TestTenantTokenPermanentAndQuotaErrorsFailFast(t *testing.T) {
	cases := []struct {
		code     int
		status   int
		wantKind wire.ErrorKind
	}{
		{10003, http.StatusBadRequest, wire.ErrKindAuth},
		{10014, http.StatusBadRequest, wire.ErrKindAuth},
		{20001, http.StatusBadRequest, wire.ErrKindAuth},
		{99991660, http.StatusBadRequest, wire.ErrKindAuth},
		{99991665, http.StatusBadRequest, wire.ErrKindAuth},
		{10003, http.StatusInternalServerError, wire.ErrKindAuth},
		{10014, http.StatusBadGateway, wire.ErrKindAuth},
		{20001, http.StatusServiceUnavailable, wire.ErrKindAuth},
		{99991660, http.StatusTooManyRequests, wire.ErrKindAuth},
		{99991665, http.StatusInternalServerError, wire.ErrKindAuth},
		{codeMonthlyQuotaExceeded, http.StatusBadRequest, wire.ErrKindOther},
		{codeMonthlyQuotaExceeded, http.StatusInternalServerError, wire.ErrKindOther},
		{codeMonthlyQuotaExceeded, http.StatusTooManyRequests, wire.ErrKindOther},
	}

	for _, tc := range cases {
		t.Run(fmt.Sprintf("code_%d_http_%d", tc.code, tc.status), func(t *testing.T) {
			var hits, sleeps atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"code":%d,"msg":"synthetic-secret-token"}`, tc.code)
			}))
			defer srv.Close()

			stubTenantTokenSleep(t, func(context.Context, time.Duration) error {
				sleeps.Add(1)
				return nil
			})

			client := NewClient(srv.Client(), time.Now, App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL}, nil)
			_, _, err := client.TenantToken(context.Background())

			var le *Error
			if !errors.As(err, &le) {
				t.Fatalf("err = %T (%v), want *Error", err, err)
			}
			if le.Kind != tc.wantKind || le.Code != tc.code {
				t.Fatalf("got kind=%q code=%d, want kind=%q code=%d", le.Kind, le.Code, tc.wantKind, tc.code)
			}
			if strings.Contains(le.Error(), "synthetic-secret-token") {
				t.Fatalf("error leaked provider message: %q", le.Error())
			}
			if hits.Load() != 1 || sleeps.Load() != 0 {
				t.Fatalf("hits=%d sleeps=%d, want 1/0 (fail fast)", hits.Load(), sleeps.Load())
			}
		})
	}
}

func TestTenantTokenTransientErrorsRetryAndRecover(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		headers  map[string]string
		wantKind wire.ErrorKind
		wantCode int
	}{
		{
			name:     "http_500_json_99991500",
			status:   http.StatusInternalServerError,
			body:     `{"code":99991500,"msg":"internal error"}`,
			wantKind: wire.ErrKindTransient,
			wantCode: codePlatformInternalError,
		},
		{
			name:     "http_502_json_99991500",
			status:   http.StatusBadGateway,
			body:     `{"code":99991500,"msg":"internal error"}`,
			wantKind: wire.ErrKindTransient,
			wantCode: codePlatformInternalError,
		},
		{
			name:     "http_503_json_unknown_code",
			status:   http.StatusServiceUnavailable,
			body:     `{"code":123456,"msg":"upstream transient"}`,
			wantKind: wire.ErrKindTransient,
			wantCode: 123456,
		},
		{
			name:     "http_200_json_99991500",
			status:   http.StatusOK,
			body:     `{"code":99991500,"msg":"internal error"}`,
			wantKind: wire.ErrKindTransient,
			wantCode: codePlatformInternalError,
		},
		{
			name:     "http_502_non_json",
			status:   http.StatusBadGateway,
			body:     `<html>bad gateway</html>`,
			wantKind: wire.ErrKindTransient,
			wantCode: 0,
		},
		{
			name:     "http_429_non_json",
			status:   http.StatusTooManyRequests,
			body:     `slow down`,
			headers:  map[string]string{"Retry-After": "1"},
			wantKind: wire.ErrKindRateLimited,
			wantCode: 0,
		},
		{
			name:     "http_400_json_99991400",
			status:   http.StatusBadRequest,
			body:     `{"code":99991400,"msg":"rate limited"}`,
			headers:  map[string]string{"X-Ogw-Ratelimit-Reset": "1"},
			wantKind: wire.ErrKindRateLimited,
			wantCode: codeRateLimited,
		},
		{
			name:     "http_400_json_230429",
			status:   http.StatusBadRequest,
			body:     `{"code":230429,"msg":"op rate limited"}`,
			headers:  map[string]string{"X-Ogw-Ratelimit-Reset": "2"},
			wantKind: wire.ErrKindRateLimited,
			wantCode: codeOpRateLimited,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/recovers", func(t *testing.T) {
			var hits atomic.Int32
			var waits []time.Duration
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) == 1 {
					for k, v := range tc.headers {
						w.Header().Set(k, v)
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"tok_ok","expire":7200}`)
			}))
			defer srv.Close()

			stubTenantTokenSleep(t, func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)
				return nil
			})

			client := NewClient(srv.Client(), time.Now, App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL}, nil)
			tok, exp, err := client.TenantToken(context.Background())
			if err != nil || tok != "tok_ok" || exp != 7200 {
				t.Fatalf("got (%q, %d, %v), want (tok_ok, 7200, nil)", tok, exp, err)
			}
			if hits.Load() != 2 || len(waits) != 1 {
				t.Fatalf("hits=%d waits=%v, want 2 hits and 1 wait", hits.Load(), waits)
			}
		})

		t.Run(tc.name+"/exhausts", func(t *testing.T) {
			var hits, sleeps atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			stubTenantTokenSleep(t, func(context.Context, time.Duration) error {
				sleeps.Add(1)
				return nil
			})

			client := NewClient(srv.Client(), time.Now, App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL}, nil)
			_, _, err := client.TenantToken(context.Background())
			var le *Error
			if !errors.As(err, &le) {
				t.Fatalf("err = %T (%v), want *Error", err, err)
			}
			if le.Kind != tc.wantKind || le.Code != tc.wantCode {
				t.Fatalf("got kind=%q code=%d, want kind=%q code=%d", le.Kind, le.Code, tc.wantKind, tc.wantCode)
			}
			if hits.Load() != tenantTokenAttempts || sleeps.Load() != tenantTokenAttempts-1 {
				t.Fatalf("hits=%d sleeps=%d, want %d/%d", hits.Load(), sleeps.Load(), tenantTokenAttempts, tenantTokenAttempts-1)
			}
		})
	}
}

func TestTenantTokenRetryBoundsAndFailFastEdges(t *testing.T) {
	t.Run("non_json_4xx_fails_fast", func(t *testing.T) {
		for _, status := range []int{http.StatusBadRequest, http.StatusForbidden} {
			var hits, sleeps atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				http.Error(w, "<html>rejected</html>", status)
			}))
			defer srv.Close()

			stubTenantTokenSleep(t, func(context.Context, time.Duration) error {
				sleeps.Add(1)
				return nil
			})

			client := NewClient(srv.Client(), time.Now, App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL}, nil)
			_, _, err := client.TenantToken(context.Background())
			var le *Error
			if !errors.As(err, &le) || le.Kind != wire.ErrKindOther {
				t.Fatalf("status=%d err=%v, want ErrKindOther", status, err)
			}
			if hits.Load() != 1 || sleeps.Load() != 0 {
				t.Fatalf("status=%d hits=%d sleeps=%d, want 1/0", status, hits.Load(), sleeps.Load())
			}
		}
	})

	t.Run("retry_after_above_cap_fails_fast", func(t *testing.T) {
		var hits, sleeps atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Retry-After", "61")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"code":99991400,"msg":"too many requests"}`)
		}))
		defer srv.Close()

		stubTenantTokenSleep(t, func(context.Context, time.Duration) error {
			sleeps.Add(1)
			return nil
		})

		client := NewClient(srv.Client(), time.Now, App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL}, nil)
		_, _, err := client.TenantToken(context.Background())
		var le *Error
		if !errors.As(err, &le) || le.Kind != wire.ErrKindRateLimited || le.RetryAfter != 61*time.Second {
			t.Fatalf("err = %v, want ErrKindRateLimited(61s)", err)
		}
		if hits.Load() != 1 || sleeps.Load() != 0 {
			t.Fatalf("hits=%d sleeps=%d, want 1/0", hits.Load(), sleeps.Load())
		}
	})

	t.Run("canceled_context_does_not_retry", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var hits, sleeps atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			cancel()
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":99991500,"msg":"internal error"}`)
		}))
		defer srv.Close()

		stubTenantTokenSleep(t, func(context.Context, time.Duration) error {
			sleeps.Add(1)
			return nil
		})

		client := NewClient(srv.Client(), time.Now, App{AppID: "cli_test", AppSecret: "synthetic", Open: srv.URL}, nil)
		if _, _, err := client.TenantToken(ctx); err == nil {
			t.Fatal("expected error")
		}
		if hits.Load() != 1 || sleeps.Load() != 0 {
			t.Fatalf("hits=%d sleeps=%d, want 1/0", hits.Load(), sleeps.Load())
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRapidTenantTokenRetryPolicy(t *testing.T) {
	statuses := []int{
		http.StatusOK,
		http.StatusBadRequest,
		http.StatusForbidden,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
	}
	codes := []int{
		10003, 10014, 20001, 99991660, 99991665,
		codeMonthlyQuotaExceeded,
		codeRateLimited,
		codeOpRateLimited,
		codePlatformInternalError,
		99991401, 123456,
	}

	rapid.Check(t, func(rt *rapid.T) {
		var hits, sleeps atomic.Int32
		stubTenantTokenSleep(t, func(context.Context, time.Duration) error {
			sleeps.Add(1)
			return nil
		})

		mode := rapid.SampledFrom([]string{"json", "non_json", "net_err"}).Draw(rt, "mode")
		status := rapid.SampledFrom(statuses).Draw(rt, "status")
		code := rapid.SampledFrom(codes).Draw(rt, "code")

		httpClient := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				hits.Add(1)
				switch mode {
				case "net_err":
					return nil, errors.New("synthetic dial timeout")
				case "non_json":
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader("<html>gateway</html>")),
					}, nil
				default:
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"code":%d,"msg":"synthetic"}`, code))),
					}, nil
				}
			}),
		}

		client := NewClient(httpClient, time.Now, App{AppID: "cli_test", AppSecret: "synthetic", Open: "https://open.example.invalid"}, nil)
		_, _, err := client.TenantToken(context.Background())
		if err == nil {
			rt.Fatal("expected error from failing token endpoint")
		}

		isTransientHTTP := status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
		isRetryableCode := code == codeRateLimited || code == codeOpRateLimited || code == codePlatformInternalError
		wantRetry := mode == "net_err" ||
			(mode == "non_json" && isTransientHTTP) ||
			(mode == "json" && !PermanentTenantTokenCode(code) && code != codeMonthlyQuotaExceeded && (isRetryableCode || isTransientHTTP))

		if wantRetry {
			if hits.Load() != tenantTokenAttempts || sleeps.Load() != tenantTokenAttempts-1 {
				rt.Fatalf("mode=%s status=%d code=%d: hits=%d sleeps=%d, want %d/%d",
					mode, status, code, hits.Load(), sleeps.Load(), tenantTokenAttempts, tenantTokenAttempts-1)
			}
		} else {
			if hits.Load() != 1 || sleeps.Load() != 0 {
				rt.Fatalf("mode=%s status=%d code=%d: hits=%d sleeps=%d, want 1/0",
					mode, status, code, hits.Load(), sleeps.Load())
			}
		}
	})
}
