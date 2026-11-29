package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSessionRouteLeasesCapabilityAnnounced(t *testing.T) {
	n, _ := testNode(t)
	if !slices.Contains(n.capabilities(), nodeproto.SessionRouteLeases) {
		t.Fatalf("node capabilities %v missing %s", n.capabilities(), nodeproto.SessionRouteLeases)
	}
}

func TestRouteDispatchTwoAppServersSameHome(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f1, _ := connectRemoteFixture(t, n, home, "as-1", remoteRaw)
	f2, _ := connectRemoteFixture(t, n, home, "as-2", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")

	// Without a manager-chosen route (older manager), ambiguity stays refused and writes nothing.
	if _, err := n.handle(context.Background(), "session.send", json.RawMessage(`{"session_id":"`+id+`","text":"older manager"}`)); err == nil {
		t.Fatal("ambiguous multi-instance send without route unexpectedly succeeded")
	}
	if f1.count("turn/start")+f2.count("turn/start") != 0 {
		t.Fatalf("unexpected writes without route: f1=%d f2=%d", f1.count("turn/start"), f2.count("turn/start"))
	}

	// Listed row on the node keeps errCodexMultipleOwners read_only_reason (for older managers) while carrying
	// routes and loaded metadata so a session_route_leases_v1 manager can grant a lease and make it writable.
	row := listed(t, n)[id]
	if row.ReadOnlyReason != errCodexMultipleOwners.Error() || row.Capabilities.Send {
		t.Fatalf("node row should stay view-only for older managers: send=%v reason=%q", row.Capabilities.Send, row.ReadOnlyReason)
	}
	if len(row.Routes()) != 2 {
		t.Fatalf("node row Routes = %+v, want 2 app_server routes", row.Routes())
	}

	// session.attach with route joins exclusively the named instance.
	attachParams, _ := json.Marshal(map[string]any{
		"session_id": id,
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "as-1"},
	})
	if _, err := n.handle(context.Background(), "session.attach", attachParams); err != nil {
		t.Fatalf("routed session.attach to as-1 failed: %v", err)
	}
	if f1.count("thread/resume") != 1 || f2.count("thread/resume") != 0 {
		t.Fatalf("thread/resume counts after routed attach = (%d, %d), want (1, 0)", f1.count("thread/resume"), f2.count("thread/resume"))
	}

	// With route naming as-1, session.send delivers exclusively to as-1.
	params1, _ := json.Marshal(map[string]any{
		"session_id": id,
		"text":       "hello one",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "as-1"},
	})
	if _, err := n.handle(context.Background(), "session.send", params1); err != nil {
		t.Fatalf("routed send to as-1 failed: %v", err)
	}
	if f1.count("turn/start") != 1 || f2.count("turn/start") != 0 {
		t.Fatalf("turn/start counts after as-1 send = (%d, %d), want (1, 0)", f1.count("turn/start"), f2.count("turn/start"))
	}

	// With route naming as-2, session.send delivers exclusively to as-2.
	params2, _ := json.Marshal(map[string]any{
		"session_id": id,
		"text":       "hello two",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "as-2"},
	})
	if _, err := n.handle(context.Background(), "session.send", params2); err != nil {
		t.Fatalf("routed send to as-2 failed: %v", err)
	}
	if f1.count("turn/start") != 1 || f2.count("turn/start") != 1 {
		t.Fatalf("turn/start counts after as-2 send = (%d, %d), want (1, 1)", f1.count("turn/start"), f2.count("turn/start"))
	}

	// With route naming an unavailable instance, refuse without falling back to either live instance.
	paramsGone, _ := json.Marshal(map[string]any{
		"session_id": id,
		"text":       "must not fall back",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "as-gone"},
	})
	_, err := n.handle(context.Background(), "session.send", paramsGone)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "route_unavailable" {
		t.Fatalf("unavailable route err = %v, want rpc.Error code route_unavailable", err)
	}
	if f1.count("turn/start") != 1 || f2.count("turn/start") != 1 {
		t.Fatalf("unavailable route wrote unexpectedly: (%d, %d)", f1.count("turn/start"), f2.count("turn/start"))
	}
}

