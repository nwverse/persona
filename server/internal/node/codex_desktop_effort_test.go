//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// withCodexAppModels has the App's codex list models for home, as read just now.
func withCodexAppModels(t *testing.T, n *Node, home string, models map[string]agentexec.CodexModelEfforts) {
	t.Helper()
	models["catalog-probe"] = agentexec.CodexModelEfforts{Levels: []string{"ready"}}
	catalog := codexdesktop.NewCatalog(func(_ context.Context, h string) (map[string]agentexec.CodexModelEfforts, error) {
		if h != home {
			return nil, errors.New("wrong Codex home")
		}
		return models, nil
	})
	n.codexApp.Settings(catalog, n.settings.CodexLedger(&n.mu), n)
	waitFor(t, "desktop catalog", func() bool {
		row := proto.Session{Model: "catalog-probe"}
		n.codexApp.Decorate(&row, home, codexdesktop.Observation{})
		return slices.Equal(row.Efforts, []string{"ready"})
	})
}

// appEffortChat is a chat of a running Codex App (appChat, in no project) whose last turn ran gpt-x at high an hour
// ago, owned by a window of the fake bus; the App's codex lists gpt-x with three levels.
func appEffortChat(t *testing.T) (n *Node, id string, bus *fakeCodexBus, rollout string) {
	return appEffortChatOwned(t, appChat, "")
}

// appEffortChatOwned is appEffortChat with the bus's window owning owned, and later once the App is asked to open it.
func appEffortChatOwned(t *testing.T, owned, later string) (n *Node, id string, bus *fakeCodexBus, rollout string) {
	t.Helper()
	home, bus := startFakeCodexBus(t, owned)
	bus.later = later
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["`+appChat+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	rollout = writeAppRollout(t, home, appChat, cwd, time.Now())
	at := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	cwdJSON, err := json.Marshal(cwd)
	if err != nil {
		t.Fatal(err)
	}
	appendLines(t, rollout,
		`{"timestamp":"`+at+`","type":"turn_context","payload":{"cwd":`+string(cwdJSON)+`,"model":"gpt-x","effort":"high","approval_policy":"never","sandbox_policy":{"type":"danger-full-access"}}}`,
		`{"timestamp":"`+at+`","type":"event_msg","payload":{"type":"task_started"}}`,
		`{"timestamp":"`+at+`","type":"event_msg","payload":{"type":"task_complete"}}`)
	n = remoteTestNode(t)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{home}})
	id = n.codexPool.Register(home, appChat, rollout)
	src, _ := n.codexPool.Source(id) // the home as the node spells it
	withCodexAppModels(t, n, src.Home(), map[string]agentexec.CodexModelEfforts{"gpt-x": {Levels: []string{"low", "high", "ultra"}, Def: "low"}})
	return n, id, bus, rollout
}

func appChatRow(t *testing.T, n *Node) proto.Session {
	t.Helper()
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SourceThreadID == appChat {
			return s
		}
	}
	t.Fatal("the App's chat is not listed")
	return proto.Session{}
}

func modesCall(t *testing.T, n *Node, id string, params map[string]any) error {
	t.Helper()
	params["session_id"] = id
	b, _ := json.Marshal(params)
	_, err := n.handle(context.Background(), "session.modes", b)
	return err
}

// A chat of the App offers its model's levels and the effort its last turn ran with; the phone's choice goes to the
// window that owns it for the next turn, as the App's picker does, and shows on the row until a turn starts after it.
func TestCodexAppChatEffortIsSetInTheOwningWindowForItsNextTurn(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	s := appChatRow(t, n)
	// As a thread on an app-server: efforts, and no modes capability (the apps would offer the permission mode too).
	if !slices.Equal(s.Efforts, []string{"low", "high", "ultra"}) || s.Effort != "high" || !s.Capabilities.Send || s.Capabilities.Modes != nil {
		t.Fatalf("row: efforts %v, effort %q, send %v, modes %v", s.Efforts, s.Effort, s.Capabilities.Send, s.Capabilities.Modes)
	}
	if err := modesCall(t, n, id, map[string]any{"effort": "ultra"}); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-bus.settings:
		want := `{"conversationId":"` + appChat + `","threadSettings":{"effort":"ultra"}}`
		if b, _ := json.Marshal(p); string(b) != want { // no activeTurnId: the next turn, not the running one
			t.Fatalf("update = %s, want %s", b, want)
		}
	default:
		t.Fatal("no update reached the owning window")
	}
	if s := appChatRow(t, n); s.Effort != "ultra" {
		t.Fatalf("after the change the row shows %q", s.Effort)
	}
	// A turn after it records what it ran with: that tells from then on (here the App's picker was changed since).
	at := time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	appendLines(t, rollout, `{"timestamp":"`+at+`","type":"turn_context","payload":{"model":"gpt-x","effort":"low"}}`)
	n.mu.Lock()
	n.transcriptMetaCache.Metas().Clear() // read again now, not after metaMinInterval
	n.mu.Unlock()
	if s := appChatRow(t, n); s.Effort != "low" {
		t.Fatalf("after a later turn the row shows %q, want the turn's", s.Effort)
	}
}

