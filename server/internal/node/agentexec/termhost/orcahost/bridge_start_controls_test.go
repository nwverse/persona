package orcahost_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const bridgeStartHubID = "0d000000-0000-4000-8000-00000000c0de"

const bridgeChatRuntimeMissing = "Codex can't open as a chat here because its chat runtime isn't installed on this host " +
	"(install it from a new chat tab in Orca). Start it in a terminal instead."

func startChatStartBridge(t *testing.T) (*rpcBridge, *orcaisotest.Chats) {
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
	h := startChatsBridge(t, o, nil)
	return h, o
}

func startControlsBridge(t *testing.T, current map[string]any) (*rpcBridge, *orcaisotest.Chats) {
	t.Helper()
	o := orcaisotest.NewChats(t)
	o.Controls(current)
	h := startChatsBridge(t, o, nil)
	return h, o
}

func orcaChatRefusal(t *testing.T, err error) (code, reason, program string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	var data struct{ Reason, Program, Delivered string }
	if json.Unmarshal(re.Data, &data) != nil || data.Delivered != "none" {
		t.Fatalf("data %s", re.Data)
	}
	return re.Code, data.Reason, data.Program
}

// An Orca whose agent.launch has no chat surface (an older one) offers no launcher, nor does one that is not running.
func TestOrcaBridgeOffersNoLaunchersWithoutChatStarts(t *testing.T) {
	o := orcaisotest.NewChats(t)
	o.Fake.Handle("preflight.installedAgents", func(map[string]any) any { return map[string]any{"agents": []any{"claude", "codex"}} })
	h := startChatsBridge(t, o, nil)
	if ls := h.launchersMap(); len(ls) != 0 {
		t.Fatalf("launchers %+v", ls)
	}
	if row, _ := h.row(orcaisotest.ChatUUID); row == nil || row.Launcher != "" {
		t.Fatalf("row %+v", row)
	}
}

// A start whose chat Orca already has (made before the node restarted, the hub asking again) launches nothing and
// answers with that chat.
func TestOrcaBridgeStartFindsTheChatAgain(t *testing.T) {
	h, o := startChatStartBridge(t)
	waitUntil(t, "the launchers", func() bool { return len(h.launchersMap()) == 2 })
	o.Fake.Handle("agentSession.history", func(p map[string]any) any {
		return map[string]any{"ok": true, "page": map[string]any{"fence": 1, "working": false, "epoch": "ep-9", "items": []any{},
			"liveCursor": map[string]any{"epoch": "ep-9", "sequence": 0}}}
	})
	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/w/app", "prompt": "Fix the flaky test",
		"launcher": "orca-claude", "session_id": bridgeStartHubID})
	if err != nil || !strings.Contains(string(raw), bridgeStartHubID) {
		t.Fatalf("start %s %v", raw, err)
	}
	if launches := o.Fake.Params("agent.launch"); len(launches) != 0 {
		t.Fatalf("launched again: %v", launches)
	}
}

// A folder no Orca worktree holds (and no Git repository to add) is refused in the user's words, with nothing
// started in an unrelated workspace; so is a permission mode Orca does not take for the provider.
func TestOrcaBridgeStartRefusals(t *testing.T) {
	h, o := startChatStartBridge(t)
	waitUntil(t, "the launchers", func() bool { return len(h.launchersMap()) == 2 })
	_, err := h.call(t, "session.start", map[string]any{"cwd": t.TempDir(), "prompt": "hi", "launcher": "orca-claude",
		"session_id": bridgeStartHubID})
	if rpcErrCode(err) != "unsupported" || !strings.Contains(err.Error(), "Orca") {
		t.Fatalf("folder outside Orca: %v", err)
	}
	_, err = h.call(t, "session.start", map[string]any{"cwd": "/w/app", "prompt": "hi", "launcher": "orca-codex",
		"permission_mode": "acceptEdits", "session_id": bridgeStartHubID})
	if err == nil || !strings.Contains(err.Error(), "acceptEdits") {
		t.Fatalf("accept-edits on Codex: %v", err)
	}
	if launches := o.Fake.Params("agent.launch"); len(launches) != 0 {
		t.Fatalf("launched %v", launches)
	}
}