func TestRouteDispatchRuntimeAndAppServerSwitch(t *testing.T) {
	const thread = "0e000000-0000-4000-8000-0000000000c1"
	n, _ := runtimeNode(t)
	home := codexRollouts(t, n, map[string]map[string]any{
		thread: {"source": "vscode", "session_id": thread},
	})
	f1, _ := connectRemoteFixture(t, n, home, "as-1", thread)

	var mu sync.Mutex
	var rtSends []json.RawMessage
	rt := dialRuntime(t, n, paseoHello())
	rt.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "session.send" {
			mu.Lock()
			rtSends = append(rtSends, append(json.RawMessage(nil), params...))
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{}, nil
	}
	_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{
			"session_id": "paseo-c1", "agent": "codex", "title": "Shared thread",
			"cwd": "/w/app", "status": "idle", "codex_thread": thread,
		},
	}})
	waitFor(t, "runtime row with both routes", func() bool {
		row, ok := listed(t, n)["paseo-c1"]
		return ok && len(row.Routes()) == 2
	})

	// Route to the runtime: goes only to runtime, and strips "route" before forwarding.
	paramsRT, _ := json.Marshal(map[string]any{
		"session_id": "paseo-c1",
		"text":       "to runtime",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: "paseo/paseo-c1"},
	})
	if _, err := n.handle(context.Background(), "session.send", paramsRT); err != nil {
		t.Fatalf("routed send to runtime failed: %v", err)
	}
	mu.Lock()
	gotRTSends := len(rtSends)
	var forwarded map[string]json.RawMessage
	if gotRTSends == 1 {
		_ = json.Unmarshal(rtSends[0], &forwarded)
	}
	mu.Unlock()
	if gotRTSends != 1 || f1.count("turn/start") != 0 {
		t.Fatalf("after runtime-routed send: rt=%d as=%d, want (1, 0)", gotRTSends, f1.count("turn/start"))
	}
	if _, leaked := forwarded["route"]; leaked {
		t.Fatalf("route param leaked to external runtime: %s", forwarded["route"])
	}

	// Route the same runtime session ID to app_server:as-1: bypasses runtime and delivers to app-server.
	paramsAS, _ := json.Marshal(map[string]any{
		"session_id": "paseo-c1",
		"text":       "to app-server",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "as-1"},
	})
	if _, err := n.handle(context.Background(), "session.send", paramsAS); err != nil {
		t.Fatalf("routed send to app-server via runtime session id failed: %v", err)
	}
	mu.Lock()
	gotRTSends = len(rtSends)
	mu.Unlock()
	if gotRTSends != 1 || f1.count("turn/start") != 1 {
		t.Fatalf("after app-server-routed send: rt=%d as=%d, want (1, 1)", gotRTSends, f1.count("turn/start"))
	}
}

func TestRouteDispatchContestedTerminalHosts(t *testing.T) {
	n, h1, h2, _ := setNode(t)
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Route explicitly to orcaPane even though herdrPane owns sidShared locally.
	paramsOrca, _ := json.Marshal(map[string]any{
		"session_id": sidShared,
		"text":       "hello orca",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: proto.SessionRouteID(orcaPane)},
	})
	if _, err := n.handle(context.Background(), "session.keys", paramsOrca); err != nil {
		t.Fatalf("routed session.keys to orcaPane failed: %v", err)
	}
	if len(h1.sentText()) != 0 || len(h2.sentText()) != 1 {
		t.Fatalf("text sent to (herdr, orca) = (%d, %d), want (0, 1)", len(h1.sentText()), len(h2.sentText()))
	}

	// Unavailable terminal route fails closed with route_unavailable and sends no text.
	paramsGone, _ := json.Marshal(map[string]any{
		"session_id": sidShared,
		"text":       "must not send",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "orca:missing"},
	})
	_, err := n.handle(context.Background(), "session.keys", paramsGone)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "route_unavailable" {
		t.Fatalf("unavailable terminal route err = %v, want rpc.Error code route_unavailable", err)
	}
	if len(h1.sentText()) != 0 || len(h2.sentText()) != 1 {
		t.Fatalf("unavailable terminal route sent text: (%d, %d)", len(h1.sentText()), len(h2.sentText()))
	}
}
