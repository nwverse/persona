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

// Regression test for P2: when a relayed provider's saved Env defines restrictive NO_PROXY / no_proxy
// (which apply after l.NoProxy and mirror to both spellings), loopback bypass hosts must be merged into
// those env assignments so node-local HTTP_PROXY/HTTPS_PROXY cannot hijack 127.0.0.1 relay traffic.
func TestManagedLaunchersModelRelayMergesEnvNoProxy(t *testing.T) {
	proxy := netdiag.NewModelRelayProxy(nil)
	t.Cleanup(func() { _ = proxy.Close() })

	m := machineops.NewManagedLaunchers()
	m.SetModelRelay(proxy)

	m.SetManaged([]proto.ManagedLauncher{
		{
			Name:        "relayed_env_noproxy",
			Agent:       "claude",
			BaseURL:     "http://127.0.0.1:8088",
			APIKey:      "sk-claude-noproxy",
			Model:       "m1",
			Env:         "NO_PROXY=\"corp.example.com\"\nexport no_proxy=internal.example.com # keep bypass\nHTTP_PROXY=http://10.0.0.1:3128",
			RelayViaHub: true,
		},
		{
			Name:        "relayed_codex_single_noproxy",
			Agent:       "codex",
			BaseURL:     "http://127.0.0.1:8089/v1",
			APIKey:      "sk-codex-noproxy",
			Model:       "gpt-test",
			Env:         "NO_PROXY=only.example.com",
			RelayViaHub: true,
		},
		{
			Name:        "relayed_export_whitespace",
			Agent:       "claude",
			BaseURL:     "http://127.0.0.1:8088",
			APIKey:      "sk-claude-export",
			Model:       "m1",
			Env:         "export\tANTHROPIC_BASE_URL=http://127.0.0.1:9999\nexport   NO_PROXY=tab.example.com\n\uFEFFexport\tno_proxy='quoted.example.com'",
			RelayViaHub: true,
		},
	})

	cl, ok := m.Launcher("relayed_env_noproxy")
	if !ok {
		t.Fatal("missing relayed_env_noproxy")
	}
	clEnv := ManagedEnv(cl)
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		got := codexstart.EnvValue(clEnv, key)
		if !strings.Contains(got, "127.0.0.1") || !strings.Contains(got, "localhost") || !strings.Contains(got, "::1") {
			t.Fatalf("claude %s = %q, want loopback bypasses merged", key, got)
		}
	}
	if got := codexstart.EnvValue(clEnv, "NO_PROXY"); !strings.Contains(got, "corp.example.com") {
		t.Fatalf("claude NO_PROXY = %q, lost original entry", got)
	}
	if got := codexstart.EnvValue(clEnv, "no_proxy"); !strings.Contains(got, "internal.example.com") {
		t.Fatalf("claude no_proxy = %q, lost original entry", got)
	}

	// Single-spelling NO_PROXY in provider env mirrors to no_proxy and both must keep loopback bypasses.
	cx, ok := m.Launcher("relayed_codex_single_noproxy")
	if !ok {
		t.Fatal("missing relayed_codex_single_noproxy")
	}
	cxEnv := ManagedEnv(cx)
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		got := codexstart.EnvValue(cxEnv, key)
		if !strings.Contains(got, "127.0.0.1") || !strings.Contains(got, "only.example.com") {
			t.Fatalf("codex %s = %q, want both loopback and only.example.com", key, got)
		}
	}

	// Regression test for export\t / export   / BOM spellings accepted by modelswitch.EnvLine.
	ex, ok := m.Launcher("relayed_export_whitespace")
	if !ok {
		t.Fatal("missing relayed_export_whitespace")
	}
	wantExURL := proxy.RouteURL("relayed_export_whitespace")
	exEnv := ManagedEnv(ex)
	if got := codexstart.EnvValue(exEnv, "ANTHROPIC_BASE_URL"); got != wantExURL {
		t.Fatalf("export\\t ANTHROPIC_BASE_URL = %q, want %q", got, wantExURL)
	}
	if got := codexstart.EnvValue(exEnv, "NO_PROXY"); !strings.Contains(got, "127.0.0.1") || !strings.Contains(got, "tab.example.com") {
		t.Fatalf("export   NO_PROXY = %q, want loopback + tab.example.com", got)
	}
	if got := codexstart.EnvValue(exEnv, "no_proxy"); !strings.Contains(got, "127.0.0.1") || !strings.Contains(got, "quoted.example.com") {
		t.Fatalf("BOM export\\t no_proxy = %q, want loopback + quoted.example.com", got)
	}
}

// Regression test for P3: when a RelayViaHub provider cannot obtain a local loopback proxy URL (nil or closed
// ModelRelayProxy), ManagedLaunchers must fail closed by withholding the provider instead of delivering its
// unrewritten direct/hub-loopback BaseURL or gateway env.
func TestManagedLaunchersModelRelayFailsClosedWhenProxyUnavailable(t *testing.T) {
	closedProxy := netdiag.NewModelRelayProxy(nil)
	_ = closedProxy.Close()

	for _, tc := range []struct {
		name  string
		proxy *netdiag.ModelRelayProxy
	}{
		{"nil_proxy", nil},
		{"closed_proxy", closedProxy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := machineops.NewManagedLaunchers()
			m.SetModelRelay(tc.proxy)

			entries := []proto.ManagedLauncher{
				{
					Name:        "relayed_hidden",
					Agent:       "claude",
					BaseURL:     "http://127.0.0.1:18417",
					APIKey:      "sk-hidden",
					Model:       "m1",
					Env:         "ANTHROPIC_BASE_URL=http://127.0.0.1:18417",
					RelayViaHub: true,
				},
				{
					Name:        "direct_kept",
					Agent:       "claude",
					BaseURL:     "https://gw.example.com",
					APIKey:      "sk-direct",
					Model:       "m1",
					RelayViaHub: false,
				},
			}

			m.SetManaged(entries)
			if _, ok := m.Launcher("relayed_hidden"); ok {
				t.Fatal("SetManaged must withhold RelayViaHub entry when loopback proxy is unavailable")
			}
			if _, ok := m.Launcher("direct_kept"); !ok {
				t.Fatal("SetManaged must still keep non-relayed providers")
			}

			withheld := []proto.ManagedLauncher{
				{
					Name:        "relayed_catalog",
					Agent:       "claude",
					BaseURL:     "http://127.0.0.1:18417",
					Withheld:    true,
					Rev:         "r1",
					Delivery:    proto.DeliveryPush,
					RelayViaHub: true,
				},
				{
					Name:        "direct_catalog",
					Agent:       "claude",
					BaseURL:     "https://gw.example.com",
					Withheld:    true,
					Rev:         "r1",
					Delivery:    proto.DeliveryPush,
					RelayViaHub: false,
				},
			}
			prefetch := m.SetCatalog(withheld)
			if _, ok := m.Catalog("relayed_catalog"); ok {
				t.Fatal("SetCatalog must withhold RelayViaHub entry when loopback proxy is unavailable")
			}
			for _, name := range prefetch {
				if name == "relayed_catalog" {
					t.Fatal("SetCatalog must not schedule prefetch for withheld RelayViaHub entry")
				}
			}
			if _, ok := m.Catalog("direct_catalog"); !ok {
				t.Fatal("SetCatalog must still keep non-relayed providers")
			}
		})
	}
}
