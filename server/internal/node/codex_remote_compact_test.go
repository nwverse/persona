//go:build !node_shard || node_codex

package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Codex pane joined on its shared app-server (the route a 0.169 daemon puts every message on) compacts the same way.
func TestCodexDaemonPaneCompacts(t *testing.T) {
	n, f, _, _ := daemonPane(t)
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	waitFor(t, "joined", func() bool { return n.codexPool.Joined(remoteRaw) })
	if err := n.sender().Send(context.Background(), remoteRaw, "/compact", nil, inputwire.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.Count("thread/compact/start") != 1 || f.Count("turn/start") != 0 {
		t.Fatalf("compact %d, start %d", f.Count("thread/compact/start"), f.Count("turn/start"))
	}
}

// A Codex reached through its terminal gets /compact typed, as before: its TUI runs the command.
func TestCodexTerminalCompactStillTyped(t *testing.T) {
	n, f, _ := codexNode(t, proto.StatusIdle)
	f.setScreen(cxPane, cxEmpty)
	if _, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": "/compact"}); err != nil {
		t.Fatal(err)
	}
	var typed []string
	for _, c := range f.calls() {
		if c.Method == "agent.prompt" {
			typed = append(typed, str(c.Params["text"]))
		}
	}
	if len(typed) != 1 || typed[0] != "/compact" {
		t.Fatalf("typed %q, want the command as it was sent", typed)
	}
}
