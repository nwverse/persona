//go:build !node_shard || node_codex

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Model and effort of a Codex on the terminal route (codex_terminal_modes.go), against a fake herdr whose Codex answers
// a typed /model the way Codex 0.169 does: thread_settings_applied in its rollout, or its refusal on the screen.

// cxTerminalNode is codexNode's Codex on the terminal route, its session started by Codex version, running model at
// effort (its rollout's turn_context), with cxModelsCache in its home and an empty box on the screen.
func cxTerminalNode(t *testing.T, status, version, model, effort string) (*Node, *fakeHerdr, string) {
	t.Helper()
	oldWait, oldLook, oldRetry := codexterminal.SettingsWait, codexterminal.SettingsLook, codexterminal.StartingRetry
	codexterminal.SettingsWait, codexterminal.SettingsLook, codexterminal.StartingRetry = 300*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() {
		codexterminal.SettingsWait, codexterminal.SettingsLook, codexterminal.StartingRetry = oldWait, oldLook, oldRetry
	})
	n, f, path := codexNode(t, status)
	meta := strings.Replace(cxMeta, `"cli_version":"0.163.0"`, `"cli_version":"`+version+`"`, 1)
	turn := `{"timestamp":"2026-11-01T13:40:01.000Z","type":"turn_context","payload":{"model":"` + model + `","effort":"` + effort + `"}}`
	if err := os.WriteFile(path, []byte(cxToday(meta+"\n"+turn)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.codexHome(), "models_cache.json"), []byte(cxModelsCache), 0o600); err != nil {
		t.Fatal(err)
	}
	f.setScreen(cxPane, cxEmpty)
	return n, f, path
}

// cxModelAnswers makes the Codex in cxPane, running model, take a typed /model as Codex 0.169 does: the settings it
// applies go to its rollout (no --reasoning: the new model's default from cxModelsCache), unless refuse returns the
// line Codex prints instead (a refusal, "" for none).
func cxModelAnswers(t *testing.T, f *fakeHerdr, path, model string, refuse func(cmd string) string) {
	t.Helper()
	var mu sync.Mutex
	defaults := map[string]string{"gpt-a": "medium", "gpt-b": "low"}
	f.after(func(c herdrCall) {
		cmd := str(c.Params["text"])
		if c.Method != "agent.prompt" || !strings.HasPrefix(cmd, "/model") {
			return
		}
		if refuse != nil {
			if line := refuse(cmd); line != "" {
				f.setScreen(cxPane, "• Done.\n\n■ "+line+"\n\n› Ask Codex to do anything\n\n  gpt-6 low · /private/tmp/project\n")
				return
			}
		}
		mu.Lock()
		defer mu.Unlock()
		effort := ""
		for _, arg := range strings.Fields(cmd)[1:] {
			if level, ok := strings.CutPrefix(arg, "--reasoning="); ok {
				effort = level
			} else {
				model, effort = arg, defaults[arg]
			}
		}
		appendLine(t, path, cxSettingsLine(model, effort))
	})
}

// cxTyped is every line the node typed into Codex.
func cxTyped(f *fakeHerdr) []string {
	var typed []string
	for _, c := range f.calls() {
		if c.Method == "agent.prompt" {
			typed = append(typed, str(c.Params["text"]))
		}
	}
	return typed
}

func cxModes(t *testing.T, n *Node, params map[string]any) error {
	t.Helper()
	params["session_id"] = cxID
	_, err := request(t, n, "session.modes", params)
	return err
}

// A terminal-route Codex that takes /model with arguments offers what an app-server thread offers: the model, and the
// efforts of the model it runs (its home's models_cache.json; Codex's whole list for a model the cache does not name;
// none for a model that takes none). An older Codex's session offers neither.
func TestCodexTerminalRow(t *testing.T) {
	for _, c := range []struct {
		name, version, model string
		canModel             bool
		efforts              []string
		effort               string
	}{
		{"listed", "0.169.1", "gpt-a", true, []string{"low", "medium", "high"}, "medium"},
		{"prerelease", "0.171.0-alpha.13", "gpt-a", true, []string{"low", "medium", "high"}, "medium"},
		{"not in the cache", "0.169.1", "gpt-z", true, codex.EffortLevels, "medium"},
		{"no levels", "0.169.1", "gpt-c", true, nil, ""},
		{"older Codex", "0.168.2", "gpt-a", false, nil, "medium"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, _, _ := cxTerminalNode(t, proto.StatusIdle, c.version, c.model, "medium")
			s := paneRow(t, n, cxID)
			if got := s.Capabilities.Model != nil && *s.Capabilities.Model; got != c.canModel {
				t.Errorf("capabilities.model %v", got)
			}
			if !slices.Equal(s.Efforts, c.efforts) || s.Effort != c.effort {
				t.Errorf("efforts %v, effort %q", s.Efforts, s.Effort)
			}
		})
	}
}

