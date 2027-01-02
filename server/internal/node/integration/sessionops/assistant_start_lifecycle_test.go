package sessionops_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Start, empty-start, restart-why, terminal-watch, and launcher-kind normalization integration cases
// moved from the node root: they enter through startNode, public manager RPCs, isolated fake CLIs,
// and runtime plugin connections.

func TestAssistantEmptyStartWaitsForFirstMessage(t *testing.T) {
	for _, warm := range []bool{false, true} {
		for _, text := range []string{"", " \t\n"} {
			name := "cold"
			if warm {
				name = "warm"
			}
			if text != "" {
				name += "/whitespace"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv("CLI_FAKE_DIR", dir)
				n := batch3StartClaudeNode(t, nil, batch3ClaudeScript(batch3ClaudeFakeCLI), nil)
				var snapshots, acks atomic.Int32
				n.mu.Lock()
				n.answers = func(method string, params json.RawMessage) (any, bool) {
					if method != "assistant.context" {
						return nil, false
					}
					var p struct {
						Ack json.RawMessage `json:"ack"`
					}
					_ = json.Unmarshal(params, &p)
					if len(p.Ack) > 0 {
						acks.Add(1)
						return map[string]any{}, true
					}
					snapshots.Add(1)
					return batch3ViewErrorsAnswer, true
				}
				n.mu.Unlock()
				n.configure()
				cwd := startAssistantDir()

				if warm {
					n.must("assistant.warm", map[string]any{"cwd": cwd, "launcher": "claude", "model_fingerprint": "fp"})
				}
				rep := n.call("assistant.send", map[string]any{
					"cwd": cwd, "launcher": "claude", "text": text,
					"permission_mode": "default", "model_fingerprint": "fp",
				})
				id := startAssistantReplyOf(t, rep).SessionID
				// Acknowledging a later control proves the CLI consumed all earlier stdin.
				if set := n.ask("session.modes", id, map[string]any{"permission_mode": "plan"}); set.result == "" {
					t.Fatalf("session.modes(plan): %+v", set)
				}
				rawStdin, _ := os.ReadFile(filepath.Join(dir, "stdin.jsonl"))
				if inputs := batch3UserInputs(t, string(rawStdin)); len(inputs) != 0 {
					t.Fatalf("empty creation sent %d model inputs: %+v", len(inputs), inputs)
				}
				if snapshots.Load() != 0 || acks.Load() != 0 {
					t.Fatal("empty creation consumed context or acknowledged undelivered view errors")
				}
				if !batch3TurnIdle(n, id) {
					t.Fatal("empty creation left the process busy")
				}
				if s := listRows(n)[id]; s.Status != proto.StatusIdle {
					t.Fatalf("empty creation was listed as %q", s.Status)
				}
				if st := awaitRecord(n, id, func(r recordtest.Row) bool { return r.AwaitingFirstMessage }); !st.AwaitingFirstMessage {
					t.Fatal("empty creation lost its pending first message")
				}
				const message = "The first real message"
				got := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
					"session_id": id, "cwd": cwd, "launcher": "claude",
					"text": message, "permission_mode": "plan", "model_fingerprint": "fp",
				})).SessionID
				if got != id {
					t.Fatalf("first message id = %q, want %q", got, id)
				}
				n.until("first message turn idle", func() bool { return batch3TurnIdle(n, id) })
				rawStdin, _ = os.ReadFile(filepath.Join(dir, "stdin.jsonl"))
				inputs := batch3UserInputs(t, string(rawStdin))
				if len(inputs) != 1 {
					t.Fatalf("first message produced %d model inputs", len(inputs))
				}
				content := inputs[0].Message.Content
				if len(content) != 2 || !strings.Contains(content[0].Text, "<persona-context>") ||
					!strings.Contains(content[0].Text, "<persona-view-errors>") || content[1].Text != message {
					t.Fatalf("first message lost context or words: %+v", content)
				}
				n.until("the first message's context receipt", func() bool { return acks.Load() == 1 })
				if snapshots.Load() != 1 {
					t.Fatalf("read %d snapshots for one message", snapshots.Load())
				}
				awaitRecord(n, id, func(r recordtest.Row) bool { return !r.AwaitingFirstMessage })
			})
		}
	}
}

