package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type relayCapDevs struct {
	kindDevs
	announced map[string][]string
}

func (d relayCapDevs) NodeAnnounced(id, capability string) bool {
	return slices.Contains(d.announced[id], capability)
}

func hubRelayService(t *testing.T, announced map[string][]string) (*Component, *serviceHost) {
	t.Helper()
	s, f := scopeService(t)
	f.mu.Lock()
	f.devs = relayCapDevs{
		kindDevs:  kindDevs{kinds: map[string]string{"server": "local", "mac": "link", "work": "ssh"}},
		announced: announced,
	}
	f.mu.Unlock()
	return s, f
}

// Local hub machine connects directly; remote capable machine gets relay_via_hub:true and clears hub proxy/no_proxy;
// legacy remote machine without model_relay_v1 fails closed with err_scope_loopback and never receives loopback URL.
func TestHubRelayScopeCapabilityAndDelivery(t *testing.T) {
	s, f := hubRelayService(t, map[string][]string{
		"mac":  {nodeproto.ModelRelay},
		"work": {}, // older node without model_relay_v1
	})
	addProviderM7(t, s, `{"name":"local_gw","base_url":"http://127.0.0.1:8088","hub_relay":"all",`+
		`"proxy":"http://127.0.0.1:3128","no_proxy":"internal.local","model":"m1","api_key":"sk-test-relay-00000"}`)

	l, ok := s.ManagedNamed(context.Background(), "local_gw")
	if !ok || l.HubRelay != proto.HubRelayAll {
		t.Fatalf("stored launcher: ok=%v hub_relay=%q", ok, l.HubRelay)
	}

	// Hub's own computer stays direct (RelayViaHub=false) with its loopback BaseURL.
	serverCat, ok := catalogEntry(t, f, "server", "local_gw")
	if !ok || serverCat.RelayViaHub || serverCat.BaseURL != "http://127.0.0.1:8088" {
		t.Fatalf("server catalog = %+v (ok=%v)", serverCat, ok)
	}
	if reason := s.ScopeReason(l, "server"); reason != "" {
		t.Fatalf("server ScopeReason = %q, want empty", reason)
	}

	// Remote node announcing model_relay_v1 bypasses err_scope_loopback and receives RelayViaHub=true without hub proxy.
	if reason := s.ScopeReason(l, "mac"); reason != "" {
		t.Fatalf("capable remote mac ScopeReason = %q, want empty", reason)
	}
	macCat, ok := catalogEntry(t, f, "mac", "local_gw")
	if !ok || !macCat.RelayViaHub || macCat.Proxy != "" || macCat.NoProxy != "" {
		t.Fatalf("mac catalog = %+v (ok=%v)", macCat, ok)
	}
	macFull, err := pull(t, s, "mac", "local_gw")
	if err != nil {
		t.Fatalf("mac pull: %v", err)
	}
	if !macFull.RelayViaHub || macFull.Proxy != "" || macFull.NoProxy != "" {
		t.Fatalf("mac pulled = %+v", macFull)
	}

	// Legacy remote node without model_relay_v1 fails closed with err_scope_loopback.
	if reason := s.ScopeReason(l, "work"); reason != "err_scope_loopback" {
		t.Fatalf("legacy remote work ScopeReason = %q, want err_scope_loopback", reason)
	}
	if _, ok := catalogEntry(t, f, "work", "local_gw"); ok {
		t.Fatal("legacy node without model_relay_v1 must not receive relayed loopback provider in catalog")
	}
	if _, err := pull(t, s, "work", "local_gw"); err == nil {
		t.Fatal("legacy node pull must be refused fail-closed")
	}

	// NodeLaunchersFor omits relayed providers from legacy launchers.managed list.
	_, legacy, err := s.NodeLaunchersFor(context.Background(), []StoredLauncher{l}, nil, "mac")
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy) != 0 {
		t.Fatalf("legacy launchers.managed for mac must omit relayed provider, got %+v", legacy)
	}

	// ResolveModelRelayTarget authorizes mac and returns authoritative hub upstream + hub proxy.
	target, err := s.ResolveModelRelayTarget(context.Background(), "mac", "local_gw")
	if err != nil {
		t.Fatalf("ResolveModelRelayTarget(mac): %v", err)
	}
	if target.UpstreamURL() != "http://127.0.0.1:8088" || target.Proxy() != "http://127.0.0.1:3128" || target.NoProxy() != "internal.local" {
		t.Fatalf("resolved target = %+v", target)
	}
}

