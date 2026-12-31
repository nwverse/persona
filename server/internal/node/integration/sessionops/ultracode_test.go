package sessionops_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	ultraOn        = "/effort ultracode on"
	ultraOff       = "/effort ultracode off"
	ultraWorkflows = "Ultracode needs dynamic workflows enabled (see /config). Valid options are: on, off"
)

// ultraClaude makes h's Claude take what is typed into its box: the ultracode commands show verdict ("": the CLI's own
// for the value asked for), and any other text becomes a message in session id's transcript.
func ultraClaude(t *testing.T, h *terminal, id, cwd, verdict string) {
	t.Helper()
	empty, ansi := claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"), claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi")
	h.setBeforeAnswer(func(method string, params json.RawMessage) {
		if method == "pane.send_input" {
			h.configureClaude(id, proto.StatusIdle, cwd)
		}
		if method != "agent.prompt" {
			return
		}
		var asked struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(params, &asked); err != nil {
			t.Error(err)
		}
		shown := verdict
		switch {
		case asked.Text != ultraOn && asked.Text != ultraOff:
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, id, claudeUserLine(cwd, asked.Text)); err != nil {
				t.Error(err)
			}
			return
		case shown != "":
		case asked.Text == ultraOn:
			shown = "Ultracode on (this session only): dynamic workflows on every task. Effort stays high."
		default:
			shown = "Ultracode off. Effort stays high."
		}
		h.setScreen(empty+"\n❯ "+asked.Text+"\n  ⎿ "+shown+"\n", ansi)
	})
}

// typedTexts is the text of each prompt typed into the pane.
func typedTexts(t *testing.T, h *terminal) []string {
	t.Helper()
	var texts []string
	for _, params := range h.typedMethods("agent.prompt") {
		var asked struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(params), &asked); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, asked.Text)
	}
	return texts
}

func wantTyped(t *testing.T, h *terminal, want ...string) {
	t.Helper()
	got := typedTexts(t, h)
	ok := len(got) == len(want)
	for i := range got {
		ok = ok && strings.Contains(got[i], want[i])
	}
	if !ok {
		t.Fatalf("typed %q, want %q", got, want)
	}
}

func ultracode(n *testNode, on bool) reply {
	return n.ask("session.ultracode", claudeID, map[string]any{"ultracode": on})
}

func ultraMessage(text string) map[string]any {
	more := message("m-" + strings.ReplaceAll(text, " ", "-"))
	more["text"] = text
	return more
}

// The switch is typed, its verdict read back, and the session's effort and permission mode stay what they were.
func TestUltracodeLeavesEffortAndModeAlone(t *testing.T) {
	n, h, cwd := claudeTerminalWithState(t, proto.StatusIdle, map[string]any{claudeID: map[string]any{
		"launcher": "claude", "cwd": "/w", "started_at": time.Now().Add(-time.Hour), "effort": "low", "permission_mode": "plan"}})
	ultraClaude(t, h, claudeID, cwd, "")
	var before proto.Session
	n.untilRow("the session", claudeID, func(row proto.Session) bool { before = row; return row.PaneID == pane })
	for _, on := range []bool{true, false} {
		if got := ultracode(n, on); got.code != "" || got.message != "" {
			t.Fatalf("session.ultracode %v: %+v", on, got)
		}
		n.untilRow("the switch read back", claudeID, func(row proto.Session) bool {
			return row.Ultracode != nil && *row.Ultracode == on && !row.UltracodePending &&
				row.Effort == before.Effort && row.PermissionMode == before.PermissionMode
		})
	}
	wantTyped(t, h, ultraOn, ultraOff)
}

// A queued switch holds back only its command (#5510): at work, a message joins Claude's own queue; at rest, the switch
// goes in before the next message.
func TestUltracodeQueuesUntilBeforeTheNextMessage(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusWorking)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeProgressLines(cwd)...)
	ultraClaude(t, h, claudeID, cwd, "")
	if got := ultracode(n, true); got.code != "" || got.message != "" {
		t.Fatalf("queue: %+v", got)
	}
	n.untilRow("the queued switch", claudeID, func(row proto.Session) bool { return row.UltracodePending && row.Ultracode == nil })
	if got := n.ask(send, claudeID, ultraMessage("while it works")); got.code != "" || got.message != "" {
		t.Fatalf("a message was held back by the queued switch: %+v", got)
	}
	wantTyped(t, h, "while it works")
	n.untilRow("the switch still queued", claudeID, func(row proto.Session) bool { return row.UltracodePending })
	appendClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID,
		`{"type":"system","subtype":"turn_duration","timestamp":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","durationMs":1000}`)
	h.configureClaude(claudeID, proto.StatusDone, cwd)
	n.untilRow("the turn over", claudeID, func(row proto.Session) bool {
		return row.Status == proto.StatusDone || row.Status == proto.StatusIdle
	})
	if got := n.ask(send, claudeID, ultraMessage("next task")); got.code != "" || got.message != "" {
		t.Fatalf("send: %+v", got)
	}
	wantTyped(t, h, "while it works", ultraOn, "next task")
}