// A change the App does not confirm is not shown as made: refused by the window, not applied, read back otherwise,
// or for a level the model does not take (nothing sent).
func TestCodexAppChatEffortNotConfirmedIsNotShown(t *testing.T) {
	for _, c := range []struct {
		name   string
		set    func(b *fakeCodexBus)
		effort string
		code   string // a refusal's code; "" an error
		sent   bool
	}{
		{"refused", func(b *fakeCodexBus) { b.refuse = "thread-stream-owner-unavailable" }, "ultra", "codex_refused", true},
		{"not applied", func(b *fakeCodexBus) { b.notApplied = true }, "ultra", "codex_refused", true},
		{"read back unchanged", func(b *fakeCodexBus) { b.unchanged = true }, "ultra", "", true},
		{"a level the model lacks", func(*fakeCodexBus) {}, "max", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, id, bus, _ := appEffortChat(t)
			bus.mu.Lock()
			c.set(bus)
			bus.mu.Unlock()
			err := modesCall(t, n, id, map[string]any{"effort": c.effort})
			if err == nil {
				t.Fatal("taken")
			}
			if c.code != "" {
				if code, _ := refusalOf(t, err); code != c.code {
					t.Fatalf("refusal %s (%v), want %s", code, err, c.code)
				}
			}
			select {
			case p := <-bus.settings:
				if !c.sent {
					t.Fatalf("sent %v", p)
				}
			default:
				if c.sent {
					t.Fatal("nothing reached the window")
				}
			}
			if s := appChatRow(t, n); s.Effort != "high" {
				t.Fatalf("the row shows %q, want the last turn's", s.Effort)
			}
		})
	}
}

// Model and effort change in the owning window (preserving provider-prefixed slugs and reconciling incompatible
// efforts), while permission modes and invalid model IDs are refused without reaching the App.
func TestCodexAppChatSwitchesModelAndEffort(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	src, _ := n.codexPool.Source(id)
	withCodexAppModels(t, n, src.Home(), map[string]agentexec.CodexModelEfforts{
		"gpt-x":          {Levels: []string{"low", "high", "ultra"}, Def: "low"},
		"acme/gpt-5-pro": {Levels: []string{"low", "medium"}, Def: "medium"},
		"beta/gpt-5-pro": {Levels: []string{"low", "high", "xhigh"}, Def: "high"},
	})
	if s := appChatRow(t, n); s.Capabilities.Model == nil || !*s.Capabilities.Model {
		t.Fatalf("row should advertise model capability: %+v", s.Capabilities)
	}
	for _, p := range []map[string]any{{"permission_mode": "plan"}, {"model": "-bad"}} {
		if err := modesCall(t, n, id, p); err == nil {
			t.Fatalf("%v taken", p)
		}
	}
	select {
	case p := <-bus.settings:
		t.Fatalf("sent %v", p)
	default:
	}

	// Switching from gpt-x (effort=high) to acme/gpt-5-pro (levels=[low, medium], def=medium) reconciles effort.
	if err := modesCall(t, n, id, map[string]any{"model": "acme/gpt-5-pro"}); err != nil {
		t.Fatal(err)
	}
	p := <-bus.settings
	if b, _ := json.Marshal(p); string(b) != `{"conversationId":"`+appChat+`","threadSettings":{"effort":"medium","model":"acme/gpt-5-pro"}}` {
		t.Fatalf("reconciled update = %s", b)
	}
	if s := appChatRow(t, n); s.Model != "acme/gpt-5-pro" || s.Effort != "medium" || !slices.Equal(s.Efforts, []string{"low", "medium"}) {
		t.Fatalf("after model switch: model=%q effort=%q efforts=%v", s.Model, s.Effort, s.Efforts)
	}

	// Sequential SessionModelPanel two-step pick: {model} then {effort} validates against the newly picked model.
	if err := modesCall(t, n, id, map[string]any{"model": "beta/gpt-5-pro"}); err != nil {
		t.Fatal(err)
	}
	<-bus.settings
	if err := modesCall(t, n, id, map[string]any{"effort": "xhigh"}); err != nil {
		t.Fatalf("second step effort against picked model failed: %v", err)
	}
	<-bus.settings
	if s := appChatRow(t, n); s.Model != "beta/gpt-5-pro" || s.Effort != "xhigh" {
		t.Fatalf("after two-step pick: model=%q effort=%q", s.Model, s.Effort)
	}

	// A subsequent turn_context in the rollout supersedes the picked model even when effort is omitted.
	at := time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	appendLines(t, rollout, `{"timestamp":"`+at+`","type":"turn_context","payload":{"model":"gpt-x"}}`)
	n.mu.Lock()
	n.transcriptMetaCache.Metas().Clear()
	n.mu.Unlock()
	if s := appChatRow(t, n); s.Model != "gpt-x" {
		t.Fatalf("after later turn_context model=%q, want gpt-x", s.Model)
	}
}

