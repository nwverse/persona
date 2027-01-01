//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// Deltas and the result stream through; the modes go as control requests claude answers.
func TestAssistantStreamsAndControlRequests(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello", mode: "acceptEdits", effort: "high"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	cliWait(t, "the delta", func() bool {
		f.fh.mu.Lock()
		defer f.fh.mu.Unlock()
		for _, d := range f.fh.deltas {
			if d == "hello" {
				return true
			}
		}
		return false
	})
	in := f.file("stdin.jsonl")
	if !strings.Contains(in, `"subtype":"set_permission_mode"`) || !strings.Contains(in, `"mode":"acceptEdits"`) ||
		!strings.Contains(in, `"subtype":"apply_flag_settings"`) || !strings.Contains(in, `"effortLevel":"high"`) {
		t.Fatalf("control requests: %s", in)
	}
	if logs := f.log.String(); strings.Contains(logs, "control request failed") {
		t.Fatalf("log: %s", logs)
	}
	if argv := f.file("cli-argv"); !strings.Contains(argv, "--input-format stream-json") || !strings.Contains(argv, "--session-id "+id) {
		t.Fatalf("claude args: %s", argv)
	}
}

// Interrupting stops claude (its process group).
func TestAssistantInterruptStopsTheProcess(t *testing.T) {
	f := cliTest(t)
	if err := os.WriteFile(filepath.Join(f.dir, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	p := f.proc(id)
	cliWait(t, "the turn", func() bool { return strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) })
	if err := interruptAssistantEntry(f.n, id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("claude is still running")
	}
	if f.proc(id) != nil {
		t.Fatal("the stopped process is still registered")
	}
}

// Shared transcript and startup fixtures for cold start, queue, and interactive session tests.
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

const roundRefusal = `{"type":"result","subtype":"error_during_execution","duration_ms":0,"is_error":true,"num_turns":0,"stop_reason":null,"session_id":"` + roundConversation + `","errors":["No message found with message.uuid of: x"]}`

// roundTestNode is a node with the conversation's transcript lines on disk and a fake claude that logs each start's
// arguments (one per line, "----" after each) to argv and each message it reads to input. failRound: it refuses a
// --resume-session-at as Claude Code does an anchor it cannot find (roundRefusal).
func roundTestNode(t *testing.T, lines *roundLines, failRound bool) (n *Node, argv, input string) {
	t.Helper()
	n, argv, input, _ = roundTestHub(t, lines, failRound)
	return n, argv, input
}

// roundTestHub is roundTestNode with the hub the node pushes its rows to (fakeHub.rows), seeded with compaction.Delivery() as assistant.context sets for background supervisors.
func roundTestHub(t *testing.T, lines *roundLines, failRound bool) (n *Node, argv, input string, hub *fakeHub) {
	t.Helper()
	dir := t.TempDir()
	argv, input = filepath.Join(dir, "argv"), filepath.Join(dir, "input")
	refuse := ""
	if failRound {
		refuse = "case \" $* \" in *' --resume-session-at '*) echo '" + roundRefusal + "'; echo 'No message found with message.uuid of: x' >&2; exit 1;; esac\n"
	}
	fakeClaudeHome(t, "printf '%s\\n' \"$@\" >> "+argv+"\necho ---- >> "+argv+"\n"+refuse+
		"first=1\nwhile IFS= read -r line; do\n  printf '%s\\n' \"$line\" >> "+input+"\n  if [ $first = 1 ]; then echo '{\"type\":\"system\",\"subtype\":\"init\"}'; first=0; fi\ndone\nsleep 30\n")
	n = kindTestNode(t)
	hub = withFakeHub(t, n)
	lines.write(t, filepath.Join(n.home, ".claude", "projects", "-assistant", roundConversation+".jsonl"))
	recordtest.Put(n.state, roundConversation, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), OriginKnown: true, IsMain: true, CompactProfile: compaction.Delivery()})
	t.Cleanup(func() { n.stopAssistant(roundConversation) })
	return n, argv, input, hub
}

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

func sendRound(t *testing.T, n *Node, onceID string) map[string]any {
	t.Helper()
	params, _ := json.Marshal(map[string]any{"session_id": roundConversation, "text": "📋 督办：一个任务要你处理", "resume_only": true,
		"once_id": onceID, "supervise_round": true})
	out, err := n.handle(context.Background(), "assistant.send", params)
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)
}

func idleRound(n *Node) *nodeassistant.Process {
	n.mu.Lock()
	p := n.processes.Session(roundConversation)
	n.mu.Unlock()
	if p != nil {
		p.ReleaseTurn()
	}
	return p
}

func roundThenIdle(t *testing.T, n *Node) *nodeassistant.Process {
	t.Helper()
	if out := sendRound(t, n, "once-round"); out["context"] != nodeassistant.W123RoundFresh {
		t.Fatalf("the round: %v", out)
	}
	p := idleRound(n)
	if p == nil || !p.StartedWith().Round || p.StartedWith().ToolSet != nodeassistant.W123RoundToolSet {
		t.Fatalf("the round's process: %+v", p)
	}
	return p
}

func shortSettle(t *testing.T, d time.Duration) {
	t.Helper()
	old := assistantSettle.Swap(int64(d))
	t.Cleanup(func() { assistantSettle.Store(old) })
}

const oneTaskLine = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"description":"a background command"}]}`