func TestCodexTerminalRequestedModel(t *testing.T) {
	for _, start := range []string{"gpt-a", ""} {
		t.Run("start="+start, func(t *testing.T) {
			n, f, path := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
			recordtest.Put(n.state, cxID, recordtest.Row{Launcher: "codex", Model: start})
			cxModelAnswers(t, f, path, "gpt-a", nil)
			check := func(want, running string) {
				t.Helper()
				s := paneRow(t, n, cxID)
				if s.RequestedModel == nil {
					t.Fatal("missing requested_model")
				}
				if *s.RequestedModel != want || s.Model != running {
					t.Fatalf("model %q, requested %q, want %q / %q", s.Model, *s.RequestedModel, running, want)
				}
			}
			check(start, "gpt-a")
			if err := cxModes(t, n, map[string]any{"effort": "low"}); err != nil {
				t.Fatal(err)
			}
			check(start, "gpt-a")
			if err := cxModes(t, n, map[string]any{"model": "gpt-b"}); err != nil {
				t.Fatal(err)
			}
			if got := n.pickedModel(cxID); got != "gpt-b" {
				t.Fatalf("pick before the next rollout scan = %q, want gpt-b", got)
			}
			check("gpt-b", "gpt-b")
			if err := cxModes(t, n, map[string]any{"model": "gpt-a", "effort": "medium"}); err != nil {
				t.Fatal(err)
			}
			check("gpt-a", "gpt-a")
		})
	}
}

func TestCodexTerminalRequestedModelAfterReload(t *testing.T) {
	n, _, path := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
	recordtest.Put(n.state, cxID, recordtest.Row{Launcher: "codex", Model: "gpt-a"})
	// A node loading an existing terminal has the original launch and Codex's settings, no in-memory picks.
	appendLine(t, path, cxSettingsLine("gpt-b", "medium"))
	appendLine(t, path, cxSettingsLine("gpt-b", "max"))
	s := paneRow(t, n, cxID)
	if s.RequestedModel == nil {
		t.Fatal("missing requested_model")
	}
	if *s.RequestedModel != "gpt-b" || s.Model != "gpt-b" || s.Effort != "max" {
		t.Fatalf("model %q, requested %q, effort %q", s.Model, *s.RequestedModel, s.Effort)
	}
	// Reusing the rollout for a new launch must not revive an earlier switch.
	recordtest.Put(n.state, cxID, recordtest.Row{Launcher: "codex", Model: "gpt-a", StartedAt: time.Now().Add(time.Second)})
	if s := paneRow(t, n, cxID); s.RequestedModel == nil || *s.RequestedModel != "gpt-a" {
		t.Fatal("a switch before the new launch replaced its pick")
	}
}