// A chat no window has loaded is opened in the App first, as for a message; one the App does not load is refused.
func TestCodexAppChatEffortOpensAChatTheAppHasNotLoaded(t *testing.T) {
	n, id, bus, _ := appEffortChatOwned(t, "another-thread", appChat)
	defer func(f func(string) error, w time.Duration) {
		codexdesktop.OpenCodexThread, codexdesktop.CodexDesktopLoadWait = f, w
	}(codexdesktop.OpenCodexThread, codexdesktop.CodexDesktopLoadWait)
	codexdesktop.CodexDesktopLoadWait = 2 * time.Second
	codexdesktop.OpenCodexThread = func(string) error { return nil } // the App does not load it
	if code, _ := refusalOf(t, modesCall(t, n, id, map[string]any{"effort": "ultra"})); code != "codex_desktop_not_loaded" {
		t.Fatalf("refusal %s", code)
	}
	var opened string
	codexdesktop.OpenCodexThread = func(thread string) error { opened = thread; bus.opened.Store(true); return nil }
	if err := modesCall(t, n, id, map[string]any{"effort": "ultra"}); err != nil || opened != appChat {
		t.Fatalf("%v, opened %q", err, opened)
	}
	if p := <-bus.settings; p["conversationId"] != appChat {
		t.Fatalf("update for %v", p["conversationId"])
	}
}