// The switch's refusal does not stop the message behind it, and the row says why the switch is not on.
func TestUltracodeRefusalNeverStopsTheMessage(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusBlocked)
	if got := ultracode(n, true); got.code != "" || got.message != "" {
		t.Fatalf("queue: %+v", got)
	}
	ultraClaude(t, h, claudeID, cwd, ultraWorkflows)
	h.configureClaude(claudeID, proto.StatusDone, cwd)
	n.must("sessions.list", map[string]any{})
	if got := n.ask(send, claudeID, ultraMessage("next task")); got.code != "" || got.message != "" {
		t.Fatalf("the switch's refusal stopped the message: %+v", got)
	}
	wantTyped(t, h, ultraOn, "next task")
	n.untilRow("why it is off", claudeID, func(row proto.Session) bool {
		return !row.UltracodePending && strings.Contains(row.UltracodeNote, "工作流")
	})
}

// A draft at the computer refuses the message and keeps the queued switch, with a note that quotes nothing of it.
func TestUltracodeQueuedDraftIsPreserved(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-typed-162.txt"), claudeScreenFixture(t, "claude-2.1.312-typed-162.ansi"))
	if got := ultracode(n, true); got.code != "" || got.message != "" {
		t.Fatalf("a queued request was answered as failed: %+v", got)
	}
	if got := n.ask(send, claudeID, ultraMessage("next task")); got.code != "input_draft" {
		t.Fatalf("draft was overwritten: %+v", got)
	}
	if got := h.got(); len(got) != 0 {
		t.Fatalf("typed into the draft: %v", got)
	}
	n.untilRow("the switch still queued", claudeID, func(row proto.Session) bool {
		return row.UltracodePending && row.UltracodeNote != "" && !strings.Contains(row.UltracodeNote, "flaky")
	})
}

// The version that counts is the session's own CLI's, as its transcript says it.
func TestUltracodeVersionUsesSessionInsteadOfDefault(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID,
		`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","version":"2.1.283","message":{"model":"opus","content":[{"type":"text","text":"Done"}]}}`)
	if got := ultracode(n, true); got.code != "ultracode_unsupported" || !strings.Contains(got.message, "升级") {
		t.Fatalf("old CLI: %+v", got)
	}
	wantTyped(t, h)
	n.untilRow("the upgrade note", claudeID, func(row proto.Session) bool { return strings.Contains(row.UltracodeNote, "升级") })
}

// A command that is not known to have gone in may still sit in the input box. A screen that cannot be read then says
// nothing of the box: the message is not typed after the command.
func TestUltracodeUncertainCommandAndAnUnreadScreenHoldTheMessage(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusBlocked)
	if got := ultracode(n, true); got.code != "" || got.message != "" {
		t.Fatalf("queue: %+v", got)
	}
	h.setError("agent.prompt", "timeout", "no answer from the terminal")
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			h.setError("pane.read", "server_error", "herdr is restarting")
		}
	})
	h.configureClaude(claudeID, proto.StatusDone, cwd)
	n.must("sessions.list", map[string]any{})
	if got := n.ask(send, claudeID, ultraMessage("next task")); got.code != "not_delivered" {
		t.Fatalf("send: %+v", got)
	}
	wantTyped(t, h, ultraOn)
}

