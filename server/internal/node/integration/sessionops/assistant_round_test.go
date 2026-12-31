package sessionops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The background supervisor's rounds (#7315, assistant/round.go). The transcripts below are reduced to what Claude Code
// 2.1.322 writes and nodeassistant.ParseRoundAnchor reads.

const roundConversation = "7c1e2d3f-4a5b-4c6d-8e7f-901a2b3c4d5e"

// roundLines builds a transcript's lines.
type roundLines struct {
	lines   []string
	version string
}

func (l *roundLines) add(v map[string]any) *roundLines {
	if _, set := v["version"]; !set && l.version != "" {
		v["version"] = l.version
	}
	raw, _ := json.Marshal(v)
	l.lines = append(l.lines, string(raw))
	return l
}

func roundParent(p string) any {
	if p == "" {
		return nil
	}
	return p
}

// user is a message someone wrote (text), hanging from parent.
func (l *roundLines) user(uuid, parent, text string) *roundLines {
	return l.add(map[string]any{"type": "user", "uuid": uuid, "parentUuid": roundParent(parent), "sessionId": roundConversation,
		"message": map[string]any{"role": "user", "content": text}})
}

// result is a tool's result going back to the model.
func (l *roundLines) result(uuid, parent string) *roundLines {
	return l.add(map[string]any{"type": "user", "uuid": uuid, "parentUuid": roundParent(parent), "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "ok"}}}})
}

// reply is an answer of the model's that stopped for stop ("end_turn", "tool_use").
func (l *roundLines) reply(uuid, parent, stop string) *roundLines {
	return l.add(map[string]any{"type": "assistant", "uuid": uuid, "parentUuid": roundParent(parent), "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": "好"}}, "stop_reason": stop}})
}

func (l *roundLines) turnEnd(uuid, parent string) *roundLines {
	return l.add(map[string]any{"type": "system", "subtype": "turn_duration", "uuid": uuid, "parentUuid": roundParent(parent)})
}

// roundStarted is a conversation's start turn (u0 → a0, the anchor) and n rounds hanging from a0.
func roundStarted(version string, rounds int) *roundLines {
	l := &roundLines{version: version}
	l.user("u0", "", "这是后台督办对话。回一句「好」就结束。").reply("a0", "u0", "end_turn").turnEnd("t0", "a0")
	for i := 1; i <= rounds; i++ {
		r := fmt.Sprintf("r%d", i)
		l.user(r, "a0", "📋 督办 "+r).reply(r+"a", r, "end_turn").turnEnd(r+"t", r+"a")
	}
	return l
}