// Leaving a no-effort model for an effort-capable model reconciles effort with the App instead of keeping a stale
// blank pick, while a later turn supersedes any earlier cleared pick.
func TestCodexAppModelSwitchReconcilesEffortAfterNoEffortModel(t *testing.T) {
	n, id, bus, rollout := appEffortChat(t)
	src, _ := n.codexPool.Source(id)
	withCodexAppModels(t, n, src.Home(), map[string]agentexec.CodexModelEfforts{
		"gpt-x":          {Levels: []string{"low", "high", "ultra"}, Def: "low"},
		"gpt-plain":      {Levels: []string{}},
		"acme/gpt-5-pro": {Levels: []string{"low", "medium"}, Def: "medium"},
		"beta/gpt-5-pro": {Levels: []string{"low", "high", "xhigh"}, Def: "low"},
	})

	// Pick an effort on gpt-x so the App holds "ultra", then switch to a no-effort model.
	if err := modesCall(t, n, id, map[string]any{"effort": "ultra"}); err != nil {
		t.Fatal(err)
	}
	<-bus.settings
	if err := modesCall(t, n, id, map[string]any{"model": "gpt-plain"}); err != nil {
		t.Fatal(err)
	}
	<-bus.settings
	if s := appChatRow(t, n); s.Model != "gpt-plain" || len(s.Efforts) != 0 || s.Effort != "" {
		t.Fatalf("on no-effort model: model=%q efforts=%v effort=%q", s.Model, s.Efforts, s.Effort)
	}

	// Switching from gpt-plain to acme/gpt-5-pro must reconcile effort instead of keeping "" or leaving "ultra" in the App.
	if err := modesCall(t, n, id, map[string]any{"model": "acme/gpt-5-pro"}); err != nil {
		t.Fatal(err)
	}
	p := <-bus.settings
	if b, _ := json.Marshal(p); string(b) != `{"conversationId":"`+appChat+`","threadSettings":{"effort":"medium","model":"acme/gpt-5-pro"}}` {
		t.Fatalf("reconciled update after no-effort model = %s", b)
	}
	if s := appChatRow(t, n); s.Model != "acme/gpt-5-pro" || s.Effort != "medium" || !slices.Equal(s.Efforts, []string{"low", "medium"}) {
		t.Fatalf("after leaving no-effort model: model=%q effort=%q efforts=%v", s.Model, s.Effort, s.Efforts)
	}

	// Leaving a no-effort model for an unlisted model with nil readback drops the stale empty pick.
	if err := modesCall(t, n, id, map[string]any{"model": "gpt-plain"}); err != nil {
		t.Fatal(err)
	}
	<-bus.settings
	bus.mu.Lock()
	bus.effort = nil
	bus.mu.Unlock()
	if err := modesCall(t, n, id, map[string]any{"model": "gpt-unlisted"}); err != nil {
		t.Fatal(err)
	}
	<-bus.settings
	if s := appChatRow(t, n); s.Model != "gpt-unlisted" || s.Effort != "high" {
		t.Fatalf("after leaving no-effort model to unlisted model: model=%q effort=%q, want high", s.Model, s.Effort)
	}

	// Once a turn runs after a no-effort switch, its rollout effort supersedes the old cleared pick.
	if err := modesCall(t, n, id, map[string]any{"model": "gpt-plain"}); err != nil {
		t.Fatal(err)
	}
	<-bus.settings
	n.mu.Lock()
	n.settings.PickDesktop(id, "gpt-plain", "", true, false, time.Now().Add(-2*time.Second))
	n.mu.Unlock()
	at := time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	appendLines(t, rollout, `{"timestamp":"`+at+`","type":"turn_context","payload":{"model":"gpt-x","effort":"high"}}`)
	n.mu.Lock()
	n.transcriptMetaCache.Metas().Clear()
	n.mu.Unlock()
	bus.mu.Lock()
	bus.effort = nil
	bus.mu.Unlock()
	if err := modesCall(t, n, id, map[string]any{"model": "beta/gpt-5-pro"}); err != nil {
		t.Fatal(err)
	}
	p = <-bus.settings
	if b, _ := json.Marshal(p); string(b) != `{"conversationId":"`+appChat+`","threadSettings":{"model":"beta/gpt-5-pro"}}` {
		t.Fatalf("after later turn, compatible effort should stay untouched; got %s", b)
	}
	if s := appChatRow(t, n); s.Model != "beta/gpt-5-pro" || s.Effort != "high" {
		t.Fatalf("after later turn switch: model=%q effort=%q, want high", s.Model, s.Effort)
	}
}

// A model-only switch records a non-empty reasoningEffort confirmed by thread-follower-read-model-settings.
func TestCodexAppModelOnlySwitchRecordsReadbackEffort(t *testing.T) {
	n, id, bus, _ := appEffortChat(t)
	src, _ := n.codexPool.Source(id)
	withCodexAppModels(t, n, src.Home(), map[string]agentexec.CodexModelEfforts{
		"gpt-x": {Levels: []string{"low", "high", "ultra"}, Def: "low"},
		"gpt-y": {Levels: []string{"low", "medium", "high"}, Def: "medium"},
	})
	readback := "medium"
	bus.mu.Lock()
	bus.effort = &readback
	bus.mu.Unlock()

	if err := modesCall(t, n, id, map[string]any{"model": "gpt-y"}); err != nil {
		t.Fatal(err)
	}
	p := <-bus.settings
	if b, _ := json.Marshal(p); string(b) != `{"conversationId":"`+appChat+`","threadSettings":{"model":"gpt-y"}}` {
		t.Fatalf("model-only update = %s", b)
	}
	if s := appChatRow(t, n); s.Model != "gpt-y" || s.Effort != "medium" {
		t.Fatalf("after model-only switch with App readback: model=%q effort=%q, want medium", s.Model, s.Effort)
	}
}
