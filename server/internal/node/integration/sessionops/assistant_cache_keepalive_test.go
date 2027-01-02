package sessionops_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/warmtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const integrationCacheFixtureBody = `{"model":"example-model","system":[{"type":"text","text":"fixture prompt","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"fixture"}],"max_tokens":100,"stream":true}`

func TestAssistantCacheClearAndManagedHTTPSKeepaliveProxy(t *testing.T) {
	n := startNode(t, nil)
	n.setOnRequest(func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
		if method == "launchers.pull" {
			return map[string]any{
				"launchers": []proto.ManagedLauncher{{
					Name: "gw", Kind: "api", BaseURL: "https://gateway.example/anthropic", Model: "example-model",
				}},
			}, true, nil
		}
		return nil, false, nil
	})
	n.configure()
	installStartClaude(t, startClaudeScript)

	// assistant.cache_clear RPC accepts policy toggles and per-session clears cleanly.
	for _, enabled := range []bool{false, true} {
		if res := n.call("assistant.cache_clear", map[string]any{
			"session_id":              "11111111-2222-4333-8444-555555555555",
			"cache_keepalive_enabled": enabled,
		}); res.result == "" {
			t.Fatalf("assistant.cache_clear enabled=%v failed: %+v", enabled, res)
		}
	}
}

func TestAssistantCacheWarmShellLauncherEndToEnd(t *testing.T) {
	n := startNode(t, nil)
	home := os.Getenv("HOME")
	startBashOnlyPATH(t)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	wirePy := filepath.Join(home, "cache-wire.py")
	if err := os.WriteFile(wirePy, []byte(warmtest.WirePython), 0o600); err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(startClaudeScript, `*'"type":"user"'*)`, `*'"type":"user"'*)`+"\n      python3 '"+wirePy+"' \"$@\"", 1)
	fakeexe.WriteMode(t, filepath.Join(bin, "claude"), script, 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CACHE_FIXTURE_BODY", integrationCacheFixtureBody)

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"example-model\",\"usage\":{\"input_tokens\":1,\"cache_creation_input_tokens\":2345}}}\n\n")
	}))
	defer upstream.Close()

	rc := "gw() { export ANTHROPIC_BASE_URL='" + upstream.URL + "'; command claude \"$@\"; }\n"
	for _, name := range []string{".bashrc", ".zshrc"} {
		p := filepath.Join(home, name)
		if err := os.WriteFile(p, []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
		settleFileAt(t, p, 3600e9)
	}
	n.configure()
	cwd := startAssistantDir()
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	policy := map[string]any{"enabled": true, "interval_minutes": 55, "max_requests": 24}
	res := n.call("assistant.send", map[string]any{
		"launcher":          "gw",
		"cwd":               cwd,
		"text":              "fixture",
		"is_main":           true,
		"model":             "example-model",
		"model_fingerprint": "cache-e2e",
		"cache_keepalive":   policy,
	})
	if res.result == "" {
		t.Fatalf("assistant.send failed: %+v", res)
	}
	var sent struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(res.result), &sent); err != nil || sent.SessionID == "" {
		t.Fatalf("unexpected send result %s: %v", res.result, err)
	}
	n.until("upstream request arrived through cache proxy", func() bool { return hits.Load() >= 1 })
	settingsPath := filepath.Join(filepath.Dir(n.socket), "launcher-settings", "assistant-compact-"+sent.SessionID+".json")
	rawSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read generated settings %s: %v", settingsPath, err)
	}
	var settingsDoc struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(rawSettings, &settingsDoc); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	base, _ := settingsDoc.Env["ANTHROPIC_BASE_URL"].(string)
	if !strings.HasPrefix(base, "http://127.0.0.1:") {
		t.Fatalf("settings ANTHROPIC_BASE_URL = %q, want loopback cache proxy", base)
	}
	if settingsDoc.Env[nodeassistant.PromptCaching1hEnv] != "1" {
		t.Fatalf("settings %s = %v, want \"1\"", nodeassistant.PromptCaching1hEnv, settingsDoc.Env[nodeassistant.PromptCaching1hEnv])
	}
}