func TestAssistantImageOnlyStartStillSends(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLI_FAKE_DIR", dir)
	n := batch3StartClaudeNode(t, nil, batch3ClaudeScript(batch3ClaudeFakeCLI), nil)
	n.mu.Lock()
	n.answers = func(method string, _ json.RawMessage) (any, bool) {
		if method == "assistant.context" {
			return map[string]any{"text": "snapshot"}, true
		}
		return nil, false
	}
	n.mu.Unlock()
	n.configure()

	images := []proto.Image{{Mime: "image/png", Data: "aW1hZ2U="}}
	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"cwd": startAssistantDir(), "launcher": "claude",
		"images": images, "permission_mode": "default", "model_fingerprint": "fp",
	})).SessionID
	n.until("image-only turn idle", func() bool { return batch3TurnIdle(n, id) })
	rawStdin, _ := os.ReadFile(filepath.Join(dir, "stdin.jsonl"))
	inputs := batch3UserInputs(t, string(rawStdin))
	if len(inputs) != 1 {
		t.Fatalf("image-only input was dropped or duplicated: %+v", inputs)
	}
	content := inputs[0].Message.Content
	if len(content) != 3 || !strings.Contains(content[0].Text, "<persona-context>") || content[1].Type != "image" || content[2].Type != "text" {
		t.Fatalf("image-only input lost its context, image or saved-path note: %+v", inputs)
	}
	originals := transcript.ParseAttachedImageOriginals(content[2].Text)
	if len(originals) != 1 || originals[0] == "" {
		t.Fatalf("image-only input has no single original path: %+v", inputs)
	}
	if _, err := os.Stat(originals[0]); err != nil {
		t.Fatalf("image-only original path is unreadable: %v", err)
	}
}

func TestAssistantEmptyStartSurvivesNodeRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLI_FAKE_DIR", dir)
	n := batch3StartClaudeNode(t, nil, batch3ClaudeScript(batch3ClaudeFakeCLI), nil)
	n.configure()

	cwd := startAssistantDir()
	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"cwd": cwd, "launcher": "claude", "text": "",
		"permission_mode": "default", "model_fingerprint": "fp",
	})).SessionID
	previous := awaitRecord(n, id, func(r recordtest.Row) bool { return r.AwaitingFirstMessage })
	wire, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	var stored db.NodeSession
	if err := json.Unmarshal(wire, &stored); err != nil {
		t.Fatal(err)
	}
	wire, err = json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	var restored recordtest.Row
	if err := json.Unmarshal(wire, &restored); err != nil {
		t.Fatal(err)
	}
	n.restart(func(saved map[string]any) {
		saved[id] = restored
	})
	n.configure()

	if n.node.TranscriptPath(id) != "" {
		t.Fatalf("expected no transcript path yet, got %q", n.node.TranscriptPath(id))
	}
	if watch := n.ask("terminal.watch", id, nil); watch.result != "" || !strings.Contains(watch.message, "has no terminal") {
		t.Fatalf("empty session was not recognized as a headless assistant after restart: %+v", watch)
	}
	const message = "First message after node restart"
	if rep := n.call("session.send", map[string]any{"session_id": id, "text": message}); rep.result == "" {
		t.Fatalf("session.send after restart: %+v", rep)
	}
	n.until("restarted first message idle", func() bool { return batch3TurnIdle(n, id) })
	rawStdin, _ := os.ReadFile(filepath.Join(dir, "stdin.jsonl"))
	inputs := batch3UserInputs(t, string(rawStdin))
	if len(inputs) != 1 || len(inputs[0].Message.Content) == 0 || inputs[0].Message.Content[len(inputs[0].Message.Content)-1].Text != message {
		t.Fatalf("restart did not preserve exactly one first message: %+v", inputs)
	}
}

