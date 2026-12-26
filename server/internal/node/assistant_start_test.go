//go:build !node_shard || node_assistant

package node

import (
	"context"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// A launcher that exits before reading the message (its node socket gone: "no persona node") lost it: the send says
// so with what it printed, instead of answering ok and leaving the message at "Delivering" for good.
func TestAssistantSendFailsWhenTheLauncherDoesNotStart(t *testing.T) {
	fakeClaudeHome(t, "printf '\\033[31mERROR\\033[0m: gitstatus failed\\n\\n' >&2\necho 'personad launch opus: no persona node: dial unix node.sock: connect: connection refused' >&2\nexit 1\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	_, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	if err == nil {
		t.Fatal("a launcher that did not start answered ok")
	}
	if msg := err.Error(); !strings.Contains(msg, "没有启动起来") || !strings.Contains(msg, "no persona node") || strings.Contains(msg, "\x1b") {
		t.Fatalf("error: %q", msg)
	}
	n.mu.Lock()
	left := n.processes.Count()
	n.mu.Unlock()
	if left != 0 {
		t.Fatal("the dead process is still kept")
	}
}

// One that starts answers as before, as soon as its first line comes out.
func TestAssistantSendReturnsOnceTheProcessStarted(t *testing.T) {
	fakeClaudeHome(t, `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; esac
read line
echo '{"type":"system","subtype":"init"}'
sleep 30
`)
	n := codexTestNode(t)
	withFakeHub(t, n)
	start := time.Now()
	id, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) >= assistantStartWait {
		t.Fatalf("waited the whole start wait (%v) for a process that started", time.Since(start))
	}
	n.stopAssistant(id)
}

// A conversation freezes its opening instructions at creation: updating prepared instructions or CLAUDE.md
// never restarts the open process until context compaction completes, after which it adopts the current version.
func TestAssistantSendKeepsFrozenInstructionsUntilCompaction(t *testing.T) {
	fakeClaudeHome(t, "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do echo '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\"}'; done\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	if err := nodeassistant.WriteAssistantInstructionFiles(cwd, "stacked_bar", "stacked_bar"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := n.assistantSend(ctx, "", cwd, "claude", "hello", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { n.stopAssistant(id) }()
	proc := func() *assistantProc {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.processes.Session(id)
	}
	idle := func(p *assistantProc) {
		t.Helper()
		waitFor(t, "the turn to end", func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return !p.busy
		})
	}
	first := proc()
	idle(first)
	if err := nodeassistant.WriteAssistantInstructionFiles(cwd, "ring", "ring"); err != nil {
		t.Fatal(err)
	}
	if _, err := n.assistantSend(ctx, id, "", "", "before compaction", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if proc() != first || first.model.FixedInstructions != "stacked_bar" {
		t.Fatal("restarted or altered frozen instructions before compaction")
	}
	idle(first)
	n.contextCompacted(id)
	if _, err := n.assistantSend(ctx, id, "", "", "after compaction", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if p := proc(); p == first || p == nil || p.model.FixedInstructions != "ring" {
		t.Fatal("did not adopt updated instructions after compaction")
	}
}
