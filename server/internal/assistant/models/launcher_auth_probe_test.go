package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWithHealthForPurposeProbesNativeClaudeAuthAndKeepsGateway(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"},
	}
	f.mu.Unlock()
	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(machine string, raw json.RawMessage) (any, error) {
		probes.Add(1)
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		if params["name"] != "claude" {
			t.Errorf("unexpected auth status probe for non-native launcher: %v", params)
		}
		if params["purpose"] != "assistant" {
			t.Errorf("expected assistant purpose on assistant picker probe, got %v", params)
		}
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})

	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
		{Launcher: proto.Launcher{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"}, AgentType: "claude"},
	}

	shown, left := s.WithHealthForPurpose(ctx, dev, "assistant", list, "")
	if len(shown) != 1 || shown[0].Name != "gw_claude" {
		t.Fatalf("shown = %+v, want only gw_claude", shown)
	}
	if len(left) != 1 || left[0].Name != "claude" || left[0].Record.State != HealthNotLoggedIn {
		t.Fatalf("left = %+v, want native claude not_logged_in", left)
	}
	unavail := UnhealthyUnavailable(i18n.En, "l4", left)
	if len(unavail) != 1 || unavail[0].AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
		t.Fatalf("unavailable = %+v, want auth_status=not_logged_in", unavail)
	}
	if unavail[0].Reason != "Not signed in on l4" {
		t.Fatalf("reason = %q, want clean localized message without raw suffix", unavail[0].Reason)
	}

	// Second call within TTL must hit the cache rather than probing again.
	shown2, left2 := s.WithHealthForPurpose(ctx, dev, "assistant", list, "")
	if len(shown2) != 1 || len(left2) != 1 || probes.Load() != 1 {
		t.Fatalf("expected cached result with 1 probe, got shown=%d left=%d probes=%d", len(shown2), len(left2), probes.Load())
	}
}

func TestNativeClaudeAuthFailOpenForOldNodeAndUnknown(t *testing.T) {
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
	}

	// Default serviceHost returns "unknown method claude.auth_status" (older node).
	sOld, _ := launcherHealthHubL2(t)
	shown, left := sOld.WithHealthForPurpose(ctx, dev, "assistant", list, "")
	if len(shown) != 1 || shown[0].Name != "claude" || len(left) != 0 {
		t.Fatalf("older node must fail open: shown=%+v left=%+v", shown, left)
	}

	// Explicit unknown state also fails open.
	sUnknown, fUnknown := launcherHealthHubL2(t)
	fUnknown.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: "timeout"}, nil
	})
	shown, left = sUnknown.WithHealthForPurpose(ctx, dev, "assistant", list, "")
	if len(shown) != 1 || shown[0].Name != "claude" || len(left) != 0 {
		t.Fatalf("unknown auth state must fail open: shown=%+v left=%+v", shown, left)
	}
}

func TestNativeClaudeAuthRecoversAfterSignIn(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
	}

	signedIn := false
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		if signedIn {
			return proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "claude.ai"}, nil
		}
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})

	shown, left := s.WithHealthForPurpose(ctx, dev, "agent.new", list, "")
	if len(shown) != 0 || len(left) != 1 || left[0].Name != "claude" {
		t.Fatalf("expected signed-out claude in left, got shown=%+v left=%+v", shown, left)
	}

	// Expire both the cache entry and SignedOutAt, then simulate sign-in.
	signedIn = true
	s.nativeAuth.mu.Lock()
	s.nativeAuth.entries = nil
	s.nativeAuth.mu.Unlock()
	s.health.Mu.Lock()
	for _, r := range s.health.Recs {
		r.SignedOutAt = time.Now().Add(-2 * HealthSignedOutTrust)
	}
	s.health.Mu.Unlock()

	shown, left = s.WithHealthForPurpose(ctx, dev, "agent.new", list, "")
	if len(shown) != 1 || shown[0].Name != "claude" || len(left) != 0 {
		t.Fatalf("expected recovered claude in shown, got shown=%+v left=%+v", shown, left)
	}
}

func TestNoteAssistantSignInRefusalMarksAssistantProfileOnly(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	// Node reports signed in if asked via default machine probe.
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		if params["purpose"] == "assistant" {
			return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown}, nil
		}
		return proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn}, nil
	})

	refusal := &rpc.Error{Code: proto.TurnErrorNotLoggedIn, Message: "profile not signed in"}
	s.NoteAssistantSignInRefusal(ctx, "l4", "claude", refusal)

	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
	}
	shownAssist, leftAssist := s.WithHealthForPurpose(ctx, dev, "assistant", list, "")
	if len(shownAssist) != 0 || len(leftAssist) != 1 {
		t.Fatalf("assistant picker should exclude refused native claude: shown=%+v left=%+v", shownAssist, leftAssist)
	}
	shownTerm, leftTerm := s.WithHealthForPurpose(ctx, dev, "agent.new", list, "")
	if len(shownTerm) != 1 || len(leftTerm) != 0 {
		t.Fatalf("terminal picker must remain unaffected when default login is signed in: shown=%+v left=%+v", shownTerm, leftTerm)
	}

	// Non-RPC errors and non-native managed channels are ignored.
	s.NoteAssistantSignInRefusal(ctx, "l4", "claude", errors.New("plain error"))
	s.NoteAssistantSignInRefusal(ctx, "l4", "gw_claude", refusal)
}

