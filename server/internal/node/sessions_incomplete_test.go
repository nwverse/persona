package node

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSessionsListMarksIncompleteWhileReadyRuntimeHasNotListed(t *testing.T) {
	n, _, _ := herdrNode(t)
	compSide, nodeSide := net.Pipe()
	t.Cleanup(func() { _ = compSide.Close(); _ = nodeSide.Close() })
	n.runtimes = newRuntimeRegistry()
	conn := n.runtimes.add(rpc.New("node", nodeSide))
	conn.ready = true
	conn.sessionsListed = false
	conn.hello = runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Name: "Antigravity"}

	out, err := request(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list with unlisted runtime: %v", err)
	}
	if incomplete, _ := out["incomplete"].(bool); !incomplete {
		t.Fatalf("sessions.list with ready unlisted runtime: incomplete=%v, want true (reply=%+v)", out["incomplete"], out)
	}

	n.runtimes.setSessions(conn, nil)
	out, err = request(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list after runtime listed: %v", err)
	}
	if _, present := out["incomplete"]; present {
		t.Fatalf("sessions.list after runtime listed should omit incomplete, got %v", out["incomplete"])
	}
}

func TestSessionsListMarksIncompleteWhenCodexHomeUnavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		slowRoot := t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		writeThread(t, slowRoot, "aaaa0000-0000-4000-8000-000000000001", n.home, "first")
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})
		entered, unblock := blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)
		n.indexCodexHome(slowHome, time.Time{})
		<-entered

		raw, err := n.handle(context.Background(), "sessions.list", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("sessions.list with blocked Codex home: %v", err)
		}
		b, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if incomplete, _ := out["incomplete"].(bool); !incomplete {
			t.Fatalf("sessions.list with unavailable Codex home: incomplete=%v, want true", out["incomplete"])
		}

		unblock()
		raw, err = n.handle(context.Background(), "sessions.list", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("sessions.list after Codex home recovered: %v", err)
		}
		b, err = json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		out = nil
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if _, present := out["incomplete"]; present {
			t.Fatalf("sessions.list after Codex home recovered should omit incomplete, got %v", out["incomplete"])
		}
	})
}
