package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUpdateOwnedCodexReadsFreshThreadsTerminalsAndPendingActivity(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	p := testProc(agentexec.ProcessStart{Agent: "codex", Cmd: &exec.Cmd{Process: &os.Process{Pid: 123}}, Stdin: &frameSink{}})
	n.seat().Connects(p)
	own := nodeassistant.NewCodexConn(p, agentexec.CodexLink{Thread: remoteRaw, Turn: "active-turn"}, nil)
	redirectFrames(p, func(frame []byte) error { // the fixture's app-server answers the process's requests too
		var call agentexec.CodexMessage
		if err := json.Unmarshal(frame, &call); err != nil {
			return err
		}
		var result json.RawMessage
		if err := c.Call(t.Context(), call.Method, call.Params, &result); err != nil {
			return err
		}
		own.Receive(agentexec.CodexMessage{ID: call.ID, Result: agentexec.CodexPayload(result)})
		return nil
	})
	rows, _, err := n.observeUpdateAssistant(context.Background(), p)
	if err != nil || len(rows) != 1 || rows[0].Status != proto.StatusWorking {
		t.Fatalf("owned activity: %+v %v", rows, err)
	}
	n.codexNotified(own, "turn/completed", json.RawMessage(`{"turn":{"id":"active-turn","status":"completed"}}`))
	f.Mu.Lock()
	f.BackgroundReply = map[string]any{"data": []any{map[string]any{"processId": "fixture-process", "command": "synthetic"}}}
	f.Mu.Unlock()
	rows, _, err = n.observeUpdateAssistant(context.Background(), p)
	if err != nil || rows[0].Background != 1 {
		t.Fatalf("owned background disappeared: %+v %v", rows, err)
	}
	if f.Count("thread/resume") != 0 || f.Count("turn/start") != 0 {
		t.Fatal("inventory mutated the thread")
	}
}

func TestUpdateCodexInventoryRefusesUnreadThreadInsteadOfCachedIdle(t *testing.T) {
	n := remoteTestNode(t)
	hub := withFakeHub(t, n)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	if err := c.Join(t.Context(), c.LoadedThreads()[remoteRaw].PublicID(), false); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	hub.answers(func(proto.Interaction) proto.Resolution { <-release; return proto.Resolution{Cancel: true} })
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	fixtureNotice(c, codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "itemId": "command", "command": "pwd"}))
	waitFor(t, "pending approval", func() bool { return c.HasThreadAsk(remoteRaw) })
	if out, err := (codexUpdateReader{c}).ObserveUpdateThreads(context.Background()); err != nil || out.Generation != c.Generation() || len(out.Threads) != 1 || out.Threads[0].PendingInteractions != 1 {
		t.Fatalf("a thread with a question on this connection: %+v %v", out, err)
	}
	close(release)
	waitFor(t, "answered approval", func() bool { return !c.HasThreadAsk(remoteRaw) })
	f.Mu.Lock()
	f.Reject = "thread/read"
	f.Mu.Unlock()
	if _, err := (codexUpdateReader{c}).ObserveUpdateThreads(context.Background()); err == nil {
		t.Fatal("failed thread read was replaced by cached idle")
	}
	if err := fixtureRefresh(c); err != nil {
		t.Fatalf("ordinary display lost its existing cache behavior: %v", err)
	}
}
