//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyDesktopAndRemoteRuntimeForConfirmedMissing(t *testing.T) {
	cases := []struct {
		name  string
		hello map[string]any
		sid   string
	}{
		{
			name: "antigravity-desktop",
			hello: map[string]any{
				"runtime": agyDesktopRuntimeID,
				"name":    "Antigravity Desktop",
				"agent":   agyDesktopRuntimeID,
				"version": "test",
				"caps":    map[string]any{"start": true, "send": true},
			},
			sid: "desktop-agy-11111111-2222-4333-8444-555555555555",
		},
		{
			name:  "agy-remote",
			hello: agyRemoteHello(),
			sid:   "agyr-11111111-2222-4333-8444-555555555555",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := runtimeNode(t)
			rt := dialRuntime(t, n, tc.hello)
			rt.answer = func(method string, _ json.RawMessage) (any, error) {
				if method == "session.items" {
					return nil, &rpc.Error{Code: codeNotFound, Message: "session missing"}
				}
				return map[string]any{"ok": true}, nil
			}

			if tc.name == agyDesktopRuntimeID {
				if _, err := n.handle(context.Background(), "session.info", json.RawMessage(`{"session_id":"`+tc.sid+`"}`)); runtimeextras.RPCCode(err) != "runtime_away" {
					t.Fatalf("pre-list desktop session.info(%s) = %q (%v), want runtime_away", tc.sid, runtimeextras.RPCCode(err), err)
				}
				if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "desktop initial list", func() bool { return n.runtimes.HasListedRuntimePrefix(tc.sid) })
			}
			_, err := n.handle(context.Background(), "session.info", json.RawMessage(`{"session_id":"`+tc.sid+`"}`))
			if runtimeextras.RPCCode(err) != codeNotFound || !confirmedMissingFlag(err) {
				t.Fatalf("session.info(%s) = code %q confirmed=%v (%v), want not_found with confirmed_missing=true",
					tc.sid, runtimeextras.RPCCode(err), confirmedMissingFlag(err), err)
			}
			if gone := n.runtimes.GoneOf(tc.sid); runtimeextras.RPCCode(gone) != codeNotFound {
				t.Fatalf("goneOf(%s) = %v, want cached not_found", tc.sid, gone)
			}
		})
	}
}

func TestAgyDesktopAndRemotePendingRuntimeStopFailsClosed(t *testing.T) {
	cases := []struct {
		name  string
		hello runtimewire.Hello
		sid   string
	}{
		{
			name:  "antigravity-desktop",
			hello: runtimewire.Hello{Runtime: agyDesktopRuntimeID, Agent: agyDesktopRuntimeID, Name: "Antigravity Desktop"},
			sid:   "desktop-agy-11111111-2222-4333-8444-555555555555",
		},
		{
			name:  "agy-remote",
			hello: runtimewire.Hello{Runtime: "agy-remote", Agent: agyAgent, Name: "Antigravity Remote"},
			sid:   "agyr-11111111-2222-4333-8444-555555555555",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, _, _ := herdrNode(t)
			compSide, nodeSide := net.Pipe()
			t.Cleanup(func() { _ = compSide.Close(); _ = nodeSide.Close() })
			n.runtimes = newRuntimeDir()
			linkRuntime(t, n.runtimes, rpc.New("node", nodeSide), 0, tc.hello)

			_, err := request(t, n, "session.stop", map[string]any{"session_id": tc.sid})
			if code, _ := refusalOf(t, err); code != "runtime_away" {
				t.Fatalf("pending %s session.stop(%s) got code=%q err=%v, want runtime_away", tc.name, tc.sid, code, err)
			}
		})
	}
}

func TestAgyDesktopAndRemoteListedAndAssistantPrefixLookup(t *testing.T) {
	reg := newRuntimeDir()
	addConn := func(hello runtimewire.Hello, listed bool) *runtimeowner.Conn {
		compSide, nodeSide := net.Pipe()
		t.Cleanup(func() { _ = compSide.Close(); _ = nodeSide.Close() })
		c := linkRuntime(t, reg, rpc.New("node", nodeSide), 0, hello)
		if listed {
			reg.SetSessions(c, nil)
		}
		return c
	}

	desktop := addConn(runtimewire.Hello{Runtime: agyDesktopRuntimeID, Agent: agyDesktopRuntimeID, Name: "Antigravity Desktop"}, true)
	remoteHello := runtimewire.Hello{Runtime: "agy-remote", Agent: agyAgent, Name: "Antigravity Remote"}
	remoteHello.Caps.Assistant = true
	remoteHello.Caps.RemoteAgent = true
	remote := addConn(remoteHello, true)

	desktopSID := "desktop-agy-11111111-2222-4333-8444-555555555555"
	remoteSID := "agyr-11111111-2222-4333-8444-555555555555"
	cliSID := "agy-11111111-2222-4333-8444-555555555555"

	if got := reg.ListedByPrefix(desktopSID); len(got) != 1 || got[0] != desktop {
		t.Fatalf("listedByPrefix(%s) = %v, want [%v]", desktopSID, got, desktop)
	}
	if got := reg.ListedByPrefix(remoteSID); len(got) != 1 || got[0] != remote {
		t.Fatalf("listedByPrefix(%s) = %v, want [%v]", remoteSID, got, remote)
	}
	if got := reg.ListedByPrefix(cliSID); len(got) != 0 {
		t.Fatalf("listedByPrefix(%s) unexpectedly matched %v", cliSID, got)
	}
	if got, ok := reg.AssistantRuntimeByPrefix(remoteSID); !ok || got != remote {
		t.Fatalf("assistantRuntimeByPrefix(%s) = (%v, %v), want (%v, true)", remoteSID, got, ok, remote)
	}
	if got, ok := reg.AssistantRuntimeByPrefix(cliSID); ok || got != nil {
		t.Fatalf("assistantRuntimeByPrefix(%s) unexpectedly matched (%v, %v)", cliSID, got, ok)
	}
	if got, ok := reg.AssistantRuntimeByPrefix(desktopSID); ok || got != nil {
		t.Fatalf("assistantRuntimeByPrefix(%s) unexpectedly matched (%v, %v)", desktopSID, got, ok)
	}
}