func TestAssistantEmptyCodexStartWaitsForFirstMessage(t *testing.T) {
	const launcher = "cx_empty_start"
	n := startNode(t, nil)
	var snapshots atomic.Int32
	n.mu.Lock()
	n.answers = func(method string, _ json.RawMessage) (any, bool) {
		if method == "assistant.context" {
			snapshots.Add(1)
			return map[string]any{"text": "snapshot"}, true
		}
		return nil, false
	}
	n.mu.Unlock()
	n.configure()
	c := n.installCodex()
	c.finds("turn/start", map[string]any{"turn": map[string]any{"id": "first-turn", "status": "inProgress"}})
	n.shellOffers(launcher + "() { command codex \"$@\"; }\n")
	cwd := startAssistantDir()

	if rep := n.call("assistant.warm", map[string]any{"cwd": cwd, "launcher": launcher}); rep.result == "" {
		t.Fatalf("assistant.warm: %+v", rep)
	}
	n.until("warm Codex spare ready", func() bool { return n.node.Assistants().Spare() != nil })
	// Count snapshots only from the empty start onward, matching the warm-spare baseline.
	snapshots.Store(0)

	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{"cwd": cwd, "launcher": launcher})).SessionID
	if id != codexThread {
		t.Fatalf("start id = %q, want %q", id, codexThread)
	}
	if turns := c.got("turn/start"); len(turns) != 0 {
		t.Fatalf("empty creation started %d Codex turns: %s", len(turns), turns[0])
	}
	if snapshots.Load() != 0 {
		t.Fatal("empty creation read a snapshot")
	}
	if st := awaitRecord(n, id, func(r recordtest.Row) bool { return r.AwaitingFirstMessage }); !st.AwaitingFirstMessage {
		t.Fatal("empty Codex creation lost its pending first message")
	}
	const message = "The first real message"
	if rep := n.call("assistant.send", map[string]any{
		"session_id": id, "cwd": cwd, "launcher": launcher, "text": message,
	}); rep.result == "" {
		t.Fatalf("first message: %+v", rep)
	}
	turns := c.got("turn/start")
	if len(turns) != 1 || len(c.got("turn/steer")) != 0 || snapshots.Load() != 1 {
		t.Fatalf("the first real message did not start exactly one turn (turns=%d steers=%d snapshots=%d)", len(turns), len(c.got("turn/steer")), snapshots.Load())
	}
	var turn struct {
		Input []struct{ Text string } `json:"input"`
	}
	if err := json.Unmarshal([]byte(turns[0]), &turn); err != nil {
		t.Fatal(err)
	}
	if len(turn.Input) != 2 || !strings.Contains(turn.Input[0].Text, "<persona-context>") || turn.Input[1].Text != message {
		t.Fatalf("first Codex turn lost context or words: %+v", turn.Input)
	}
	awaitRecord(n, id, func(r recordtest.Row) bool { return !r.AwaitingFirstMessage })
}