// Selected hub_relay policy only enables relay for named machines, and per-machine MachineBaseURLs wins over relay.
func TestHubRelaySelectedMachinesAndPrecedence(t *testing.T) {
	s, _ := hubRelayService(t, map[string][]string{
		"mac":  {nodeproto.ModelRelay},
		"work": {nodeproto.ModelRelay},
	})
	addProviderM7(t, s, `{"name":"sel_gw","base_url":"http://127.0.0.1:9000","hub_relay":"selected",`+
		`"hub_relay_machines":["mac"],"machine_base_urls":{"work":"https://work-gw.example.com"},"model":"m1","api_key":"sk-test-sel-00000"}`)

	l, _ := s.ManagedNamed(context.Background(), "sel_gw")
	if d := s.deliveredBaseFor(l, "mac"); !d.RelayViaHub {
		t.Fatalf("mac delivered = %+v, want RelayViaHub", d)
	}
	if d := s.deliveredBaseFor(l, "work"); d.RelayViaHub || !d.Override || d.URL != "https://work-gw.example.com" {
		t.Fatalf("work delivered = %+v, want explicit machine_base_urls override", d)
	}
	// ResolveModelRelayTarget refuses work because hub_relay is selected only for mac.
	_, err := s.ResolveModelRelayTarget(context.Background(), "work", "sel_gw")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != string(nodeproto.ModelRelayCodeNotEnabled) {
		t.Fatalf("ResolveModelRelayTarget(work) = %v, want %s", err, nodeproto.ModelRelayCodeNotEnabled)
	}
}

// Execution Channel stores hub_relay, propagates it to all runtime aliases (Claude, Codex, etc.), and inherits it on fold.
func TestExecutionChannelHubRelayAliasesAndFold(t *testing.T) {
	s, _ := hubRelayService(t, map[string][]string{
		"mac": {nodeproto.ModelRelay},
	})
	ctx := context.Background()

	// Create a channel with hub_relay: "all" serving both Anthropic Messages (Claude) and OpenAI Responses (Codex).
	modeAll := proto.HubRelayAll
	err := s.SaveChannel(ctx, proto.ChannelConfig{
		Name:     "hubch",
		BaseURL:  "http://127.0.0.1:18080",
		APIKey:   "sk-channel-relay-0000",
		HubRelay: &modeAll,
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
			{Protocol: proto.ProtocolOpenAIResponses},
		},
		Models: []proto.ChannelModel{{Canonical: "m1"}},
	}, nil)
	if err != nil {
		t.Fatalf("SaveChannel: %v", err)
	}

	channels, err := s.ReadChannelCatalog(ctx)
	if err != nil || len(channels) != 1 {
		t.Fatalf("ReadChannelCatalog = %v, err=%v", channels, err)
	}
	chView := channels[0].View(s.RuntimeCaps(ctx))
	if chView.HubRelay == nil || *chView.HubRelay != proto.HubRelayAll {
		t.Fatalf("ChannelView = %+v", chView)
	}

	for _, tc := range []struct {
		alias string
		want  string
	}{
		{alias: "hubch-claude", want: "http://127.0.0.1:18080"},
		{alias: "hubch-codex", want: "http://127.0.0.1:18080/v1"},
	} {
		alias, ok := s.ManagedNamed(ctx, tc.alias)
		if !ok {
			t.Fatalf("missing channel alias %q", tc.alias)
		}
		if alias.HubRelay != proto.HubRelayAll {
			t.Fatalf("alias %s HubRelay = %q, want all", tc.alias, alias.HubRelay)
		}
		if reason := s.ScopeReason(alias, "mac"); reason != "" {
			t.Fatalf("alias %s ScopeReason(mac) = %q, want empty", tc.alias, reason)
		}
		if target, err := s.ResolveModelRelayTarget(ctx, "mac", tc.alias); err != nil || target.UpstreamURL() != tc.want {
			t.Fatalf("alias %s ResolveModelRelayTarget = %+v, err=%v, want %q", tc.alias, target, err, tc.want)
		}
	}

	// Verify API view serialization carries hub_relay and invalid hub_relay values are rejected.
	var invalid LauncherInput
	if err := json.Unmarshal([]byte(`{"name":"bad","base_url":"http://127.0.0.1:8088","hub_relay":"invalid","model":"m1","api_key":"sk-x"}`), &invalid); err != nil {
		t.Fatal(err)
	}
	if err := s.checkScope(ctx, invalid.scopeInput); err == nil {
		t.Fatal("expected invalid hub_relay value to be rejected")
	}
	var emptySel LauncherInput
	if err := json.Unmarshal([]byte(`{"name":"badsel","base_url":"http://127.0.0.1:8088","hub_relay":"selected","hub_relay_machines":[],"model":"m1","api_key":"sk-x"}`), &emptySel); err != nil {
		t.Fatal(err)
	}
	var dst StoredLauncher
	if err := emptySel.applyScope(&dst, true, false); !errors.Is(err, errHubRelayEmpty) {
		t.Fatalf("selected without machines = %v, want errHubRelayEmpty", err)
	}
	_ = devices.NewModelRelayTarget
}

