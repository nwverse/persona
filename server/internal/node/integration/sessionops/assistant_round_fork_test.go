package sessionops_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// When a background supervision round's Claude process forks a new session_id, the node maps the forked branch back to
// its base supervisor so it retains assistant identity for hooks/MCP calls and stays hidden from the ordinary Agents
// list (online and offline).
func TestRoundForkInheritsAssistantIdentityAndStaysHidden(t *testing.T) {
	const forkID = "9f8e7d6c-5b4a-4321-8765-abcdef012345"

	n, _, _ := claudeConversation(t, roundStarted("2.1.322", 1), false, recordtest.Row{Launcher: "claude", Origin: "conv1", OriginKnown: true, SupervisionInstructions: "rules"}, forkID)
	out := sendRound(t, n, "once-fork-1")
	if out["context"] != nodeassistant.W123RoundFresh {
		t.Fatalf("sendRound = %v, want context=%q", out, nodeassistant.W123RoundFresh)
	}

	st := awaitRecord(n, forkID, func(v recordtest.Row) bool { return v.RoundForkOf != "" })
	if got := n.node.Assistants().RoundParent(nil, forkID); got != roundConversation {
		t.Fatalf("live parent %q", got)
	}
	if st.RoundForkOf != roundConversation || !st.OriginKnown || st.Origin != "conv1" || st.SupervisionInstructions != "rules" {
		t.Fatalf("persisted fork state = %+v", st)
	}

	// Write offline transcripts for the forked round (both under assistant project and with drifted cwd) and confirm
	// neither scanOffline nor sessionList surfaces the forked branch.
	padded := `{"type":"user","uuid":"u1","sessionId":"` + forkID + `","cwd":"/code/example","message":{"role":"user","content":"supervision round"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"` + forkID + `","cwd":"/code/example","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}` + "\n" +
		strings.Repeat(" ", 4096) + "\n"
	for _, proj := range []string{filepath.Base(filepath.Dir(assistantProjectPath(os.Getenv("HOME"), forkID))), "-code-example"} {
		pdir := filepath.Join(os.Getenv("HOME"), ".claude", "projects", proj)
		if err := os.MkdirAll(pdir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pdir, forkID+".jsonl"), []byte(padded), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if row, leaked := listRows(n)[forkID]; leaked {
		t.Fatalf("sessionList leaked fork: %+v", row)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		func() {
			peer := testProc(agentexec.ProcessStart{ID: roundConversation, Cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}})
			processes := n.node.Assistants()
			live := processes.Session(roundConversation)
			processes.Register(roundConversation, "", peer)
			defer processes.Register(roundConversation, "", live)
			ask := mcpRelay(t, n)
			reqTools := mcpTools(true, forkID)
			reqTools["tool_set"] = nodeassistant.W123RoundToolSet
			if got := ask(reqTools); got["assistant"] != true || got["session_id"] != roundConversation || got["tool_set"] != nodeassistant.W123RoundToolSet {
				t.Fatalf("mcp.tools relayed %v, want assistant=true session_id=%q tool_set=%q", got, roundConversation, nodeassistant.W123RoundToolSet)
			}
			if got := ask(mcpCall(true, forkID)); got["assistant"] != true || got["session_id"] != roundConversation {
				t.Fatalf("mcp.call relayed %v, want assistant=true session_id=%q", got, roundConversation)
			}
		}()
	}
	// Force a cold scan with only the persisted record, without a live process.

	n.restart(func(map[string]any) {})
	n.configure()
	if row, leaked := listRows(n)[forkID]; leaked {
		t.Fatalf("scanOffline leaked fork: %+v", row)
	}

}

// An offline transcript in a symlinked-home assistant project whose tail cwd drifted to a non-assistant folder stays
// classified in the assistant directory instead of leaking into the ordinary Agents list.
func TestScanOfflinePreservesAssistantDirWhenCwdDrifts(t *testing.T) {
	n := startNode(t, nil)
	const sid = "12345678-1234-4321-8765-123456789abc"
	projDir := filepath.Dir(assistantProjectPath(os.Getenv("HOME"), sid))
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","uuid":"u1","sessionId":"` + sid + `","cwd":"/code/example","message":{"role":"user","content":"check status"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"` + sid + `","cwd":"/code/example","message":{"role":"assistant","content":[{"type":"text","text":"checked"}]}}` + "\n" +
		strings.Repeat(" ", 4096) + "\n"
	if err := os.WriteFile(filepath.Join(projDir, sid+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	n.configure()
	var found bool
	for _, row := range listRows(n) {
		if row.SessionID != sid {
			continue
		}
		found = true
		if !identity.IsAssistantDir(row.Cwd) {
			t.Fatalf("offline assistant transcript cwd drifted to %q, want assistant dir", row.Cwd)
		}
	}
	if !found {
		t.Fatal("offline assistant transcript was not scanned")
	}
}

// Forking an assistant session copies its assistant metadata (origin, supervision instructions, config dir, model
// follow flag) to the new branch so the branch does not lose assistant state.
func TestForkPreservesAssistantState(t *testing.T) {
	n, _, _ := claudeConversation(t, roundStarted("2.1.322", 1), false, recordtest.Row{
		Launcher:                "claude",
		Origin:                  "conv1",
		OriginKnown:             true,
		SupervisionInstructions: "supervision-rules",
		ConfigDir:               "/tmp/claude-cfg",
		FollowsSetting:          true,
	}, "")
	out, err := callMap(n, "session.fork", map[string]any{"session_id": roundConversation})
	if err != nil {
		t.Fatal(err)
	}
	st := awaitRecord(n, out["session_id"].(string), func(v recordtest.Row) bool { return v.Launcher != "" })
	if !st.OriginKnown || st.Origin != "conv1" || st.SupervisionInstructions != "supervision-rules" || st.ConfigDir != "/tmp/claude-cfg" || !st.FollowsSetting {
		raw, _ := json.Marshal(st)
		t.Fatalf("forked assistant state lost fields: %s", raw)
	}
}