// Orca 1.4.277 names the providers it runs as chats (agentSession.agents): an installed agent it does not run as one gets
// no launcher. An Orca without the method offers every installed one.
func TestOrcaBridgeOffersOnlyTheChatsOrcaRuns(t *testing.T) {
	o := orcaisotest.NewChats(t)
	o.Fake.SetStatus(map[string]any{"capabilities": append(append([]string{}, orcaisotest.ControlsCaps...), orcart.CapChatLaunch)})
	o.Fake.Handle("preflight.installedAgents", func(map[string]any) any { return map[string]any{"agents": []any{"claude", "codex"}} })
	o.Fake.Handle("agentSession.agents", func(map[string]any) any {
		return map[string]any{"agents": []any{map[string]any{"agent": "claude", "managedRuntime": true},
			map[string]any{"agent": "pi"}}}
	})
	h := startChatsBridge(t, o, nil)
	waitUntil(t, "Claude Code's chat launcher", func() bool { return len(h.launchersMap()) == 1 })
	if ls := h.launchersMap(); ls["orca-claude"].Name == "" {
		t.Fatalf("launchers %+v", ls)
	}
}

// A provider whose chat Orca refuses to open for a missing chat runtime (a fresh Orca 1.4.277) is refused in those words,
// nothing started, and its launcher is withdrawn at once, so New Agent offers it no more and its default start stays in
// a terminal; the other provider's stays. Orca showing a new chat of it (the person installed the runtime from a new
// chat tab in Orca) offers it again, and so does Orca starting again.
func TestOrcaBridgeWithdrawsAChatWhoseRuntimeOrcaLacks(t *testing.T) {
	h, o := startChatStartBridge(t)
	o.Fake.Handle("agent.launch", func(p map[string]any) any {
		if p["agent"] == "codex" {
			return orcarttest.Refuse("agent_launch_surface_unavailable", bridgeChatRuntimeMissing)
		}
		return map[string]any{"sessionId": p["sessionId"]}
	})
	waitUntil(t, "the launchers", func() bool { return len(h.launchersMap()) == 2 })
	start := func(id string) error {
		_, err := h.call(t, "session.start", map[string]any{"cwd": "/w/app", "prompt": "Fix the flaky test",
			"launcher": "orca-codex", "session_id": id})
		return err
	}
	err := start(bridgeStartHubID)
	words := i18n.T(i18n.Default, "rpc-errors.orca_chat_runtime_missing", i18n.Args{"program": "Codex"})
	if code, reason, program := orcaChatRefusal(t, err); code != "unsupported" || reason != "orca_chat_runtime_missing" ||
		program != "Codex" || !strings.Contains(err.Error(), words) {
		t.Fatalf("refusal %v (%s %s %s)", err, code, reason, program)
	}
	if _, ok := h.row(bridgeStartHubID); ok {
		t.Fatal("a refused start is listed")
	}
	waitUntil(t, "Codex's chat launcher withdrawn", func() bool {
		ls := h.launchersMap()
		return len(ls) == 1 && ls["orca-claude"].Name != ""
	})
	waitUntil(t, "the Codex chat no longer naming it", func() bool {
		r, ok := h.row(orcaisotest.CodexID)
		return ok && r.Launcher == ""
	})

	// The person opens a new Codex chat in Orca: Orca may have its runtime now.
	o.With(func(o *orcaisotest.Chats) {
		o.Tabs = []any{map[string]any{"type": "agent-session", "id": "agent-session:codex_new_chat", "title": "Codex Chat",
			"sessionId": "codex_new_chat", "agent": "codex"}}
	})
	waitUntil(t, "Codex's chat launcher offered again", func() bool { return len(h.launchersMap()) == 2 })

	// Refused again, then Orca quits and starts again: offered again.
	if _, reason, _ := orcaChatRefusal(t, start("0d000000-0000-4000-8000-00000000c0df")); reason != "orca_chat_runtime_missing" {
		t.Fatalf("second refusal %q", reason)
	}
	waitUntil(t, "withdrawn again", func() bool { return len(h.launchersMap()) == 1 })
	o.Fake.Stop()
	waitUntil(t, "none while Orca is not running", func() bool { return len(h.launchersMap()) == 0 })
	if err := o.Fake.Start(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "both once Orca runs again", func() bool { return len(h.launchersMap()) == 2 })
}