// Regression test for P1 channel alias upstream resolution:
//   - each alias resolves its own runtime env var (ANTHROPIC_BASE_URL for Claude, OPENAI_BASE_URL for Codex,
//     GOOGLE_GEMINI_BASE_URL for agy), never picking another runtime's loopback override;
//   - non-loopback env overrides are honored (last assignment wins);
//   - blank final assignment on a channel alias falls back to the stored/endpoint Base URL.
func TestHubUpstreamBaseURLPerAliasEnvResolution(t *testing.T) {
	s, _ := hubRelayService(t, map[string][]string{"mac": {nodeproto.ModelRelay}})
	ctx := context.Background()

	modeAll := proto.HubRelayAll
	envText := strings.Join([]string{
		"ANTHROPIC_BASE_URL=http://127.0.0.1:19001",
		"ANTHROPIC_BASE_URL=https://claude-override.example.com/gw/v1",
		"OPENAI_BASE_URL=http://127.0.0.1:19002/v1",
		"GOOGLE_GEMINI_BASE_URL=https://gemini-override.example.com",
	}, "\n")
	err := s.SaveChannel(ctx, proto.ChannelConfig{
		Name:     "multich",
		BaseURL:  "http://127.0.0.1:18080",
		APIKey:   "sk-multich-0000",
		Env:      &envText,
		HubRelay: &modeAll,
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
			{Protocol: proto.ProtocolOpenAIResponses},
			{Protocol: proto.ProtocolGeminiNative},
		},
		Models: []proto.ChannelModel{{Canonical: "m1"}},
	}, nil)
	if err != nil {
		t.Fatalf("SaveChannel: %v", err)
	}

	// Claude alias must get its own last non-loopback ANTHROPIC_BASE_URL (normalized without trailing /v1),
	// NOT Codex's loopback OPENAI_BASE_URL and NOT the stored channel URL.
	if target, err := s.ResolveModelRelayTarget(ctx, "mac", "multich-claude"); err != nil || target.UpstreamURL() != "https://claude-override.example.com/gw" {
		t.Fatalf("multich-claude target = %+v err=%v, want https://claude-override.example.com/gw", target, err)
	}
	// Codex alias must get its own OPENAI_BASE_URL, NOT Claude's ANTHROPIC_BASE_URL.
	if target, err := s.ResolveModelRelayTarget(ctx, "mac", "multich-codex"); err != nil || target.UpstreamURL() != "http://127.0.0.1:19002/v1" {
		t.Fatalf("multich-codex target = %+v err=%v, want http://127.0.0.1:19002/v1", target, err)
	}
	// Antigravity alias must get its own GOOGLE_GEMINI_BASE_URL.
	if target, err := s.ResolveModelRelayTarget(ctx, "mac", "multich-agy"); err != nil || target.UpstreamURL() != "https://gemini-override.example.com" {
		t.Fatalf("multich-agy target = %+v err=%v, want https://gemini-override.example.com", target, err)
	}

	// Blank final assignment on a channel alias restores the stored/endpoint URL rather than picking another runtime's env.
	blankEnv := "ANTHROPIC_BASE_URL=http://127.0.0.1:19001\nANTHROPIC_BASE_URL=\nOPENAI_BASE_URL=http://127.0.0.1:19002/v1"
	if err := s.SaveChannel(ctx, proto.ChannelConfig{
		Name:     "blankch",
		BaseURL:  "http://127.0.0.1:18081",
		APIKey:   "sk-blankch-0000",
		Env:      &blankEnv,
		HubRelay: &modeAll,
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
			{Protocol: proto.ProtocolOpenAIResponses},
		},
		Models: []proto.ChannelModel{{Canonical: "m1"}},
	}, nil); err != nil {
		t.Fatalf("SaveChannel blankch: %v", err)
	}
	if target, err := s.ResolveModelRelayTarget(ctx, "mac", "blankch-claude"); err != nil || target.UpstreamURL() != "http://127.0.0.1:18081" {
		t.Fatalf("blankch-claude target = %+v err=%v, want http://127.0.0.1:18081", target, err)
	}
}

