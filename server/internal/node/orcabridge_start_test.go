package node

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaStartHubID is the id the hub names for a chat New Agent starts (a session id as the hub makes them).
const orcaStartHubID = "0d000000-0000-4000-8000-00000000c0de"

// orcaChatStartNode is orcaBridgeNode on an Orca that starts chats (agent.launch's chat surface) and found Claude Code
// and Codex installed (and an agent it does not run as a chat), whose launches the fake takes.
func orcaChatStartNode(t *testing.T) (*Node, *orcaisotest.Chats) {
	t.Helper()
	o := orcaisotest.NewChats(t)
	o.Fake.SetStatus(map[string]any{"capabilities": append(append([]string{}, orcaisotest.ControlsCaps...), orcart.CapChatLaunch)})
	o.Fake.Handle("preflight.installedAgents", func(map[string]any) any {
		return map[string]any{"agents": []any{"claude", "codex", "a-terminal-only-tool"}}
	})
	o.Fake.Handle("agentSession.options", func(map[string]any) any {
		return map[string]any{"current": map[string]any{"permissionMode": "ask", "model": "gpt-6.2-sol"},
			"models": []any{map[string]any{"id": "gpt-6.2-sol", "label": "Sol", "isDefault": true, "efforts": []any{"low", "high", "ultra"}},
				map[string]any{"id": "gpt-6.2-mini", "label": "Mini", "efforts": []any{}}}}
	})
	o.Fake.Handle("agent.launch", func(p map[string]any) any { return map[string]any{"sessionId": p["sessionId"]} })
	n, _ := orcaBridgeNodeOn(t, o)
	waitFor(t, "the chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.ChatUUID]; return ok })
	return n, o
}

// orcaLaunchersOf are the Orca bridge's entries in launchers.list.
func orcaLaunchersOf(t *testing.T, n *Node) map[string]proto.Launcher {
	t.Helper()
	raw, err := nodeCall(t, n, "launchers.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var res struct{ Launchers []proto.Launcher }
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	out := map[string]proto.Launcher{}
	for _, l := range res.Launchers {
		if strings.HasPrefix(l.Name, "orca-") {
			out[l.Name] = l
		}
	}
	return out
}

// New Agent offers one launcher per provider Orca runs as a chat and found installed: Claude Code's with Claude
// Code's choices, Codex's with the permission modes Orca takes for it and the models its chats list (the efforts
// Persona can send). Every open chat names its provider's launcher, so its model picker lists Orca's models.
func TestOrcaBridgeOffersChatLaunchers(t *testing.T) {
	n, _ := orcaChatStartNode(t)
	waitFor(t, "the launchers", func() bool { return len(orcaLaunchersOf(t, n)) == 2 })
	ls := orcaLaunchersOf(t, n)
	claude, codex := ls["orca-claude"], ls["orca-codex"]
	if claude.DisplayName != "Orca chat · Claude Code" || claude.Agent != "" || claude.PermissionModes != 0 || claude.Source != proto.EngineOrca {
		t.Fatalf("claude launcher %+v", claude)
	}
	if codex.DisplayName != "Orca chat · Codex" || codex.Agent != "codex" ||
		strings.Join(codex.PermissionModes.List(), ",") != "default,auto,bypassPermissions" {
		t.Fatalf("codex launcher %+v", codex)
	}
	models, err := nodeCall(t, n, "launchers.models", map[string]any{"name": "orca-codex"})
	if err != nil || !strings.Contains(string(models), `"id":"gpt-6.2-sol"`) || !strings.Contains(string(models), `"efforts":["low","high"]`) ||
		!strings.Contains(string(models), `"id":"gpt-6.2-mini"`) {
		t.Fatalf("codex models %s %v", models, err)
	}
	waitFor(t, "the rows' launchers", func() bool {
		rows := listed(t, n)
		return rows[orcaisotest.ChatUUID].Launcher == "orca-claude" && rows[orcaisotest.CodexID].Launcher == "orca-codex"
	})
}

// A start from New Agent on an Orca chat launcher opens a chat of that provider through agent.launch's chat surface,
// in the background, in the Orca worktree holding the folder, with the first message and the form's choices in Orca's
// words; the chat is "persona-<the hub's id>" in Orca and the hub's id in Persona, listed at once and started by
// Persona. A start asked for again (its answer lost) finds that chat and launches nothing.
func TestOrcaBridgeStartsAChat(t *testing.T) {
	n, o := orcaChatStartNode(t)
	waitFor(t, "the launchers", func() bool { return len(orcaLaunchersOf(t, n)) == 2 })
	start := func() (proto.Session, error) {
		raw, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/w/app/server", "prompt": "Fix the flaky test",
			"launcher": "orca-codex", "model": "gpt-6.2-sol", "permission_mode": "auto", "effort": "high",
			"session_id": orcaStartHubID, "client_msg_id": "m-1"})
		var res struct{ Session proto.Session }
		if err == nil {
			err = json.Unmarshal(raw, &res)
		}
		return res.Session, err
	}
	s, err := start()
	if err != nil {
		t.Fatal(err)
	}
	if s.SessionID != orcaStartHubID || s.Cwd != "/w/app" || s.SpaceID != "repo::/w/app" || s.Agent != "codex" ||
		s.Status != proto.StatusWorking || !s.StartedByPersona {
		t.Fatalf("started %+v", s)
	}
	launches := o.Fake.Params("agent.launch")
	if len(launches) != 1 {
		t.Fatalf("launches %v", launches)
	}
	l := launches[0]
	target, _ := l["target"].(map[string]any)
	prompt, _ := l["prompt"].(map[string]any)
	options, _ := l["chatOptions"].(map[string]any)
	if l["agent"] != "codex" || l["sessionId"] != orca.StartPrefix+orcaStartHubID || l["surface"] != "chat" ||
		l["presentation"] != "background" || target["kind"] != "existing" || target["worktree"] != "id:repo::/w/app" ||
		prompt["text"] != "Fix the flaky test" || prompt["delivery"] != "submit" || options["permissionMode"] != "auto" ||
		options["model"] != "gpt-6.2-sol" || options["effort"] != "high" {
		t.Fatalf("launch %v", l)
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
	if r, ok := listed(t, n)[orcaStartHubID]; !ok || !r.StartedByPersona {
		t.Fatalf("not listed at once: %+v", r)
	}
	if again, err := start(); err != nil || again.SessionID != orcaStartHubID {
		t.Fatalf("again: %+v %v", again, err)
	}
	if launches := o.Fake.Params("agent.launch"); len(launches) != 1 {
		t.Fatalf("launched twice: %v", launches)
	}
}
