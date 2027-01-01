package launchers

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/proto"
)

// When a managed provider arrives with RelayViaHub:true, ManagedLaunchers rewrites its BaseURL and env gateway
// variables to the node's local loopback ModelRelayProxy URL and adds loopback hosts to NO_PROXY across Claude,
// Codex, and Antigravity runtimes.
func TestManagedLaunchersModelRelayRewrite(t *testing.T) {
	proxy := netdiag.NewModelRelayProxy(nil)
	t.Cleanup(func() { _ = proxy.Close() })

	m := machineops.NewManagedLaunchers()
	m.SetModelRelay(proxy)

	m.SetManaged([]proto.ManagedLauncher{
		{
			Name:        "relayed_claude",
			Agent:       "claude",
			BaseURL:     "http://127.0.0.1:8088",
			APIKey:      "sk-claude-test",
			Model:       "m1",
			Env:         "ANTHROPIC_BASE_URL=http://127.0.0.1:8088\nEXTRA_FLAG=1",
			RelayViaHub: true,
		},
		{
			Name:        "relayed_codex",
			Agent:       "codex",
			BaseURL:     "http://127.0.0.1:8089/v1",
			APIKey:      "sk-codex-test",
			Model:       "gpt-test",
			RelayViaHub: true,
		},
		{
			Name:        "relayed_agy",
			Agent:       "agy",
			BaseURL:     "http://127.0.0.1:8090",
			APIKey:      "sk-agy-test",
			Model:       "gemini-test",
			RelayViaHub: true,
		},
		{
			Name:        "direct_claude",
			Agent:       "claude",
			BaseURL:     "https://gw.example.com",
			APIKey:      "sk-direct",
			Model:       "m1",
			RelayViaHub: false,
		},
	})

	// Claude
	cl, ok := m.Launcher("relayed_claude")
	if !ok {
		t.Fatal("missing relayed_claude")
	}
	wantClaudeURL := proxy.RouteURL("relayed_claude")
	if cl.BaseURL != wantClaudeURL {
		t.Fatalf("claude BaseURL = %q, want %q", cl.BaseURL, wantClaudeURL)
	}
	clEnv := ManagedEnv(cl)
	if got := codexstart.EnvValue(clEnv, "ANTHROPIC_BASE_URL"); got != wantClaudeURL {
		t.Fatalf("ANTHROPIC_BASE_URL = %q, want %q", got, wantClaudeURL)
	}
	if got := codexstart.EnvValue(clEnv, "EXTRA_FLAG"); got != "1" {
		t.Fatalf("EXTRA_FLAG = %q, want 1", got)
	}
	if np := codexstart.EnvValue(clEnv, "NO_PROXY"); !strings.Contains(np, "127.0.0.1") || !strings.Contains(np, "localhost") {
		t.Fatalf("claude NO_PROXY = %q, want loopback bypass", np)
	}
	settingsEnv := ManagedSettingsEnv(cl)
	if settingsEnv["ANTHROPIC_BASE_URL"] != wantClaudeURL {
		t.Fatalf("settings ANTHROPIC_BASE_URL = %q, want %q", settingsEnv["ANTHROPIC_BASE_URL"], wantClaudeURL)
	}

	// Codex
	cx, ok := m.Launcher("relayed_codex")
	if !ok {
		t.Fatal("missing relayed_codex")
	}
	wantCodexURL := proxy.RouteURL("relayed_codex")
	cxEnv := ManagedEnv(cx)
	if got := codexstart.EnvValue(cxEnv, "OPENAI_BASE_URL"); got != wantCodexURL {
		t.Fatalf("OPENAI_BASE_URL = %q, want %q", got, wantCodexURL)
	}
	if np := codexstart.EnvValue(cxEnv, "NO_PROXY"); !strings.Contains(np, "127.0.0.1") {
		t.Fatalf("codex NO_PROXY = %q, want loopback bypass", np)
	}

	// Antigravity (Gemini)
	ag, ok := m.Launcher("relayed_agy")
	if !ok {
		t.Fatal("missing relayed_agy")
	}
	wantAgyURL := proxy.RouteURL("relayed_agy")
	agEnv := ManagedEnv(ag)
	if got := codexstart.EnvValue(agEnv, "GOOGLE_GEMINI_BASE_URL"); got != wantAgyURL {
		t.Fatalf("GOOGLE_GEMINI_BASE_URL = %q, want %q", got, wantAgyURL)
	}

	// Direct provider remains untouched.
	dir, _ := m.Launcher("direct_claude")
	if dir.BaseURL != "https://gw.example.com" {
		t.Fatalf("direct_claude BaseURL was unexpectedly altered: %q", dir.BaseURL)
	}
}