// Regression test for P2: direct API providers with api=chat or api=responses are not delivered to nodes and must
// never enter hub relay eligibility, so directBase with via_machine keeps failing closed with err_scope_loopback.
func TestHubRelayExcludesUnsupportedDirectAPIs(t *testing.T) {
	s, _ := hubRelayService(t, map[string][]string{"mac": {nodeproto.ModelRelay}})
	ctx := context.Background()

	for _, api := range []string{"chat", "responses"} {
		l := StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     api,
				Name:    "direct_" + api,
				BaseURL: "http://127.0.0.1:8088",
				Model:   "m1",
			},
			HubRelay:   proto.HubRelayAll,
			ViaMachine: "mac",
		}
		if s.hubRelayEnabledFor(l, "mac") {
			t.Fatalf("kind=api api=%s must not be hub-relay eligible", api)
		}
		if reason := s.ScopeReason(l, "mac"); reason != "err_scope_loopback" {
			t.Fatalf("kind=api api=%s ScopeReason(mac) = %q, want err_scope_loopback", api, reason)
		}
		if _, err := s.directBase(ctx, l, "mac"); err == nil {
			t.Fatalf("kind=api api=%s directBase(mac) unexpectedly succeeded for loopback gateway", api)
		}
	}

	// Direct Messages API remains supported for hub relay on managed launcher delivery,
	// while direct model.http calls via_machine (which do not traverse the node's loopback relay)
	// keep failing closed for loopback hub URLs instead of asking the remote node to dial its own loopback.
	msgAPI := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Kind:    "api",
			API:     "messages",
			Name:    "direct_messages",
			BaseURL: "http://127.0.0.1:8088",
			Model:   "m1",
		},
		HubRelay:   proto.HubRelayAll,
		ViaMachine: "mac",
	}
	if !s.hubRelayEnabledFor(msgAPI, "mac") {
		t.Fatal("kind=api api=messages must remain hub-relay eligible")
	}
	if reason := s.ScopeReason(msgAPI, "mac"); reason != "" {
		t.Fatalf("kind=api api=messages ScopeReason(mac) = %q, want empty", reason)
	}
	if _, err := s.directBase(ctx, msgAPI, "mac"); err == nil {
		t.Fatal("kind=api api=messages directBase(mac) unexpectedly bypassed fail-closed loopback refusal")
	}
	// Manager-local directBase (empty via) still resolves the hub's own loopback BaseURL.
	if got, err := s.directBase(ctx, msgAPI, ""); err != nil || got != "http://127.0.0.1:8088" {
		t.Fatalf("kind=api api=messages directBase('') = %q err=%v, want http://127.0.0.1:8088", got, err)
	}
}