func (l *roundLines) write(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(l.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The anchor is the end of the first turn on the chain Claude Code resumes, or none.

// roundRefusal is what Claude Code 2.1.322 prints on stdout for a --resume-session-at it cannot find, before it says so
// on stderr and exits 1: a result with no turn, and no init before it.
const roundRefusal = `{"type":"result","subtype":"error_during_execution","duration_ms":0,"is_error":true,"num_turns":0,"stop_reason":null,"session_id":"` + roundConversation + `","errors":["No message found with message.uuid of: x"]}`

// roundTestNode is a node with the conversation's transcript lines on disk and a fake claude that logs each start's
// arguments (one per line, "----" after each) to argv and each message it reads to input. failRound: it refuses a
// --resume-session-at as Claude Code does an anchor it cannot find (roundRefusal).
func roundTestNode(t *testing.T, lines *roundLines, failRound bool) (n *testNode, argv, input string) {
	t.Helper()
	n, argv, input, _ = roundTestHub(t, lines, failRound)
	return n, argv, input
}

type pushedRound struct {
	status string
	at     time.Time
}

type roundRows struct {
	mu   sync.Mutex
	seen []pushedRound
}

func (h *roundRows) rows(id string) []pushedRound {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.seen)
}

func roundBinary() string {
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	home := os.Getenv("HOME")
	return localpath.AgentProgram(exe, home, identity.DataDir(home))
}

func compactConversation(n *testNode) error {
	_, err := nodeCall(n.t, n, "assistant.compact", map[string]any{"session_id": roundConversation})
	return err
}

func interruptRound(n *testNode) error {
	_, err := nodeCall(n.t, n, "session.interrupt", map[string]any{"session_id": roundConversation})
	return err
}

func roundTestHub(t *testing.T, lines *roundLines, failRound bool) (n *testNode, argv, input string, hub *roundRows) {
	n, argv, input = claudeConversation(t, lines, failRound, recordtest.Row{Launcher: "claude", OriginKnown: true, IsMain: true, CompactProfile: compaction.Delivery()}, "")
	hub = &roundRows{}
	n.mu.Lock()
	n.heard = func(method, params string) {
		if method != "sessions.changed" {
			return
		}
		var list struct{ Sessions []proto.Session }
		if json.Unmarshal([]byte(params), &list) != nil {
			return
		}
		for _, row := range list.Sessions {
			if row.SessionID == roundConversation {
				hub.mu.Lock()
				hub.seen = append(hub.seen, pushedRound{row.Status, time.Now()})
				hub.mu.Unlock()
			}
		}
	}
	n.mu.Unlock()
	return
}

func claudeConversation(t *testing.T, lines *roundLines, failRound bool, state recordtest.Row, fork string) (n *testNode, argv, input string) {
	t.Helper()
	dir := t.TempDir()
	argv, input = filepath.Join(dir, "argv"), filepath.Join(dir, "input")
	refuse := ""
	if failRound {
		// Refuse the anchor at the startup probe, before init or any user input.
		// Exiting before the probe can race the runner socket write instead.
		refuse = `      case " $* $line" in *' --resume-session-at '*'"subtype":"mcp_status"'*)
        echo '` + roundRefusal + `'
        echo 'No message found with message.uuid of: x' >&2
        exit 1 ;;
      esac
`
	}
	saved := map[string]any{}
	n = startNodeWithPrep(t, nil, saved, func(data string) {
		home := filepath.Dir(data)
		if state.Cwd == "" {
			state.Cwd = identity.AssistantDir(home)
		}
		if err := os.MkdirAll(state.Cwd, 0700); err != nil {
			t.Fatal(err)
		}
		saved[roundConversation] = state
		lines.write(t, assistantProjectPath(home, roundConversation))
		t.Setenv("ZDOTDIR", home)
		for _, k := range nodeassistant.ClaudeModelVars() {
			t.Setenv(k, "")
		}
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{\"hasCompletedOnboarding\":true}"), 0600); err != nil {
			t.Fatal(err)
		}
		script := fakeClaudeStart + "printf '%s\\n' \"$@\" >> " + argv + "\necho ---- >> " + argv + "\n" +
			"sid='" + roundConversation + "'\n"
		if fork != "" {
			script += "case \" $* \" in *' --resume-session-at '*) sid='" + fork + "';; esac\n"
		}
		script += "first=1\nwhile IFS= read -r line; do\n" + `  case "$line" in
    *'"type":"control_request"'*)
` + refuse + `      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}"; continue ;;
  esac
` + "  printf '%s\\n' \"$line\" >> " + input + "\n  if [ $first = 1 ]; then echo '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"'\"$sid\"'\"}'; first=0; fi\ndone\nsleep 30\n"
		installStartClaude(t, script)
	})
	n.setOnRequest(func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {

		if method == "state.load" {
			return rewindState(n), true, nil
		}
		return map[string]string{"text": "- Example snapshot"}, method == "assistant.context", nil
	})
	n.configure()
	return
}

const assistantBuiltinTools = "Bash,Read,Write,Edit,Monitor,Skill,Agent,ListAgents,SendMessage,TaskStop,WebFetch,WebSearch,ToolSearch"

// roundStarts are the argument lists of each process the fake claude was started as.
func roundStarts(t *testing.T, argv string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, start := range strings.Split(strings.TrimSuffix(string(raw), "----\n"), "----\n") {
		out = append(out, strings.Split(strings.TrimSuffix(start, "\n"), "\n"))
	}
	return out
}

func hasArg(args []string, name string) bool {
	for _, a := range args {
		if a == name {
			return true
		}
	}
	return false
}