// Another reason Orca won't open the chat (a project under WSL) is worded as such, naming the provider, and keeps the
// launcher: it may hold for this folder only. An Orca with no chat start at all keeps its own words.
func TestOrcaBridgeChatUnavailableForAnotherReason(t *testing.T) {
	h, o := startChatStartBridge(t)
	o.Fake.Handle("agent.launch", func(map[string]any) any {
		return orcarttest.Refuse("agent_launch_surface_unavailable",
			"Claude can't open as a chat here because this workspace runs under WSL. Start it in a terminal instead.")
	})
	waitUntil(t, "the launchers", func() bool { return len(h.launchersMap()) == 2 })
	_, err := h.call(t, "session.start", map[string]any{"cwd": "/w/app", "prompt": "hi", "launcher": "orca-claude",
		"session_id": bridgeStartHubID})
	if code, reason, program := orcaChatRefusal(t, err); code != "unsupported" || reason != "orca_chat_unavailable" || program != "Claude Code" {
		t.Fatalf("refusal %v (%s %s %s)", err, code, reason, program)
	}
	polls := o.Fake.Count("worktree.ps")
	waitUntil(t, "two refreshes after the refusal", func() bool { return o.Fake.Count("worktree.ps") >= polls+2 })
	if ls := h.launchersMap(); len(ls) != 2 {
		t.Fatalf("launchers %+v", ls)
	}
}

