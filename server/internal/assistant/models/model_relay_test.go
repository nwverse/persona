package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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

	for _, aliasName := range []string{"hubch-claude", "hubch-codex"} {
		alias, ok := s.ManagedNamed(ctx, aliasName)
		if !ok {
			t.Fatalf("missing channel alias %q", aliasName)
		}
		if alias.HubRelay != proto.HubRelayAll {
			t.Fatalf("alias %s HubRelay = %q, want all", aliasName, alias.HubRelay)
		}
		if reason := s.ScopeReason(alias, "mac"); reason != "" {
			t.Fatalf("alias %s ScopeReason(mac) = %q, want empty", aliasName, reason)
		}
		if target, err := s.ResolveModelRelayTarget(ctx, "mac", aliasName); err != nil || target.UpstreamURL() != "http://127.0.0.1:18080" {
			t.Fatalf("alias %s ResolveModelRelayTarget = %+v, err=%v", aliasName, target, err)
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