// roundInputs are the messages the fake claude read, in order.
func roundInputs(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// roundRead is roundInputs once the fake claude read n: a send returns once its message is written to the process, and the
// fake appends it to its file after that.
func roundRead(t *testing.T, path string, n int) []string {
	t.Helper()
	awaitCondition(t, "the messages to be read", func() bool { raw, _ := os.ReadFile(path); return strings.Count(string(raw), "\n") >= n })
	return roundInputs(t, path)
}

// sendRound is the manager's assistant.send of a round, and the node's answer.
func sendRound(t *testing.T, n *testNode, onceID string) map[string]any {
	t.Helper()
	params, _ := json.Marshal(map[string]any{"session_id": roundConversation, "text": "📋 督办：一个任务要你处理", "resume_only": true,
		"once_id": onceID, "supervise_round": true})
	out, err := callMap(n, "assistant.send", params)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// idleRound makes the conversation's process idle, as after its turn's result: it settles a moment later (stopSettled).
func idleRound(n *testNode) *nodeassistant.Process {
	p := n.node.Assistants().Session(roundConversation)
	if p != nil {
		p.ReleaseTurn()
	}
	return p
}

const fullSnapshot = "实时快照（这条消息发出时的" // i18n-ignore: the turn context's own words (prompts/assistant/turn_context.md)

// A round goes into a new process resumed at the end of the first turn, with the round's tools only and the whole
// snapshot (the earlier rounds that saw it are out of its context); the answer says so. The idle process before it
// stops; the one the round runs in is never compacted when idle, and the owner's next message, which needs every tool,
// replaces it with a plain resume (assistant_round_switch_test.go).
func TestAssistantSendSuperviseRoundResumesAtTheFirstTurn(t *testing.T) {
	n, argv, input := roundTestNode(t, roundStarted("2.1.322", 2), false)
	if _, err := callMap(n, "assistant.send", map[string]any{"session_id": roundConversation, "text": "the owner's message"}); err != nil {
		t.Fatal(err)
	}
	roundRead(t, input, 1) // before the round stops its process
	before := idleRound(n)
	out := sendRound(t, n, "once-1")
	if out["context"] != nodeassistant.W123RoundFresh || out["why"] != nil || out["session_id"] != roundConversation {
		t.Fatalf("answer %v", out)
	}
	if size, _ := out["transcript_bytes"].(float64); size <= 0 {
		t.Fatalf("no transcript size in %v", out)
	}
	if before.Alive() {
		t.Fatal("the idle process before the round still runs")
	}
	all := roundStarts(t, argv)
	if len(all) != 2 {
		t.Fatalf("%d starts", len(all))
	}
	plain, round := all[0], all[1]
	if argAfter(plain, "--resume") != roundConversation || hasArg(plain, "--resume-session-at") || argAfter(plain, "--tools") != nodekit.ClaudeShellBuiltins(runtime.GOOS, assistantBuiltinTools) || hasArg(plain, "--strict-mcp-config") {
		t.Fatalf("the owner's message started as %q", plain)
	}
	if argAfter(round, "--resume") != roundConversation || argAfter(round, "--resume-session-at") != "a0" || argAfter(round, "--tools") != nodekit.ClaudeShellBuiltins(runtime.GOOS, nodeassistant.W123RoundBuiltinTools) || !hasArg(round, "--strict-mcp-config") {
		t.Fatalf("the round started as %q", round)
	}
	var mcp struct {
		Servers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(argAfter(round, "--mcp-config")), &mcp); err != nil || len(mcp.Servers) == 0 {
		t.Fatalf("the round's MCP servers: %v %s", err, argAfter(round, "--mcp-config"))
	}
	for name, s := range mcp.Servers { // Persona's own, under its old name too for an old hub (compat), and no other
		if s.Command != roundBinary() || strings.Join(s.Args, " ") != "mcp" || s.Env["PERSONA_TOOL_SET"] != nodeassistant.W123RoundToolSet || s.Env["PERSONA_SESSION_ID"] != roundConversation {
			t.Fatalf("server %s: %+v", name, s)
		}
	}
	if msgs := roundRead(t, input, 2); len(msgs) != 2 || !strings.Contains(msgs[1], fullSnapshot) || !strings.Contains(msgs[1], "一个任务要你处理") {
		t.Fatalf("the round got %q", msgs)
	}
	p := idleRound(n)
	p.CompactedTo(nodeassistant.IdleCompactDefault * 2)
	compactable := p.IdleCompactable()
	if !p.StartedWith().Round || compactable {
		t.Fatalf("the round's process: round %v, compactable %v", p.StartedWith().Round, compactable)
	}
	// The owner writing to it: a plain resume of the latest round with every tool, not the round's process.
	if _, err := callMap(n, "assistant.send", map[string]any{"session_id": roundConversation, "text": "and this one?"}); err != nil {
		t.Fatal(err)
	}
	if all := roundStarts(t, argv); len(all) != 3 || argAfter(all[2], "--resume") != roundConversation || hasArg(all[2], "--resume-session-at") ||
		argAfter(all[2], "--tools") != nodekit.ClaudeShellBuiltins(runtime.GOOS, assistantBuiltinTools) || hasArg(all[2], "--strict-mcp-config") {
		t.Fatalf("the owner's message after the round: %q", all)
	}
	// The same message asked again under its once id: not sent again, and its answer says nothing of a round.
	if again := sendRound(t, n, "once-1"); again["context"] != nil {
		t.Fatalf("the repeated message's answer: %v", again)
	}
	if got := len(roundRead(t, input, 3)); got != 3 {
		t.Fatalf("%d messages read", got)
	}
}

// A process that is answering, or runs background tasks, takes the round as any message, with the context it has:
// stopping it would lose its work.
func TestAssistantSendSuperviseRoundWhileBusyKeepsContext(t *testing.T) {
	n, argv, input := roundTestNode(t, roundStarted("2.1.322", 1), false)
	if _, err := callMap(n, "assistant.send", map[string]any{"session_id": roundConversation, "text": "the owner's message"}); err != nil {
		t.Fatal(err)
	}
	out := sendRound(t, n, "once-busy") // the first message's turn has not ended: busy
	if out["context"] != nodeassistant.W123RoundKept || out["why"] != nodeassistant.W123RoundWhyBusy {
		t.Fatalf("busy: %v", out)
	}
	p := idleRound(n)
	feedAssistant(n, p, oneTaskLine)
	if out := sendRound(t, n, "once-tasks"); out["context"] != nodeassistant.W123RoundKept || out["why"] != nodeassistant.W123RoundWhyBusy {
		t.Fatalf("with a background task: %v", out)
	}
	if got := len(roundStarts(t, argv)); got != 1 {
		t.Fatalf("%d starts", got)
	}
	if msgs := roundRead(t, input, 3); len(msgs) != 3 || strings.Contains(msgs[1], fullSnapshot) {
		t.Fatalf("messages %q", msgs)
	}
	if p.StartedWith().Round {
		t.Fatal("the process is marked a round's")
	}
}

// With no first turn on the chain (a compaction cut it off), a round goes in as any message does, with every tool, and
// the answer says why: the manager replaces the background supervisor.
func TestAssistantSendSuperviseRoundWithoutAnchorResumesAsBefore(t *testing.T) {
	compacted := roundStarted("2.1.322", 1)
	compacted.add(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": "cb", "parentUuid": nil}).
		user("r2", "cb", "📋 round 2").reply("r2a", "r2", "end_turn")
	n, argv, _ := roundTestNode(t, compacted, false)
	out := sendRound(t, n, "once-1")
	if out["context"] != nodeassistant.W123RoundKept || out["why"] != nodeassistant.W123RoundWhyNoAnchor {
		t.Fatalf("answer %v", out)
	}
	if size, _ := out["transcript_bytes"].(float64); size <= 0 {
		t.Fatalf("no transcript size in %v", out)
	}
	args := roundStarts(t, argv)[0]
	if argAfter(args, "--resume") != roundConversation || hasArg(args, "--resume-session-at") || argAfter(args, "--tools") != nodekit.ClaudeShellBuiltins(runtime.GOOS, assistantBuiltinTools) || hasArg(args, "--strict-mcp-config") {
		t.Fatalf("started as %q", args)
	}
	if p := idleRound(n); p.StartedWith().Round {
		t.Fatal("the process is marked a round's")
	}
}

// A round's process that does not start (Claude Code refusing the anchor: the flag changed, or the anchor went
// meanwhile) is started once more as before, and the message goes in there. The refusal's result line on stdout is no
// start.
func TestAssistantSendSuperviseRoundStartFailureRetriesPlain(t *testing.T) {
	n, argv, input := roundTestNode(t, roundStarted("2.1.322", 1), true)
	out := sendRound(t, n, "once-1")
	if out["context"] != nodeassistant.W123RoundKept || out["why"] != nodeassistant.W123RoundWhyStartFailed {
		t.Fatalf("answer %v", out)
	}

	all := roundStarts(t, argv)
	if len(all) != 2 || argAfter(all[0], "--resume-session-at") != "a0" || hasArg(all[1], "--resume-session-at") || argAfter(all[1], "--tools") != nodekit.ClaudeShellBuiltins(runtime.GOOS, assistantBuiltinTools) {
		t.Fatalf("starts %q", all)
	}
	if msgs := roundRead(t, input, 1); len(msgs) != 1 || !strings.Contains(msgs[0], "一个任务要你处理") {
		t.Fatalf("messages %q", msgs)
	}
	if p := idleRound(n); p == nil || p.StartedWith().Round {
		t.Fatal("the plain process is missing or marked a round's")
	}
}

// The manager advertises durable cuts when it can restore them on reconnect.
func rewindState(n *testNode) map[string]any {
	n.mu.Lock()
	defer n.mu.Unlock()
	return map[string]any{"sessions": maps.Clone(n.saved), "keeps_rewinds": true}
}