// A start that asks for ultracode turns it on before the first prompt. One that does not get it is still a start: the
// first prompt goes in, and the note says why. false asks for nothing.
func TestStartUltracodeBeforeFirstPrompt(t *testing.T) {
	for i, tc := range []struct {
		name, verdict, note string
		on                  bool
	}{
		{"on", "", "", true},
		{"workflows", ultraWorkflows, "工作流", true},
		{"model", "Ultracode isn't available on claude-sonnet-4-5. Valid options are: on, off", "不支持", true},
		{"no verdict", "Working…", "未能确认", true},
		{"off", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "c9999999-9999-4999-5999-99999999999" + string(rune('0'+i))
			n, h, cwd := ultraStartNode(t)
			ultraClaude(t, h, id, cwd, tc.verdict)
			got := n.call("session.start", map[string]any{"launcher": "claude", "cwd": cwd, "session_id": id,
				"prompt": "fix the build", "ultracode": tc.on, "effort": "low"})
			if got.code != "" || got.result == "" {
				t.Fatalf("the start failed for ultracode: %+v", got)
			}
			want := []string{ultraOn, "fix the build"}
			if !tc.on {
				want = want[1:]
			}
			n.until("the first prompt", func() bool { return len(typedTexts(t, h)) >= len(want) })
			wantTyped(t, h, want...)
			if strings.Contains(h.startScript(), "--effort ultracode") {
				t.Fatal(h.startScript())
			}
			n.untilRow("the switch", id, func(row proto.Session) bool {
				on := row.Ultracode != nil && *row.Ultracode
				return on == (tc.on && tc.note == "") && !row.UltracodePending && strings.Contains(row.UltracodeNote, tc.note)
			})
		})
	}
}

// ultraStartNode is a node with a terminal and an empty directory to start a Claude in.
func ultraStartNode(t *testing.T) (*testNode, *terminal, string) {
	t.Helper()
	n := startNode(t, nil)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	h := n.listenTerminal()
	cwd := os.Getenv("HOME") + "/ultra-proj"
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"), claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	n.configure()
	return n, h, cwd
}

// A message sent while a start in the background still turns ultracode on goes in after the first one, whether the
// switch was made or refused.
func TestStartAsyncUltracodeLetsAnEarlyMessageIn(t *testing.T) {
	for name, verdict := range map[string]string{"made": "", "refused": ultraWorkflows} {
		t.Run(name, func(t *testing.T) {
			const id = "c9999999-9999-4999-5999-999999999990"
			n, h, cwd := ultraStartNode(t)
			ultraClaude(t, h, id, cwd, verdict)
			got := n.call("session.start", map[string]any{"launcher": "claude", "cwd": cwd, "session_id": id,
				"prompt": "first task", "ultracode": true, "async": true})
			if got.code != "" || !strings.Contains(got.result, `"starting":true`) {
				t.Fatalf("async start: %+v", got)
			}
			if got := n.ask(send, id, ultraMessage("second task")); got.code != "" || got.message != "" {
				t.Fatalf("a message to a started session was refused: %+v", got)
			}
			wantTyped(t, h, ultraOn, "first task", "second task")
		})
	}
}

// The first prompt is not typed after a command that may still sit in the box (a draft shows, or the box cannot be
// read); the session needs the user, with why.
func TestStartUltracodeCommandLeftInTheBoxHoldsTheFirstPrompt(t *testing.T) {
	for _, unread := range []bool{false, true} {
		t.Run(map[bool]string{false: "a draft", true: "no screen"}[unread], func(t *testing.T) {
			const id = "c9999999-9999-4999-5999-999999999990"
			n, h, cwd := ultraStartNode(t)
			typed, ansi := claudeScreenFixture(t, "claude-2.1.312-typed-162.txt"), claudeScreenFixture(t, "claude-2.1.312-typed-162.ansi")
			h.setError("agent.prompt", "timeout", "no answer from the terminal")
			h.setBeforeAnswer(func(method string, _ json.RawMessage) {
				switch method {
				case "pane.send_input":
					h.configureClaude(id, proto.StatusIdle, cwd)
				case "agent.prompt":
					h.setScreen(typed, ansi) // something left in the box
					if unread {
						h.setError("pane.read", "server_error", "herdr is restarting")
					}
				}
			})
			got := n.call("session.start", map[string]any{"launcher": "claude", "cwd": cwd, "session_id": id,
				"prompt": "fix the build", "ultracode": true})
			if got.code != "" || got.result == "" {
				t.Fatalf("the start failed: %+v", got)
			}
			n.untilRow("why the first message is not in", id, func(row proto.Session) bool {
				return row.Status == proto.StatusBlocked && strings.Contains(row.AttentionReason, "ultracode")
			})
			wantTyped(t, h, ultraOn)
		})
	}
}

