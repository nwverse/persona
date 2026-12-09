package node

import (
	"context"
	"crypto/sha256"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func turnResumeTranscript(t *testing.T, n *Node, id string, dangling bool) (after string, seq int, hash []byte) {
	t.Helper()
	lines := (&roundLines{}).user("u1", "", "Search the knowledge base.")
	for i, call := range []string{"call-1", "call-2"} {
		lines.add(map[string]any{
			"type": "assistant", "uuid": "a" + call, "parentUuid": "u1",
			"message": map[string]any{"role": "assistant", "id": "msg-" + call, "content": []any{
				map[string]any{"type": "tool_use", "id": call, "name": "mcp__persona__kb_search", "input": map[string]any{"query": "x"}},
			}},
		})
		if dangling && i == 1 {
			break
		}
		lines.add(map[string]any{
			"type": "user", "uuid": "r" + call, "parentUuid": "a" + call,
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": call, "content": "read-only result"},
			}},
		})
	}
	path := filepath.Join(n.home, ".claude", "projects", "-assistant", id+".jsonl")
	lines.write(t, path)
	f, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.refresh(id, f); err != nil {
		t.Fatal(err)
	}
	items, _, _ := f.PageTurns(0, 1, 100)
	last := items[len(items)-1]
	digest := sha256.Sum256([]byte("Search the knowledge base."))
	return last.ID, last.Seq, digest[:]
}

func TestTurnResumeCurrentVerifiesBoundaryAndDeadProcess(t *testing.T) {
	f := cliTest(t)
	n := f.n
	ctx := context.Background()
	cwd := ownAssistantDir(t, n)
	id, err := n.assistantSend(ctx, "", cwd, "claude", "start", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	n.stopAssistantProcess(id)
	waitTurnResumeTestRunner(t, n, id)
	after, seq, hash := turnResumeTranscript(t, n, id, false)
	req := &turnResumeRequest{OwnerID: "owner-1", After: after, Checkpoint: int64(seq), OwnerHash: hash, ClaimToken: "claim"}
	if err := n.turnResumeCurrent(ctx, id, req); err != nil {
		t.Fatalf("eligible dead process refused: %v", err)
	}
	req.After = "stale"
	if err := n.turnResumeCurrent(ctx, id, req); err == nil {
		t.Fatal("stale tail accepted")
	}
	req.After, req.Checkpoint = after, int64(seq+1)
	if err := n.turnResumeCurrent(ctx, id, req); err == nil {
		t.Fatal("stale seq accepted")
	}
}

func TestTurnResumeCurrentRefusesDanglingToolAndWrongOwner(t *testing.T) {
	f := cliTest(t)
	n := f.n
	ctx := context.Background()
	id, err := n.assistantSend(ctx, "", ownAssistantDir(t, n), "claude", "start", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	n.stopAssistantProcess(id)
	waitTurnResumeTestRunner(t, n, id)
	after, seq, hash := turnResumeTranscript(t, n, id, true)
	req := &turnResumeRequest{OwnerID: "owner-1", After: after, Checkpoint: int64(seq), OwnerHash: hash, ClaimToken: "claim"}
	if err := n.turnResumeCurrent(ctx, id, req); err == nil {
		t.Fatal("dangling tool accepted")
	}
	after, seq, hash = turnResumeTranscript(t, n, id, false)
	wrong := &turnResumeRequest{OwnerID: "owner-1", After: after, Checkpoint: int64(seq), OwnerHash: make([]byte, 32), ClaimToken: "claim"}
	if err := n.turnResumeCurrent(ctx, id, wrong); err == nil {
		t.Fatal("unverified owner accepted")
	}
}

func TestTurnResumeCurrentRefusesLiveProcessAndUserStop(t *testing.T) {
	f := cliTest(t)
	n := f.n
	ctx := context.Background()
	id, err := n.assistantSend(ctx, "", ownAssistantDir(t, n), "claude", "start", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	after, seq, hash := turnResumeTranscript(t, n, id, false)
	req := &turnResumeRequest{OwnerID: "owner-1", After: after, Checkpoint: int64(seq), OwnerHash: hash, ClaimToken: "claim"}
	if err := n.turnResumeCurrent(ctx, id, req); err == nil {
		t.Fatal("live process accepted for cold resume")
	}
	n.stopAssistantProcess(id)
	n.state.stopped(id, proto.StopUser)
	if err := n.turnResumeCurrent(ctx, id, req); err == nil {
		t.Fatal("user stop accepted")
	}
}

func TestTurnResumeClaudeToolArgsDisableAllTools(t *testing.T) {
	args := turnResumeClaudeToolArgs()
	joined := strings.Join(args, " ")
	for _, want := range []string{"--strict-mcp-config", `{"mcpServers":{}}`, "--tools", "", "--disallowedTools", "*"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("restricted args %q lack %q", args, want)
		}
	}
}

func waitTurnResumeTestRunner(t *testing.T, n *Node, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n.mu.Lock()
		p := n.procs[id]
		alive := p != nil && p.alive()
		n.mu.Unlock()
		slot := runnerSlots.owner(id)
		if !alive && (slot == nil || slot.childFinished()) {
			if slot != nil {
				select {
				case <-slot.done:
				case <-time.After(2 * time.Second):
				}
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("old assistant runner did not exit")
}