// Plan mode is Orca's interaction mode plan; leaving it for another permission mode sets the interaction mode back
// first. A Claude chat offers full access at any time (bypass_available), and its row shows the mode Orca reports, plan
// included.
func TestOrcaBridgePlanModeAndFullAccess(t *testing.T) {
	current := map[string]any{"permissionMode": "ask", "interactionMode": "default", "effort": "high", "model": "opus"}
	h, o := startControlsBridge(t, current)
	if s, _ := h.row(orcaisotest.ChatUUID); s == nil || !s.BypassAvailable || s.PermissionMode != "default" {
		t.Fatalf("row %+v", s)
	}
	if _, err := h.call(t, "session.modes", map[string]any{"session_id": orcaisotest.ChatUUID, "permission_mode": "plan"}); err != nil {
		t.Fatal(err)
	}
	set := o.Fake.Params("agentSession.setOption")
	if len(set) != 1 || set[0]["key"] != "interactionMode" || set[0]["value"] != "plan" {
		t.Fatalf("options %v", set)
	}
	waitUntil(t, "plan on the row", func() bool {
		s, ok := h.row(orcaisotest.ChatUUID)
		return ok && s.PermissionMode == "plan"
	})
	o.Fake.Reset()
	if _, err := h.call(t, "session.modes", map[string]any{"session_id": orcaisotest.ChatUUID, "permission_mode": proto.ModeBypass}); err != nil {
		t.Fatal(err)
	}
	set = o.Fake.Params("agentSession.setOption")
	if len(set) != 2 || set[0]["key"] != "interactionMode" || set[0]["value"] != "default" ||
		set[1]["key"] != "permissionMode" || set[1]["value"] != "full-access" {
		t.Fatalf("options %v", set)
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// A model change is Orca's setOption model (rows offer it, caps.model), before the effort chosen with it.
func TestOrcaBridgeModelSwitch(t *testing.T) {
	h, o := startControlsBridge(t, map[string]any{"permissionMode": "ask", "model": "opus", "effort": "high"})
	if s, _ := h.row(orcaisotest.ChatUUID); s == nil || s.Capabilities == nil || s.Capabilities.Model != orcawire.CapOfferInherit {
		t.Fatalf("no model switch on %+v", s)
	}
	if _, err := h.call(t, "session.modes", map[string]any{"session_id": orcaisotest.ChatUUID, "model": "sonnet", "effort": "max"}); err != nil {
		t.Fatal(err)
	}
	set := o.Fake.Params("agentSession.setOption")
	if len(set) != 2 || set[0]["key"] != "model" || set[0]["value"] != "sonnet" || set[1]["key"] != "effort" || set[1]["value"] != "max" {
		t.Fatalf("options %v", set)
	}
}

// A chat of another provider (Codex) lists the permission modes Orca takes for it (its approval as default, auto, full
// access, and plan since it takes Orca's interaction mode) and the efforts its model has that Persona can send; a mode
// Orca does not take for it is refused, nothing changed.
func TestOrcaBridgeCodexModesAndEfforts(t *testing.T) {
	h, o := startControlsBridge(t, map[string]any{"permissionMode": "full-access", "interactionMode": "default",
		"model": "gpt-6.2-sol", "effort": "low"})
	waitUntil(t, "the Codex chat's efforts", func() bool {
		s, ok := h.row(orcaisotest.CodexID)
		return ok && len(s.Efforts) > 0
	})
	s, _ := h.row(orcaisotest.CodexID)
	if got := strings.Join(s.Capabilities.PermissionModes, ","); got != "default,plan,auto,bypassPermissions" ||
		strings.Join(s.Efforts, ",") != "low,xhigh" || s.PermissionMode != proto.ModeBypass || s.BypassAvailable ||
		s.Capabilities.Modes != orcawire.CapOfferInherit {
		t.Fatalf("row %+v caps %+v (modes %s)", s, s.Capabilities, got)
	}
	if _, err := h.call(t, "session.modes", map[string]any{"session_id": orcaisotest.CodexID, "permission_mode": "default"}); err != nil {
		t.Fatal(err)
	}
	if set := o.Fake.Params("agentSession.setOption"); len(set) != 1 || set[0]["key"] != "permissionMode" || set[0]["value"] != "ask" {
		t.Fatalf("options %v", set)
	}
	o.Fake.Reset()
	if _, err := h.call(t, "session.modes", map[string]any{"session_id": orcaisotest.CodexID, "permission_mode": "plan"}); err != nil {
		t.Fatal(err)
	}
	if set := o.Fake.Params("agentSession.setOption"); len(set) != 1 || set[0]["key"] != "interactionMode" || set[0]["value"] != "plan" {
		t.Fatalf("options %v", set)
	}
	o.Fake.Reset()
	_, err := h.call(t, "session.modes", map[string]any{"session_id": orcaisotest.CodexID, "permission_mode": "acceptEdits"})
	if err == nil || !strings.Contains(err.Error(), "acceptEdits") {
		t.Fatalf("accept-edits on Codex: %v", err)
	}
	if set := o.Fake.Params("agentSession.setOption"); len(set) != 0 {
		t.Fatalf("options %v", set)
	}
}

// A chat whose provider takes no interaction mode (its options report none) is not offered plan and refuses it; a
// provider Orca's table has no permission modes for is offered none.
func TestOrcaBridgeModesOrcaRefuses(t *testing.T) {
	h, o := startControlsBridge(t, map[string]any{"permissionMode": "full-access", "model": "gpt-6.2-sol"})
	waitUntil(t, "the Codex chat's options", func() bool {
		s, ok := h.row(orcaisotest.CodexID)
		return ok && s.PermissionMode == proto.ModeBypass
	})
	s, _ := h.row(orcaisotest.CodexID)
	if got := strings.Join(s.Capabilities.PermissionModes, ","); got != "default,auto,bypassPermissions" {
		t.Fatalf("modes %s", got)
	}
	if _, err := h.call(t, "session.modes", map[string]any{"session_id": orcaisotest.CodexID, "permission_mode": "plan"}); err == nil {
		t.Fatal("plan on a chat without Orca's interaction mode")
	}
	if set := o.Fake.Params("agentSession.setOption"); len(set) != 0 {
		t.Fatalf("options %v", set)
	}
}

// Rename is agentSession.rename; an Orca without it refuses in the user's words.
func TestOrcaBridgeRename(t *testing.T) {
	h, o := startControlsBridge(t, map[string]any{"permissionMode": "ask"})
	o.Fake.Handle("agentSession.rename", func(p map[string]any) any { return map[string]any{"name": p["name"], "applied": true} })
	if _, err := h.call(t, "session.rename", map[string]any{"session_id": orcaisotest.ChatUUID, "title": "Parser work"}); err != nil {
		t.Fatal(err)
	}
	got := o.Fake.Params("agentSession.rename")
	if len(got) != 1 || got[0]["sessionId"] != orcaisotest.ChatID || got[0]["name"] != "Parser work" {
		t.Fatalf("renames %v", got)
	}
	oldChats := orcaisotest.NewChats(t) // an Orca without agentSession.rename (the fake's default capabilities)
	old := startChatsBridge(t, oldChats, nil)
	if _, err := old.call(t, "session.rename", map[string]any{"session_id": orcaisotest.ChatUUID, "title": "Parser work"}); err == nil {
		t.Fatal("renamed on an Orca without agentSession.rename")
	}
}

// A rewind finds the user's message in Orca's journal by its text, its occurrence from the end and how many of the
// user's messages came after it, and goes back to before it (agentSession.rewind, by its item and the journal's epoch).
// One that does not match is refused with nothing changed, and so is one whose journal moved on meanwhile.
func TestOrcaBridgeRewind(t *testing.T) {
	h, o := startControlsBridge(t, map[string]any{"permissionMode": "ask", "model": "gpt-6.2-sol"})
	user := func(id string, seq int, text string) any {
		return map[string]any{"itemId": id, "revision": 1, "sequence": seq, "observedAt": 1793850000000 + seq,
			"body": map[string]any{"kind": "message", "role": "user", "blocks": []any{map[string]any{"type": "text", "text": text}}}}
	}
	o.With(func(o *orcaisotest.Chats) {
		o.Journal = []any{user("u-1", 2, "run the tests"), user("u-2", 5, "fix it"), user("u-3", 8, "run the tests")}
	})
	waitUntil(t, "the Codex chat, rewindable", func() bool {
		s, ok := h.row(orcaisotest.CodexID)
		return ok && s.Capabilities != nil && s.Capabilities.Rewind
	})
	rewind := func(prompt string, occurrence, after int) error {
		_, err := h.call(t, "session.rewind", map[string]any{"session_id": orcaisotest.CodexID, "prompt": prompt, "occurrence": occurrence,
			"prompts_after": after, "restore": "conversation"})
		return err
	}
	if err := rewind("run the tests", 2, 1); rpcErrCode(err) != "rewind_mismatch" {
		t.Fatalf("mismatch: %v", err)
	}
	if got := o.Fake.Params("agentSession.rewind"); len(got) != 0 {
		t.Fatalf("rewound on a mismatch: %v", got)
	}
	o.Fake.Handle("agentSession.rewind", func(map[string]any) any { return map[string]any{"ok": true, "value": map[string]any{}} })
	if err := rewind("run the tests", 2, 2); err != nil {
		t.Fatal(err)
	}
	got := o.Fake.Params("agentSession.rewind")
	if len(got) != 1 || got[0]["itemId"] != "u-1" || got[0]["expectedEpoch"] != "ep-1" {
		t.Fatalf("rewinds %v", got)
	}
	o.Fake.Handle("agentSession.rewind", func(map[string]any) any {
		return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_operation_invalid",
			"message": "agent_session_rewind:stale-epoch"}}
	})
	if err := rewind("fix it", 1, 1); rpcErrCode(err) != "rewind_mismatch" {
		t.Fatalf("stale epoch: %v", err)
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// Seen in Persona clears the chat's unread mark in Orca (agentSession.acknowledgeAttention), up to its journal's end.
func TestOrcaBridgeSeen(t *testing.T) {
	h, o := startControlsBridge(t, map[string]any{"permissionMode": "ask"})
	o.Fake.Handle("agentSession.acknowledgeAttention", func(map[string]any) any { return map[string]any{"acknowledged": true} })
	if _, err := h.call(t, "session.seen", map[string]any{"session_id": orcaisotest.ChatUUID}); err != nil {
		t.Fatal(err)
	}
	got := o.Fake.Params("agentSession.acknowledgeAttention")
	if len(got) != 1 {
		t.Fatalf("acknowledged %v", got)
	}
	cursor, _ := got[0]["observedCursor"].(map[string]any)
	if got[0]["sessionId"] != orcaisotest.ChatID || cursor["epoch"] != "ep-1" {
		t.Fatalf("seen %v", got)
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}