func TestAssistantEmptyRuntimeStartWaitsForFirstMessage(t *testing.T) {
	const (
		id        = "session-empty-start"
		marker    = "<!-- Generated by Persona from the complete assistant instructions. -->\n"
		remainder = "The generic runtime must retain this split instruction section.\n"
	)
	for _, restart := range []bool{false, true} {
		name := "same node"
		if restart {
			name = "after node restart"
		}
		t.Run(name, func(t *testing.T) {
			n, rp := assistantRuntime(t, "dsh", "dsh", nil, nil)
			n.mu.Lock()
			n.answers = func(method string, _ json.RawMessage) (any, bool) {
				if method == "assistant.context" {
					return map[string]any{"text": "snapshot"}, true
				}
				return nil, false
			}
			n.mu.Unlock()
			cwd := runtimeHomeDir()
			for runtimeDir, header := range map[string]string{".claude": "", ".agents": nodeassistant.AntigravityInstructionHeader} {
				rules := filepath.Join(cwd, runtimeDir, "rules")
				if err := os.MkdirAll(rules, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(rules, "persona-assistant-000002.md"), []byte(header+marker+remainder), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
				if method == "session.start" {
					return map[string]any{"session": proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusIdle}}, nil
				}
				return map[string]any{"ok": true}, nil
			})
			if rep := n.call("assistant.send", map[string]any{"launcher": "dsh", "cwd": cwd, "text": " \t\n"}); rep.result == "" {
				t.Fatalf("empty start: %+v", rep)
			}
			if len(rp.conn.asked("session.start")) != 1 || len(rp.conn.asked("session.send")) != 0 {
				t.Fatal("empty runtime creation sent a model message")
			}
			previous := awaitRecord(n, id, func(r recordtest.Row) bool { return r.AwaitingFirstMessage })
			if restart {
				wire, err := json.Marshal(previous)
				if err != nil {
					t.Fatal(err)
				}
				var stored db.NodeSession
				if err := json.Unmarshal(wire, &stored); err != nil {
					t.Fatal(err)
				}
				wire, err = json.Marshal(stored)
				if err != nil {
					t.Fatal(err)
				}
				var restored recordtest.Row
				if err := json.Unmarshal(wire, &restored); err != nil {
					t.Fatal(err)
				}
				n.restart(func(saved map[string]any) {
					saved[id] = restored
				})
				n.configure()
				rp = &runtimePlugin{}
				rp.conn = n.connect(plugin{
					id: "dsh", agent: "dsh",
					caps: map[string]bool{"start": true, "send": true, "interrupt": true, "assistant": true},
					answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
						if fn := rp.currentAnswer(); fn != nil {
							return fn(method, params)
						}
						return map[string]any{"ok": true}, nil
					},
				})
			}
			var refuse atomic.Bool
			refuse.Store(true)
			rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
				if method == "session.send" && refuse.Swap(false) {
					return nil, errors.New("fixture refused input")
				}
				return map[string]any{"ok": true}, nil
			})
			message := map[string]any{"session_id": id, "launcher": "dsh", "text": "The first runtime message"}
			if rep := n.call("assistant.send", message); rep.result != "" {
				t.Fatalf("the runtime's refusal was ignored: %+v", rep)
			}
			if st, ok := savedRecord(n, id); ok && !st.AwaitingFirstMessage {
				t.Fatal("a refused first message consumed the runtime instructions")
			}
			if rep := n.call("assistant.send", message); rep.result == "" {
				t.Fatalf("retry send: %+v", rep)
			}
			sends := rp.conn.asked("session.send")
			if len(sends) != 2 {
				t.Fatalf("first runtime message: %d send attempts", len(sends))
			}
			var sent struct{ Text, Context string }
			if err := json.Unmarshal([]byte(sends[1]), &sent); err != nil {
				t.Fatal(err)
			}
			if sent.Text != message["text"] || !strings.Contains(sent.Context, "MEMORY.md") || !strings.Contains(sent.Context, "<persona-context>") ||
				!strings.Contains(sent.Context, remainder) {
				t.Fatalf("first runtime message lost instructions or words: %+v", sent)
			}
			awaitRecord(n, id, func(r recordtest.Row) bool { return !r.AwaitingFirstMessage })
			message["text"] = "The next message"
			if rep := n.call("assistant.send", message); rep.result == "" {
				t.Fatalf("next message: %+v", rep)
			}
			sends = rp.conn.asked("session.send")
			if len(sends) != 3 {
				t.Fatalf("runtime send count = %d, want 3", len(sends))
			}
			var next struct{ Context string }
			if err := json.Unmarshal([]byte(sends[2]), &next); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(sends[2], "MEMORY.md") || !strings.Contains(next.Context, remainder) {
				t.Fatal("runtime initialization instructions were repeated, or a later turn lost split instructions")
			}
		})
	}
}

func TestAssistantSessionsPublishesEffortBeforeTranscriptExists(t *testing.T) {
	n := batch3StartClaudeNode(t, nil, startClaudeScript, nil)
	n.configure()

	cwd := startAssistantDir()
	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"cwd": cwd, "launcher": "claude", "text": "",
		"permission_mode": proto.ModeBypass, "effort": "xhigh",
		"model": "claude-opus-5-5[1m]", "model_fingerprint": "fp-xhigh",
	})).SessionID

	if path := n.node.TranscriptPath(id); path != "" {
		t.Fatalf("expected no transcript file before first user turn, got %q", path)
	}
	got, found := listRows(n)[id]
	if !found {
		t.Fatalf("session %s missing from sessions.list", id)
	}
	if got.Status != proto.StatusIdle {
		t.Fatalf("sessions.list before transcript: status=%q, want %q", got.Status, proto.StatusIdle)
	}
	if got.Effort != "xhigh" {
		t.Fatalf("sessions.list before transcript: effort=%q, want xhigh", got.Effort)
	}
	if got.PermissionMode != proto.ModeBypass {
		t.Fatalf("sessions.list before transcript: permission_mode=%q, want %q", got.PermissionMode, proto.ModeBypass)
	}

	// Once the transcript exists, sessions.list still combines transcript metadata with currentModes.
	batch3WriteAssistantTranscript(t, os.Getenv("HOME"), id,
		`{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`)
	got, found = listRows(n)[id]
	if !found {
		t.Fatalf("session %s missing after transcript creation", id)
	}
	if got.Effort != "xhigh" || got.PermissionMode != proto.ModeBypass {
		t.Fatalf("sessions.list with transcript: effort=%q mode=%q, want xhigh / %s", got.Effort, got.PermissionMode, proto.ModeBypass)
	}
}