func TestCodexTerminalLaunchSettings(t *testing.T) {
	n, f, path := cxTerminalNode(t, proto.StatusIdle, "0.172.0", "", "")
	if err := os.WriteFile(path, []byte(cxToday(strings.Replace(cxMeta, "0.163.0", "0.172.0", 1))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := codexmodel.HomeOf(path)
	recordtest.Put(n.state, cxID, recordtest.Row{Launcher: "codex", Cwd: t.TempDir()})
	for file, content := range map[string]string{
		"config.toml":       "model = 'gpt-a'\nmodel_reasoning_effort = 'high'\nservice_tier = 'fast'\n",
		"models_cache.json": strings.Replace(cxModelsCache, `"slug":"gpt-a"`, `"slug":"gpt-a","service_tiers":[{"id":"priority"},{"id":"ultrafast"}]`, 1),
	} {
		if err := os.WriteFile(filepath.Join(home, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := paneRow(t, n, cxID)
	if s.Model != "gpt-a" || s.Effort != "high" || s.ServiceTier != "priority" || len(s.ServiceTiers) != 3 || s.ServiceTiers[2].ID != "ultrafast" {
		t.Fatalf("startup config: %q / %q / %q, tiers %+v", s.Model, s.Effort, s.ServiceTier, s.ServiceTiers)
	}
	if _, err := request(t, n, "session.speed", map[string]any{"session_id": cxID, "service_tier": "unknown"}); err == nil || len(cxTyped(f)) != 0 {
		t.Fatalf("unadvertised speed: %v", err)
	}
	f.after(func(c herdrCall) {
		if c.Method != "agent.prompt" {
			return
		}
		tier := map[string]string{"/model --speed=fast": "priority", "/model --speed=ultrafast": "ultrafast", "/model --speed=standard": "default"}[str(c.Params["text"])]
		if tier != "" {
			appendLine(t, path, strings.Replace(cxSettingsLine("gpt-a", "high"), `"reasoning_effort":`, `"service_tier":"`+tier+`","reasoning_effort":`, 1))
		}
	})
	for _, tier := range []string{"ultrafast", "default", "priority"} {
		if _, err := request(t, n, "session.speed", map[string]any{"session_id": cxID, "service_tier": tier}); err != nil {
			t.Fatal(err)
		}
		if s := paneRow(t, n, cxID); s.ServiceTier != tier || s.Effort != "high" {
			t.Fatalf("confirmed speed: %q / %q", s.ServiceTier, s.Effort)
		}
	}
	appendLine(t, path, cxSettingsLine("gpt-c", ""))
	n.forgetMeta(path)
	if s := paneRow(t, n, cxID); s.Model != "gpt-c" || s.Effort != "" || len(s.ServiceTiers) != 0 {
		t.Fatalf("recorded settings: %q / %q, tiers %+v", s.Model, s.Effort, s.ServiceTiers)
	}
}

func TestCodexTerminalLaunchOverride(t *testing.T) {
	n, _, path := cxTerminalNode(t, proto.StatusIdle, "0.172.0", "", "")
	withCodexLaunchers(t, map[string][]string{"demo": {"codex", "-m", "gpt-b", "-c", "model_reasoning_effort=max"}})
	recordtest.Put(n.state, cxID, recordtest.Row{Launcher: "demo", Cwd: t.TempDir(), CodexStartTier: "default"})
	terminal := codexterminal.Terminal{Home: codexmodel.HomeOf(path)}
	if got := n.terminalModes().TerminalSettingsOf(cxID, terminal, codexterminal.ModeFacts{}); got != (codexterminal.TerminalSettings{Model: "gpt-b", Effort: "max", Tier: "default"}) {
		t.Fatalf("launcher settings: %+v", got)
	}
	recordtest.Put(n.state, cxID, recordtest.Row{Launcher: "demo", Cwd: t.TempDir(), Model: "gpt-a", ModelEffort: "low", CodexStartTier: "priority"})
	if got := n.terminalModes().TerminalSettingsOf(cxID, terminal, codexterminal.ModeFacts{}); got != (codexterminal.TerminalSettings{Model: "gpt-a", Effort: "low", Tier: "priority"}) {
		t.Fatalf("explicit launch settings: %+v", got)
	}
}

// The phone's pick goes in as one /model line, and is made once the rollout records it: an effort alone; a model,
// keeping the effort the new model takes (Codex would put it on its default); a model that does not take it, which
// Codex puts on its default; both at once. Mid-turn too. The row shows the new values from the record.
func TestCodexTerminalModesTyped(t *testing.T) {
	for _, c := range []struct {
		name, status, effortNow string
		params                  map[string]any
		typed                   string
		model, effort           string
	}{
		{"effort", proto.StatusIdle, "medium", map[string]any{"effort": "high"}, "/model --reasoning=high", "gpt-a", "high"},
		{"model keeps the effort", proto.StatusIdle, "medium", map[string]any{"model": "gpt-b"}, "/model gpt-b --reasoning=medium", "gpt-b", "medium"},
		{"model it does not take", proto.StatusIdle, "high", map[string]any{"model": "gpt-b"}, "/model gpt-b", "gpt-b", "low"},
		{"both", proto.StatusIdle, "medium", map[string]any{"model": "gpt-b", "effort": "max"}, "/model gpt-b --reasoning=max", "gpt-b", "max"},
		{"mid-turn", proto.StatusWorking, "medium", map[string]any{"effort": "low"}, "/model --reasoning=low", "gpt-a", "low"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, f, path := cxTerminalNode(t, c.status, "0.169.1", "gpt-a", c.effortNow)
			cxModelAnswers(t, f, path, "gpt-a", nil)
			if err := cxModes(t, n, c.params); err != nil {
				t.Fatal(err)
			}
			if typed := cxTyped(f); len(typed) != 1 || typed[0] != c.typed {
				t.Fatalf("typed %q", typed)
			}
			if s := paneRow(t, n, cxID); s.Model != c.model || s.Effort != c.effort {
				t.Errorf("row %q / %q", s.Model, s.Effort)
			}
		})
	}
	t.Run("what it runs already", func(t *testing.T) {
		n, f, path := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		cxModelAnswers(t, f, path, "gpt-a", nil)
		for _, p := range []map[string]any{{"effort": "medium"}, {"model": "gpt-a"}, {"model": "gpt-a", "effort": "medium"}} {
			if err := cxModes(t, n, p); err != nil {
				t.Fatal(err)
			}
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
}

// Every refusal says why, with nothing typed when it is the node's own: a permission mode, a level the model does not
// take, an older Codex, no rollout yet, a draft in the box, a dialog on the screen, a botmux pane, a subagent. Codex's
// own refusal is passed on in its words; a Codex still starting gets one more try, and its second answer is passed on;
// a change the rollout never shows is unconfirmed, typed once.
func TestCodexTerminalModesRefused(t *testing.T) {
	t.Run("permission mode", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		if err := cxModes(t, n, map[string]any{"permission_mode": "plan", "effort": "high"}); err == nil || !strings.Contains(err.Error(), "权限模式要在电脑上改") {
			t.Fatalf("err %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("no permission or unknown screen input", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
			if err := cxModes(t, n, map[string]any{"permission_mode": mode, "model": "gpt-a", "effort": "high"}); err == nil {
				t.Fatalf("accepted %s", mode)
			}
		}
		f.setScreen(cxPane, "unknown prompt")
		if err := cxModes(t, n, map[string]any{"effort": "high"}); refusalCode(err) != screen.DialogOpen {
			t.Fatalf("unknown screen: %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("level the model does not take", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		if err := cxModes(t, n, map[string]any{"effort": "max"}); err == nil || !strings.Contains(err.Error(), "low / medium / high") {
			t.Fatalf("err %v", err)
		}
		if err := cxModes(t, n, map[string]any{"model": "gpt-c", "effort": "low"}); err == nil || !strings.Contains(err.Error(), "不支持设置思考强度") {
			t.Fatalf("a model with no levels: %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("older Codex", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.163.0", "gpt-a", "medium")
		if err := cxModes(t, n, map[string]any{"effort": "high"}); refusalCode(err) != proto.CodeModesCodexVersion {
			t.Fatalf("err %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("no rollout yet", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		fresh := "01a19756-0000-7000-8000-000000000001"
		seedLiveAgent(n, fresh, host.Agent{Agent: "codex", PaneID: "w1:p2", AgentStatus: proto.StatusIdle})
		if _, err := request(t, n, "session.modes", map[string]any{"session_id": fresh, "effort": "high"}); refusalCode(err) != proto.CodeModesCodexNoRollout {
			t.Fatalf("err %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("draft in the box", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		f.setScreen(cxPane, cxBox("half typed"))
		if err := cxModes(t, n, map[string]any{"effort": "high"}); refusalCode(err) != screen.InputDraft {
			t.Fatalf("err %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("Codex refuses", func(t *testing.T) {
		n, f, path := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		words := "Model 'gpt-x' is unavailable. Use /model to see available models."
		cxModelAnswers(t, f, path, "gpt-a", func(string) string { return words })
		err := cxModes(t, n, map[string]any{"model": "gpt-x"})
		if refusalCode(err) != proto.CodeModesCodexRefused || err.Error() != words {
			t.Fatalf("err %v", err)
		}
		if got := n.pickedModel(cxID); got != "" {
			t.Fatalf("recorded refused pick %q", got)
		}
		if typed := cxTyped(f); len(typed) != 1 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("still starting", func(t *testing.T) {
		n, f, path := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		var mu sync.Mutex
		tries := 0
		cxModelAnswers(t, f, path, "gpt-a", func(string) string {
			mu.Lock()
			defer mu.Unlock()
			if tries++; tries == 1 {
				return "Session is still starting; try /model again in a moment."
			}
			f.setScreen(cxPane, cxEmpty)
			return ""
		})
		if err := cxModes(t, n, map[string]any{"effort": "high"}); err != nil {
			t.Fatal(err)
		}
		if typed := cxTyped(f); len(typed) != 2 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("unconfirmed", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		err := cxModes(t, n, map[string]any{"model": "gpt-b", "effort": "low"})
		var re *rpc.Error
		if refusalCode(err) != proto.CodeModesCodexUnconfirmed || !errors.As(err, &re) || sessionexec.DeliveredOf(re) != sessionexec.DeliveredUnknown {
			t.Fatalf("err %v", err)
		}
		if got := n.pickedModel(cxID); got != "" {
			t.Fatalf("recorded unconfirmed pick %q", got)
		}
		if typed := cxTyped(f); len(typed) != 1 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("still starting twice", func(t *testing.T) {
		// Codex prints its answer again below the first: the second try's answer is new, and passed on.
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		words := "Session is still starting; try /model again in a moment."
		var mu sync.Mutex
		shown := "• Done.\n\n"
		f.after(func(c herdrCall) {
			if c.Method != "agent.prompt" || !strings.HasPrefix(str(c.Params["text"]), "/model") {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			shown += "■ " + words + "\n\n"
			f.setScreen(cxPane, shown+"› Ask Codex to do anything\n\n  gpt-6 low · /private/tmp/project\n")
		})
		err := cxModes(t, n, map[string]any{"effort": "high"})
		if refusalCode(err) != proto.CodeModesCodexRefused || err.Error() != words {
			t.Fatalf("err %v", err)
		}
		if typed := cxTyped(f); len(typed) != 2 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("dialog on the screen", func(t *testing.T) {
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		f.setScreen(cxPane, screenFixture(t, "codex-0.163.0-exec-approval-120.txt"))
		if err := cxModes(t, n, map[string]any{"effort": "high"}); refusalCode(err) != screen.DialogOpen {
			t.Fatalf("err %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("botmux pane", func(t *testing.T) {
		// botmux hands what is typed over as a whole message: /model would reach the model as a turn.
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		a := n.panes.View().Agent(cxID)
		a.PaneID = host.Botmux + ":b1"
		seedLiveAgent(n, cxID, a)
		if s := paneRow(t, n, cxID); s.Capabilities != nil && s.Capabilities.Model != nil && *s.Capabilities.Model || len(s.Efforts) != 0 {
			t.Fatalf("a botmux pane offers model %v, efforts %v", s.Capabilities.Model, s.Efforts)
		}
		if err := cxModes(t, n, map[string]any{"effort": "high"}); err == nil || !strings.Contains(err.Error(), "Codex / TRAE CLI 的会话不支持") {
			t.Fatalf("err %v", err)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
	t.Run("subagent", func(t *testing.T) {
		// Its parent drives it, through the app-server the parent runs on: nothing is typed into the pane.
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		resetCodexPool(n)
		home := canonicalCodexHome(filepath.Join(n.home, ".codex"), n.home)
		n.codexPool.Configure(proto.CodexConfig{LegacyHome: home}) // the default home keeps the thread ids as they are
		if id := n.codexPool.Register(home, cxID, ""); id != cxID {
			t.Fatalf("registered as %q", id)
		}
		fixtureLoaded(t, n, home, "daemon", cxID, map[string]any{"parentThreadId": "01a19756-0000-7000-8000-0000000000aa"})
		if _, _, ok := n.terminalModes().OnTerminal(cxID); ok {
			t.Fatal("a subagent counted as on the terminal route")
		}
		if err := cxModes(t, n, map[string]any{"effort": "high"}); err == nil {
			t.Fatal("a subagent's effort changed")
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q", typed)
		}
	})
}

// resetCodexVersionTestHooks resets the process-lookup and binary-version test seams and cache between tests.
func resetCodexVersionTestHooks(t *testing.T) {
	t.Helper()
	oldExec, oldArgv, oldRun := codexterminal.ProcessExecPath, processArgv, codexterminal.RunVersion
	oldTimeout, oldRetry := codexterminal.BinaryVersionTimeout, codexterminal.BinaryVersionRetry
	clearCache := func() {
		codexdiscovery.ResetBinaryVersionCache()
	}
	clearCache()
	t.Cleanup(func() {
		codexterminal.ProcessExecPath, processArgv, codexterminal.RunVersion = oldExec, oldArgv, oldRun
		codexterminal.BinaryVersionTimeout, codexterminal.BinaryVersionRetry = oldTimeout, oldRetry
		clearCache()
	})
}

// writeFakeCodexBin writes an executable file at path and returns its path. On Unix it is a runnable shell script that
// records each `--version` invocation into countFile (when non-empty) and runs body; on Windows a regular placeholder
// file is written for stubbed-runner tests.
func writeFakeCodexBin(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(body, "#!") {
		return fakeexe.Write(t, path, body) // <path>.exe on Windows (#32726)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func setPaneForegroundPIDs(f *fakeHerdr, pids ...int) {
	procs := make([]any, 0, len(pids))
	for _, pid := range pids {
		procs = append(procs, map[string]any{"pid": pid, "name": "codex", "argv0": "codex"})
	}
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": procs}})
}

// Issue #13290: the running Codex binary's version decides whether `/model` takes arguments, not the rollout's first
// session_meta. A pre-0.169 session resumed by 0.169+ offers model/effort and switches them; a session whose running
// Codex is older than 0.169 is refused with modes_codex_version with nothing typed, whatever started it; an unreadable
// process or failing binary falls back to session_meta.cli_version; unknown on both sides stays refused.
func TestCodexTerminalRunningVersion(t *testing.T) {
	t.Run("pre-0.169 rollout resumed by 0.169+ switches model and effort", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, f, path := cxTerminalNode(t, proto.StatusIdle, "0.163.0", "gpt-a", "medium")
		cxModelAnswers(t, f, path, "gpt-a", nil)
		bin := writeFakeCodexBin(t, filepath.Join(t.TempDir(), "codex"), "stub")
		const pid = 41001
		setPaneForegroundPIDs(f, pid)
		codexterminal.ProcessExecPath = func(p int) string {
			if p == pid {
				return bin
			}
			return ""
		}
		codexterminal.RunVersion = func(_ context.Context, exe string) ([]byte, error) {
			if exe != bin {
				t.Errorf("unexpected exe %q", exe)
			}
			return []byte("codex-cli 0.169.1\n"), nil
		}
		s := paneRow(t, n, cxID)
		if s.Capabilities.Model == nil || !*s.Capabilities.Model {
			t.Fatalf("capabilities.model = %v, want true", s.Capabilities.Model)
		}
		if !slices.Equal(s.Efforts, []string{"low", "medium", "high"}) {
			t.Fatalf("efforts = %v, want [low medium high]", s.Efforts)
		}
		if err := cxModes(t, n, map[string]any{"model": "gpt-b", "effort": "max"}); err != nil {
			t.Fatalf("session.modes refused: %v", err)
		}
		if typed := cxTyped(f); len(typed) != 1 || typed[0] != "/model gpt-b --reasoning=max" {
			t.Fatalf("typed %q", typed)
		}
		if row := paneRow(t, n, cxID); row.Model != "gpt-b" || row.Effort != "max" {
			t.Fatalf("row after switch = %q / %q", row.Model, row.Effort)
		}
	})

	t.Run("pre-0.169 rollout resumed by prerelease 0.171.0-alpha.13.2", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.163.0", "gpt-a", "medium")
		bin := writeFakeCodexBin(t, filepath.Join(t.TempDir(), "codex"), "stub")
		const pid = 41002
		setPaneForegroundPIDs(f, pid)
		codexterminal.ProcessExecPath = func(p int) string {
			if p == pid {
				return bin
			}
			return ""
		}
		codexterminal.RunVersion = func(context.Context, string) ([]byte, error) {
			return []byte("codex-cli 0.171.0-alpha.13.2\n"), nil
		}
		s := paneRow(t, n, cxID)
		if s.Capabilities.Model == nil || !*s.Capabilities.Model {
			t.Fatalf("capabilities.model = %v, want true", s.Capabilities.Model)
		}
	})

	t.Run("0.170 rollout resumed by pre-0.169 binary refused with nothing typed", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.170.0", "gpt-a", "medium")
		bin := writeFakeCodexBin(t, filepath.Join(t.TempDir(), "codex"), "stub")
		const pid = 41003
		setPaneForegroundPIDs(f, pid)
		codexterminal.ProcessExecPath = func(p int) string {
			if p == pid {
				return bin
			}
			return ""
		}
		codexterminal.RunVersion = func(context.Context, string) ([]byte, error) {
			return []byte("codex-cli 0.168.2\n"), nil
		}
		s := paneRow(t, n, cxID)
		if s.Capabilities.Model != nil && *s.Capabilities.Model {
			t.Fatalf("downgraded Codex offered model control")
		}
		if len(s.Efforts) != 0 {
			t.Fatalf("downgraded Codex offered efforts %v", s.Efforts)
		}
		if err := cxModes(t, n, map[string]any{"effort": "high"}); refusalCode(err) != proto.CodeModesCodexVersion {
			t.Fatalf("err = %v, want %s", err, proto.CodeModesCodexVersion)
		}
		if typed := cxTyped(f); len(typed) != 0 {
			t.Fatalf("typed %q into downgraded Codex", typed)
		}
	})

	t.Run("binary error falls back to rollout session_meta cli_version", func(t *testing.T) {
		for _, tc := range []struct {
			name, rolloutVer string
			runOut           string
			runErr           error
			wantModel        bool
		}{
			{"exec error with 0.169 rollout", "0.169.1", "", errors.New("permission denied"), true},
			{"exec error with 0.163 rollout", "0.163.0", "", errors.New("permission denied"), false},
			{"unparseable output with 0.169 rollout", "0.169.1", "not a version", nil, true},
			{"missing version on both sides", "", "", errors.New("failed"), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resetCodexVersionTestHooks(t)
				n, f, _ := cxTerminalNode(t, proto.StatusIdle, tc.rolloutVer, "gpt-a", "medium")
				bin := writeFakeCodexBin(t, filepath.Join(t.TempDir(), "codex"), "stub")
				const pid = 41004
				setPaneForegroundPIDs(f, pid)
				codexterminal.ProcessExecPath = func(p int) string {
					if p == pid {
						return bin
					}
					return ""
				}
				codexterminal.RunVersion = func(context.Context, string) ([]byte, error) {
					return []byte(tc.runOut), tc.runErr
				}
				s := paneRow(t, n, cxID)
				if got := s.Capabilities.Model != nil && *s.Capabilities.Model; got != tc.wantModel {
					t.Fatalf("capabilities.model = %v, want %v", got, tc.wantModel)
				}
				if !tc.wantModel {
					if err := cxModes(t, n, map[string]any{"effort": "high"}); refusalCode(err) != proto.CodeModesCodexVersion {
						t.Fatalf("err = %v, want %s", err, proto.CodeModesCodexVersion)
					}
				}
			})
		}
	})

	t.Run("unreadable process falls back to rollout cli_version", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		setPaneForegroundPIDs(f, 41005)
		codexterminal.ProcessExecPath = func(int) string { return "" } // another user or remote pane
		called := false
		codexterminal.RunVersion = func(context.Context, string) ([]byte, error) {
			called = true
			return nil, nil
		}
		s := paneRow(t, n, cxID)
		if s.Capabilities.Model == nil || !*s.Capabilities.Model {
			t.Fatal("fallback to 0.169.1 rollout failed when process executable was unreadable")
		}
		if called {
			t.Fatal("ran --version when no executable was resolved")
		}
	})

	t.Run("ForegroundPID resolves version without pane.process_info", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.163.0", "gpt-a", "medium")
		bin := writeFakeCodexBin(t, filepath.Join(t.TempDir(), "codex"), "stub")
		const pid = 41006
		a := n.panes.View().Agent(cxID)
		a.ForegroundPID = pid
		seedLiveAgent(n, cxID, a)
		codexterminal.ProcessExecPath = func(p int) string {
			if p == pid {
				return bin
			}
			return ""
		}
		codexterminal.RunVersion = func(context.Context, string) ([]byte, error) {
			return []byte("codex-cli 0.170.0\n"), nil
		}
		s := paneRow(t, n, cxID)
		if s.Capabilities.Model == nil || !*s.Capabilities.Model {
			t.Fatal("ForegroundPID did not enable terminal model controls")
		}
		for _, c := range f.calls() {
			if c.Method == "pane.process_info" {
				t.Fatal("queried pane.process_info despite readable ForegroundPID")
			}
		}
	})

	t.Run("skips non-codex foreground binaries and prefers exact codex name", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.163.0", "gpt-a", "medium")
		dir := t.TempDir()
		zshBin := writeFakeCodexBin(t, filepath.Join(dir, "zsh"), "stub")
		helperBin := writeFakeCodexBin(t, filepath.Join(dir, "codex-mcp-server"), "stub")
		codexBin := writeFakeCodexBin(t, filepath.Join(dir, "codex"), "stub")
		setPaneForegroundPIDs(f, 41010, 41011, 41012)
		codexterminal.ProcessExecPath = func(p int) string {
			switch p {
			case 41010:
				return zshBin
			case 41011:
				return helperBin
			case 41012:
				return codexBin
			}
			return ""
		}
		var ran []string
		codexterminal.RunVersion = func(_ context.Context, exe string) ([]byte, error) {
			ran = append(ran, exe)
			return []byte("codex-cli 0.169.1\n"), nil
		}
		s := paneRow(t, n, cxID)
		if s.Capabilities.Model == nil || !*s.Capabilities.Model {
			t.Fatal("exact codex binary not selected")
		}
		if !slices.Equal(ran, []string{codexBin}) {
			t.Fatalf("ran --version on %v, want only [%s]", ran, codexBin)
		}
	})

	t.Run("resolves interpreter wrapper script via process argv", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.163.0", "gpt-a", "medium")
		dir := t.TempDir()
		nodeBin := writeFakeCodexBin(t, filepath.Join(dir, "node"), "stub")
		script := writeFakeCodexBin(t, filepath.Join(dir, "codex.js"), "#!/usr/bin/env node\n")
		setPaneForegroundPIDs(f, 41020)
		codexterminal.ProcessExecPath = func(p int) string {
			if p == 41020 {
				return nodeBin
			}
			return ""
		}
		processArgv = func(p int) ([]string, error) {
			if p == 41020 {
				return []string{nodeBin, "--no-warnings", script, "resume"}, nil
			}
			return nil, errors.New("unknown pid")
		}
		codexterminal.RunVersion = func(_ context.Context, exe string) ([]byte, error) {
			if exe != script {
				t.Fatalf("ran --version on %q, want %q", exe, script)
			}
			return []byte("codex-cli 0.169.2\n"), nil
		}
		s := paneRow(t, n, cxID)
		if s.Capabilities.Model == nil || !*s.Capabilities.Model {
			t.Fatal("wrapper script version did not enable model control")
		}
	})

	t.Run("missing hosts falls back to rollout version without panicking", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		n, _, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
		n.hosts = nil
		if _, why, ok := n.terminalModes().OnTerminal(cxID); !ok || why != nil {
			t.Fatalf("codexOnTerminal with nil hosts: why=%v ok=%v", why, ok)
		}
	})
}

// When a terminal-backed Codex session already runs with the requested model and effort, session.modes reports
// changed=false so a subsequent refused step (such as ultracode) is not misreported as a partial change.
func TestCodexTerminalNoopReportsChangedFalse(t *testing.T) {
	n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.169.1", "gpt-a", "medium")
	res, err := request(t, n, "session.modes", map[string]any{"session_id": cxID, "model": "gpt-a", "effort": "medium"})
	if err != nil {
		t.Fatalf("no-op codex session.modes: %v", err)
	}
	if res["changed"] != false || len(cxTyped(f)) != 0 {
		t.Fatalf("no-op codex reply=%v typed=%v, want changed=false and nothing typed", res, cxTyped(f))
	}
}
