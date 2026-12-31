package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestProbeGatewayStatusHeadersAndNoRedirect(t *testing.T) {
	var sawAPIKey, sawCustom string
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAPIKey = r.Header.Get("X-Api-Key")
		sawCustom = r.Header.Get("X-Trace")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_1"}`))
	}))
	defer okSrv.Close()

	if !ProbeGateway(context.Background(), okSrv.URL, "sk-test", "claude-opus-5-5", "X-Trace: probe-ok") {
		t.Fatal("expected 200 OK probe to succeed")
	}
	if sawAPIKey != "sk-test" || sawCustom != "probe-ok" {
		t.Fatalf("headers = (apiKey=%q, trace=%q), want (sk-test, probe-ok)", sawAPIKey, sawCustom)
	}

	// A 3xx redirect must NOT be followed to a 200 target; ProbeGateway uses ErrUseLastResponse.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, okSrv.URL, http.StatusFound)
	}))
	defer redirSrv.Close()
	if ProbeGateway(context.Background(), redirSrv.URL, "sk-test", "claude-opus-5-5", "") {
		t.Fatal("302 redirect to a 200 server must not count as gateway availability")
	}

	// 503 fails.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()
	if ProbeGateway(context.Background(), failSrv.URL, "sk-test", "claude-opus-5-5", "") {
		t.Fatal("503 response must fail availability probe")
	}
}

func TestLauncherGatewayConfigDirAndEnvPrecedence(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	if got := LauncherGatewayConfigDir(nil, home); got != filepath.Join(home, ".claude") {
		t.Fatalf("default config dir = %q", got)
	}
	custom := filepath.Join(home, "custom-claude")
	if got := LauncherGatewayConfigDir(map[string]string{"CLAUDE_CONFIG_DIR": custom}, home); got != custom {
		t.Fatalf("explicit config dir = %q, want %q", got, custom)
	}

	base, key, hdrs := W122GatewayEnv(
		map[string]string{"ANTHROPIC_BASE_URL": "https://env.example", "ANTHROPIC_API_KEY": "env-key", "ANTHROPIC_CUSTOM_HEADERS": "X-Env: 1"},
		map[string]string{"ANTHROPIC_CUSTOM_HEADERS": ""}, // explicit empty flag clears lower headers
		map[string]string{"ANTHROPIC_BASE_URL": "https://user.example", "ANTHROPIC_CUSTOM_HEADERS": "X-User: 1"},
	)
	if base != "https://user.example" || key != "env-key" || hdrs != "" {
		t.Fatalf("W122GatewayEnv = (%q, %q, %q)", base, key, hdrs)
	}
}