// What the manager stored of a session's claude process is read in when its state loads, on the first try or a later
// one, and a dismissal is written over it with the rest as it was. Of a session the user started nothing is written.
func TestUltracodeObservationComesFromTheManagersState(t *testing.T) {
	defer hooks.OverrideReplayRetryAfterForTest(10 * time.Millisecond)()
	boundary := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "at once", true: "on a later try"}[late], func(t *testing.T) {
			var tries atomic.Int32
			n := startUltraState(t, map[string]any{claudeID: map[string]any{"launcher": "claude", "cwd": "/w", "started_at": boundary,
				"ultracode_process": map[string]any{"since": boundary, "value": false, "at": boundary, "lost_at": boundary}}},
				func(json.RawMessage) error {
					if late && tries.Add(1) == 1 {
						return errors.New("database is restarting")
					}
					return nil
				})
			n.untilRow("the stored notice", claudeID, func(row proto.Session) bool {
				return row.UltracodeLostAt != nil && row.UltracodeLostAt.Equal(boundary)
			})
			if got := n.ask("session.ultracode", claudeID, map[string]any{"dismiss_lost": true}); got.code != "" || got.message != "" {
				t.Fatalf("dismiss: %+v", got)
			}
			n.untilRow("the notice gone", claudeID, func(row proto.Session) bool { return row.UltracodeLostAt == nil })
			var last string
			n.until("the dismissal written", func() bool {
				for _, put := range n.events("state.put") {
					if strings.Contains(put, `"lost_dismissed":true`) {
						last = put
					}
				}
				return last != ""
			})
			if !strings.Contains(last, `"since":"2026-01-01T09:00:00Z"`) || strings.Contains(last, `"lost_at"`) || !strings.Contains(last, `"launcher":"claude"`) {
				t.Fatalf("written over the stored observation: %s", last)
			}
		})
	}
	t.Run("the user's own session", func(t *testing.T) {
		n, h, cwd := claudeTerminal(t, proto.StatusIdle)
		ultraClaude(t, h, claudeID, cwd, "")
		if got := ultracode(n, true); got.code != "" || got.message != "" {
			t.Fatalf("switch: %+v", got)
		}
		n.untilRow("the switch", claudeID, func(row proto.Session) bool {
			return row.Ultracode != nil && *row.Ultracode && !row.StartedByPersona
		})
		if puts := n.events("state.put"); len(puts) != 0 {
			t.Fatalf("written to the manager: %v", puts)
		}
	})
}

// When session.ultracode commits dismiss_lost before the toggle is refused by a dialog, it returns a partial
// unknown-delivery error (not delivered=none) so client_ops does not record the committed dismissal as failed.
func TestUltracodeDismissalWithARefusedToggleIsPartial(t *testing.T) {
	lost := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	n, h, _ := claudeTerminalWithState(t, proto.StatusIdle, map[string]any{claudeID: map[string]any{"launcher": "claude", "cwd": "/w",
		"started_at": lost, "ultracode_process": map[string]any{"since": lost, "lost_at": lost}}})
	h.setError("agent.prompt", "agent_blocked", "interactive input required")
	got := n.ask("session.ultracode", claudeID, map[string]any{"ultracode": true, "dismiss_lost": true})
	var data map[string]any
	if err := json.Unmarshal([]byte(got.data), &data); err != nil {
		t.Fatalf("%+v: %v", got, err)
	}
	if got.code != "dialog_open" || data["delivered"] != "unknown" || data["partial"] != true || data["retryable"] != false {
		t.Fatalf("dismiss+blocked = %+v, want dialog_open delivered=unknown partial=true retryable=false", got)
	}
	n.untilRow("the notice gone", claudeID, func(row proto.Session) bool { return row.PaneID == pane && row.UltracodeLostAt == nil })
}

// startUltraState is claudeTerminalWithState with a manager whose answers to state.load go through load first.
func startUltraState(t *testing.T, saved map[string]any, load func(json.RawMessage) error) *testNode {
	t.Helper()
	n := startNodeWithPrep(t, nil, saved, nil)
	n.hangUp()
	<-n.ended
	n.ended = make(chan struct{})
	n.mu.Lock()
	n.stateLoadErr = load
	n.mu.Unlock()
	n.run()
	h := n.listenTerminal()
	cwd := os.Getenv("HOME") + "/proj"
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"), claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.configureClaude(claudeID, proto.StatusIdle, cwd)
	n.configure()
	return n
}