func TestAssistantSendFailsWhenTheLauncherDoesNotStart(t *testing.T) {
	n := batch3StartClaudeNode(t, nil, "#!/bin/sh\ncase \" $* \" in *\" --version \"*) echo '2.1.353 (Claude Code)'; exit 0 ;; *\" auth status \"*) echo '{\"loggedIn\":true}'; exit 0 ;; esac\nprintf '\\033[31mERROR\\033[0m: gitstatus failed\\n\\n' >&2\necho 'personad launch opus: no persona node: dial unix node.sock: connect: connection refused' >&2\nexit 1\n", nil)
	n.configure()

	rep := n.call("assistant.send", map[string]any{"cwd": startAssistantDir(), "launcher": "claude", "text": "hello"})
	if rep.result != "" {
		t.Fatalf("a launcher that did not start answered ok: %+v", rep)
	}
	if !strings.Contains(rep.message, "没有启动起来") || !strings.Contains(rep.message, "no persona node") || strings.Contains(rep.message, "\x1b") {
		t.Fatalf("error: %q", rep.message)
	}
	if left := n.node.Assistants().Count(); left != 0 {
		t.Fatalf("the dead process is still kept: %d", left)
	}
}

func TestAssistantSendReturnsOnceTheProcessStarted(t *testing.T) {
	n := batch3StartClaudeNode(t, nil, batch3ClaudeScript(testkit.ClaudeCLIAuthStatus+`echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
  esac
done
sleep 30
`), nil)
	n.configure()

	start := time.Now()
	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"cwd": startAssistantDir(), "launcher": "claude", "text": "hello",
	})).SessionID
	if time.Since(start) >= nodeassistant.StartWait {
		t.Fatalf("waited the whole start wait (%v) for a process that started", time.Since(start))
	}
	n.ask("session.close", id, nil)
}

func TestAssistantFreshStartPinsNamedModelOverLocalSettings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model string
	}{
		{"named tier", "opus"},
		{"concrete model id", "claude-opus-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range append([]string{"CLAUDE_CONFIG_DIR"}, nodeassistant.ClaudeModelVars()...) {
				t.Setenv(k, "")
			}
			managed, managedDirs := secgate.ClaudeManagedSettings, secgate.ClaudeManagedSettingsDirs
			secgate.ClaudeManagedSettings, secgate.ClaudeManagedSettingsDirs = nil, nil
			t.Cleanup(func() { secgate.ClaudeManagedSettings, secgate.ClaudeManagedSettingsDirs = managed, managedDirs })

			n := batch3StartClaudeNode(t, nil, startClaudeScript, func(data string) {
				// Seed the local Claude settings profile inside the isolated HOME so omitting --model would fall back to Fable.
				profile := filepath.Join(filepath.Dir(data), ".claude")
				if err := os.MkdirAll(profile, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"model":"fable"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			})
			n.configure()

			images := []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgo="}}
			id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
				"cwd": startAssistantDir(), "launcher": "claude",
				"text": "describe this image", "images": images,
				"model": tc.model, "model_fingerprint": "fp-pinned", "is_main": true,
			})).SessionID
			defer n.ask("session.close", id, nil)

			entries := starts(id)
			if len(entries) != 1 || startFlagValue(entries[0], "--model") != tc.model {
				t.Fatalf("spawned args missing --model %q: %v", tc.model, entries)
			}
			st := awaitRecord(n, id, func(r recordtest.Row) bool { return r.Model == tc.model })
			if st.Model != tc.model {
				t.Fatalf("persisted state model = %q, want %q", st.Model, tc.model)
			}
		})
	}
}

