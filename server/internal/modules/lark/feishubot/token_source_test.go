package feishubot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// sentinelTenant is the tenant token the fake extension supplies: it may go only into Authorization headers.
const sentinelTenant = "synthetic-tenant-token-5be0"

// fakeTokens is an extension supplying the app's tokens; it counts its calls.
type fakeTokens struct {
	tenants, endpoints atomic.Int32
	lifetime           time.Duration
	url                string
	ping               time.Duration
	err                error
	noToken            bool
}

func (f *fakeTokens) TenantToken(context.Context) (string, time.Duration, error) {
	f.tenants.Add(1)
	if f.err != nil {
		return "", 0, f.err
	}
	if f.noToken {
		return "", time.Hour, nil
	}
	return sentinelTenant, f.lifetime, nil
}

func (f *fakeTokens) Endpoint(context.Context) (string, time.Duration, error) {
	f.endpoints.Add(1)
	if f.err != nil {
		return "", 0, f.err
	}
	return f.url, f.ping, nil
}

// platformWithoutSecrets serves bot info for the sentinel token and fails the test on the secret token exchange, the
// secret long-connection endpoint, or anything carrying a secret or Basic authentication.
func platformWithoutSecrets(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		for _, bad := range []string{"app_secret", "client_secret", "AppSecret"} {
			if strings.Contains(string(body), bad) {
				t.Errorf("%s %s carries %s", r.Method, r.URL.Path, bad)
			}
		}
		if _, _, ok := r.BasicAuth(); ok {
			t.Errorf("%s %s uses Basic authentication", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal", "/callback/ws/endpoint":
			t.Errorf("%s was called with tokens from an extension", r.URL.Path)
			http.Error(w, "no", http.StatusBadRequest)
		case "/open-apis/bot/v3/info":
			if got := r.Header.Get("Authorization"); got != "Bearer "+sentinelTenant {
				t.Errorf("bot info authorization = %q", got)
			}
			okJSON(w, map[string]any{"code": 0, "bot": map[string]any{"app_name": "Test bot", "open_id": "ou_bot"}})
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The tenant token comes from the extension, once, and is kept for its lifetime like one exchanged with the secret;
// a forced refresh asks it again.
func TestTenantTokenFromTokenSourceIsKept(t *testing.T) {
	srv := platformWithoutSecrets(t)
	src := &fakeTokens{lifetime: 2 * time.Hour}
	c := NewWithTokens("cli_test", src, srv.URL)
	for range 3 {
		info, err := c.BotInfo(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if info.Name != "Test bot" {
			t.Fatalf("info = %+v", info)
		}
	}
	if n := src.tenants.Load(); n != 1 {
		t.Fatalf("token source asked %d times for three calls, want 1 (the token is kept)", n)
	}
	if _, err := c.tenantToken(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if n := src.tenants.Load(); n != 2 {
		t.Fatalf("a forced refresh asked %d times in all, want 2", n)
	}
}

// A short lifetime is not trusted past itself: the next call asks again (at least a minute is kept).
func TestTenantTokenFromTokenSourceShortLifetime(t *testing.T) {
	src := &fakeTokens{lifetime: time.Second}
	c := NewWithTokens("cli_test", src, "https://open.example.invalid")
	_, expires, err := c.fetchTenantToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(expires); d > 61*time.Second || d < 59*time.Second {
		t.Fatalf("kept for %s, want a minute", d)
	}
}

// The extension's failure is the call's: there is no secret to fall back to and no exchange is attempted.
func TestTenantTokenFromTokenSourceFailureIsFinal(t *testing.T) {
	srv := platformWithoutSecrets(t)
	boom := errors.New("provider says no")
	src := &fakeTokens{err: boom}
	c := NewWithTokens("cli_test", src, srv.URL)
	if _, err := c.BotInfo(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the provider's", err)
	}
	empty := NewWithTokens("cli_test", &fakeTokens{noToken: true}, srv.URL)
	if _, err := empty.BotInfo(t.Context()); err == nil {
		t.Fatal("an empty token was accepted")
	}
}

// The long connection's address comes from the extension on every connect, with its ping interval; callbacks count
// as official only on the two clouds.
func TestEndpointFromTokenSource(t *testing.T) {
	src := &fakeTokens{url: "wss://events.example.invalid/ws?service_id=7", ping: 90 * time.Second}
	for _, tc := range []struct {
		domain   string
		official bool
	}{{DomainFeishu, true}, {DomainLark, true}, {"https://open.example.invalid", false}} {
		conn := NewConn(NewWithTokens("cli_test", src, tc.domain), nil, nil)
		raw, cfg, official, err := conn.endpoint(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if raw != src.url || cfg == nil || cfg.PingInterval != 90 || official != tc.official {
			t.Fatalf("%s: endpoint = %q %+v %v", tc.domain, raw, cfg, official)
		}
	}
	if n := src.endpoints.Load(); n != 3 {
		t.Fatalf("asked %d times, want once per connect", n)
	}
	failing := NewConn(NewWithTokens("cli_test", &fakeTokens{err: errors.New("down")}, DomainFeishu), nil, nil)
	if _, _, _, err := failing.endpoint(t.Context()); err == nil {
		t.Fatal("a failing source gave an address")
	}
	noAddress := NewConn(NewWithTokens("cli_test", &fakeTokens{}, DomainFeishu), nil, nil)
	if _, _, _, err := noAddress.endpoint(t.Context()); err == nil {
		t.Fatal("an empty address was accepted")
	}
}