func TestBuildTrackLaunchersExcludesSignedOutAndReportsUnavailable(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude", DisplayName: "Claude Code"}, AgentType: "claude"},
		{Launcher: proto.Launcher{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude", Model: "claude-sonnet-4-6"}, AgentType: "claude"},
	}

	out := s.BuildTrackLaunchers(ctx, dev, list, "claude", "claude-opus-4-6", "high", i18n.En, true)
	if len(out.Launchers) != 1 || out.Launchers[0].Name != "gw_claude" {
		t.Fatalf("out.Launchers = %+v, want only gw_claude", out.Launchers)
	}
	if len(out.Unavailable) != 1 || out.Unavailable[0].Name != "claude" || out.Unavailable[0].AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
		t.Fatalf("out.Unavailable = %+v, want claude with auth_status=not_logged_in", out.Unavailable)
	}
	if out.Default.Launcher != "gw_claude" {
		t.Fatalf("out.Default = %+v, want signed-in stand-in gw_claude", out.Default)
	}
}

func TestMachineHealthSummaryAndExecCatalogExposeNotLoggedIn(t *testing.T) {
	s, _ := launcherHealthHubL2(t)
	ctx := context.Background()
	s.RecordHealth(ctx, "l4", "claude", HealthResult{Ok: false, NotLoggedIn: true, Agent: "claude", Err: "not logged in", Source: HealthSourceCheck})
	s.RecordHealth(ctx, "l4", "work", HealthResult{Ok: false, Agent: "claude", Err: "API Error: 401 invalid api key", Source: HealthSourceCheck})

	failed, failingNames, notLoggedIn, loaded := s.MachineHealthSummary(ctx, "l4")
	if !loaded {
		t.Fatal("expected health loaded")
	}
	if !slices.Equal(failingNames, []string{"work"}) || len(failed) != 1 {
		t.Fatalf("failingNames = %v (len=%d), want [work]", failingNames, len(failed))
	}
	if !slices.Equal(notLoggedIn, []string{"claude"}) {
		t.Fatalf("notLoggedIn = %v, want [claude]", notLoggedIn)
	}

	decl := ExecDecl{
		Machines: map[string]proto.MachineReadiness{
			"l4": {Machine: "l4", Name: "l4", Online: true, Known: true, Runtimes: []string{"claude"}, Channels: []string{proto.NativeChannel("claude")}},
		},
		Runtimes: map[string]proto.RuntimeCapability{},
		Channels: map[string]proto.ChannelSupply{},
	}
	for _, rec := range s.HealthRecords(ctx, "", "l4") {
		decl.foldDispatchHealth(rec, time.Now())
	}
	cat := decl.catalog("l4")
	if len(cat.Machines) != 1 || !slices.Equal(cat.Machines[0].NotLoggedInChannels, []string{proto.NativeChannel("claude")}) {
		t.Fatalf("catalog machines = %+v, want NotLoggedInChannels=[native:claude]", cat.Machines)
	}
}

func TestUnhealthyUnavailableNotLoggedInRouteSetsAuthStatus(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"},
	}
	f.mu.Unlock()
	s.RecordHealth(ctx, "l4", "claude", HealthResult{Ok: false, NotLoggedIn: true, Agent: "claude", Err: "not logged in", Source: HealthSourceCheck})

	for _, path := range []string{
		"/api/v1/machines/l4/launchers?purpose=assistant",
		"/api/v1/machines/l4/launchers?purpose=agent.new",
		"/api/v1/machines/l4/launchers",
	} {
		got := unavailableAt(t, s, path, "en")
		u, ok := got["claude"]
		if !ok {
			t.Fatalf("%s: expected claude in unavailable, got %+v", path, got)
		}
		if u.AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
			t.Fatalf("%s: claude.AuthStatus = %q, want %q", path, u.AuthStatus, assistantwire.LauncherAuthNotLoggedIn)
		}
		if _, gwBlocked := got["gw_claude"]; gwBlocked {
			t.Fatalf("%s: managed gateway launcher must not be marked unavailable", path)
		}
	}
}