func TestTerminalWatchStillRejectsHeadlessAssistant(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	n.restart(func(saved map[string]any) {
		saved["headless"] = recordtest.Row{Cwd: startAssistantDir()}
	})
	n.configure()
	if rep := n.call("terminal.watch", map[string]any{"session_id": "headless"}); rep.result != "" || !strings.Contains(rep.message, "has no terminal") {
		t.Fatalf("watch headless assistant: %+v", rep)
	}
}

func TestAssistantSendLogsWhyItStartsTheProcess(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n := batch3StartClaudeNode(t, nil, startClaudeScript, nil)
	n.configure()

	prepRep := n.call("assistant.prepare", map[string]any{
		"dir": ".persona/assistant", "claude_md": "# Example", "categories": []string{},
	})
	if prepRep.result == "" {
		t.Fatalf("assistant.prepare: %+v", prepRep)
	}
	var prepared struct {
		Cwd string `json:"cwd"`
	}
	if err := json.Unmarshal([]byte(prepRep.result), &prepared); err != nil {
		t.Fatal(err)
	}

	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"cwd": prepared.Cwd, "launcher": "claude", "text": "turn 1", "model_fingerprint": "fp",
	})).SessionID
	n.until("turn 1 idle", func() bool { return batch3TurnIdle(n, id) })
	if strings.Contains(n.logs.String(), "starts its process") {
		t.Fatalf("a new conversation's first start was logged as a restart:\n%s", n.logs.String())
	}
	for _, phase := range []string{"agent_resolved", "profile_selected", "files_selected", "auth_checked", "preflight_done"} {
		if !strings.Contains(n.logs.String(), "phase="+phase+" ") {
			t.Errorf("a new conversation's send did not mark %s", phase)
		}
	}

	shortID := id
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}

	startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"session_id": id, "cwd": prepared.Cwd, "launcher": "claude", "text": "turn 2",
		"model_fingerprint": "fp", "categories": []string{"finance"},
	}))
	n.until("turn 2 idle", func() bool { return batch3TurnIdle(n, id) })
	if want := "assistant " + shortID + ": starts its process (categories)"; !strings.Contains(n.logs.String(), want) {
		t.Fatalf("stricter categories: want %q in the log:\n%s", want, n.logs.String())
	}

	n.ask("session.close", id, nil)
	n.until("closed process removed", func() bool { return n.node.Assistants().Session(id) == nil })

	startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"session_id": id, "cwd": prepared.Cwd, "launcher": "claude", "text": "turn 3", "model_fingerprint": "fp",
	}))
	n.until("turn 3 idle", func() bool { return batch3TurnIdle(n, id) })
	if want := "assistant " + shortID + ": starts its process (none running)"; !strings.Contains(n.logs.String(), want) {
		t.Fatalf("no live process: want %q in the log:\n%s", want, n.logs.String())
	}

	before := strings.Count(n.logs.String(), "starts its process")
	startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"session_id": id, "cwd": prepared.Cwd, "launcher": "claude", "text": "turn 4", "model_fingerprint": "fp",
	}))
	n.until("turn 4 idle", func() bool { return batch3TurnIdle(n, id) })
	if after := strings.Count(n.logs.String(), "starts its process"); after != before {
		t.Fatal("a send into the live process was logged as a start")
	}
}

func TestAssistantSendResumesAClaudeConversationOnClaude(t *testing.T) {
	const claudeConversation = "5d0c1a52-3f0e-4b8a-9a51-6f2b7c9e0d14"
	cwd := t.TempDir()
	argv := filepath.Join(t.TempDir(), "argv")
	n := batch3StartClaudeNode(t, map[string]any{
		claudeConversation: recordtest.Row{Launcher: "claude", Cwd: cwd, OriginKnown: true},
	}, batch3ClaudeScript(testkit.ClaudeCLIAuthStatus+"printf '%s\\n' \"$@\" > "+argv+"\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile IFS= read -r line; do case \"$line\" in *'\"type\":\"control_request\"'*) id=$(printf '%s' \"$line\" | sed -n 's/.*\"request_id\":\"\\([^\"]*\\)\".*/\\1/p'); echo \"{\\\"type\\\":\\\"control_response\\\",\\\"response\\\":{\\\"subtype\\\":\\\"success\\\",\\\"request_id\\\":\\\"$id\\\"}}\" ;; esac; done\nsleep 30\n"), func(string) {
		resumeTranscript(t, claudeConversation)
	})
	n.configure()
	n.installCodex()
	n.shellOffers("cx_kind() { command codex \"$@\"; }\n")

	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"session_id": claudeConversation, "launcher": "cx_kind", "text": "hello",
		"model": "gpt-model", "model_fingerprint": "codex-binding", "origin_known": true,
	})).SessionID
	defer n.ask("session.close", id, nil)

	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	args := string(raw)
	if !strings.Contains(args, "--resume\n"+claudeConversation+"\n") {
		t.Fatalf("not resumed by claude: %q", args)
	}
	if strings.Contains(args, "gpt-model") {
		t.Fatalf("started with the other launcher's model: %q", args)
	}
	st := awaitRecord(n, claudeConversation, func(r recordtest.Row) bool { return r.Launcher == "claude" })
	if st.Launcher != "claude" {
		t.Fatalf("its launcher is now %q", st.Launcher)
	}
}

func TestAssistantPublicSendSurvivesLauncherKindNormalization(t *testing.T) {
	const claudeConversation = "5d0c1a52-3f0e-4b8a-9a51-6f2b7c9e0d14"
	cwd := t.TempDir()
	n := batch3StartClaudeNode(t, map[string]any{
		claudeConversation: recordtest.Row{Launcher: "claude", Cwd: cwd, OriginKnown: true},
	}, startClaudeScript, func(string) {
		resumeTranscript(t, claudeConversation)
	})
	var calls atomic.Int32
	n.mu.Lock()
	n.answers = func(method string, _ json.RawMessage) (any, bool) {
		if method == "assistant.context" {
			calls.Add(1)
			return map[string]any{"text": "snapshot"}, true
		}
		return nil, false
	}
	n.mu.Unlock()
	n.configure()
	n.installCodex()
	n.shellOffers("cx_kind() { command codex \"$@\"; }\n")

	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{
		"session_id": claudeConversation, "launcher": "cx_kind", "text": "public mention",
		"public": true, "origin_known": true,
	})).SessionID
	defer n.ask("session.close", id, nil)

	if calls.Load() != 0 {
		t.Fatalf("launcher-kind normalization requested %d owner snapshots for a public turn", calls.Load())
	}
}

func TestAssistantSendNeverResumesACodexThreadOnClaude(t *testing.T) {
	cwd := t.TempDir()
	ran := filepath.Join(t.TempDir(), "ran")
	n := batch3StartClaudeNode(t, map[string]any{
		codexThread: recordtest.Row{Launcher: "claude", Cwd: cwd, OriginKnown: true},
	}, "#!/bin/sh\ncase \" $* \" in *\" --version \"*) echo '2.1.353 (Claude Code)'; exit 0 ;; *\" auth status \"*) echo '{\"loggedIn\":true}'; exit 0 ;; esac\ntouch "+ran+"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n", nil)
	n.configure()
	// Write Codex rollout inside the isolated HOME only after startNode returned.
	writeRollout(t, n.codexHome, codexThread, cwd)

	// There is no codex on this PATH: the start fails, but as Codex's (after assistantResumeLauncher routes it to codex).
	rep := n.call("assistant.send", map[string]any{
		"session_id": codexThread, "launcher": "claude", "text": "hello", "origin_known": true,
	})
	if rep.result != "" {
		n.ask("session.close", codexThread, nil)
		t.Fatalf("expected Codex start failure without codex on PATH, got ok: %+v", rep)
	}
	if strings.Contains(strings.ToLower(rep.message), "origin") {
		t.Fatalf("rejected at origin gate before resume launcher check: %+v", rep)
	}
	if !strings.Contains(n.logs.String(), "resumes on codex") {
		t.Fatalf("expected assistantResumeLauncher to route thread to codex; err=%q logs:\n%s", rep.message, n.logs.String())
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a Codex thread was resumed by claude")
	}
}
