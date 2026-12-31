package node

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/resident/update"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// bundleSock runs one bundle_update.* call on reload, as its socket does.
func bundleSock(t *testing.T, reload *ResidentReload, kind, input string) map[string]any {
	t.Helper()
	resp, _, handled := reload.bundleUpdate().HandleSock(t.Context(), kind, json.RawMessage(input))
	if !handled {
		t.Fatalf("%s was not handled", kind)
	}
	return resp.(map[string]any)
}

// The real resident behind the park: its managers are told, and its admission closes and opens again. The park's own
// rules and its time limit are nodeupdate's (mac_bundle_park_test.go).
func TestBundleUpdatePrepareClosesTheResidentUntilCancel(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	peer, manager := rpc.New("node", a), rpc.New("manager", b)
	restarting := make(chan struct{}, 2)
	barriers := make(chan bool, 4)
	manager.OnEvent = func(event string, _ json.RawMessage) {
		if event == nodeproto.EventRestarting {
			restarting <- struct{}{}
		}
	}
	manager.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "state.load" {
			var p map[string]bool
			if json.Unmarshal(params, &p) == nil {
				if v, ok := p["restart_barrier"]; ok {
					barriers <- v
				}
			}
		}
		return map[string]any{}, nil
	}
	go func() { _ = peer.Serve(ctx, a) }()
	go func() { _ = manager.Serve(ctx, b) }()

	reload := &ResidentReload{bundle: nodeupdate.NewBundlePark(nil)}
	reload.peer(peer, func() { _ = a.Close() })

	prep := bundleSock(t, reload, "bundle_update.prepare", `{"handoff_grace_seconds":2,"park_ttl_seconds":5}`)
	token, _ := prep["token"].(string)
	if prep["ok"] != true || token == "" {
		t.Fatalf("prepare = %v, want a token", prep)
	}
	if _, err := os.Stat(nodeclient.RestartMarkPath()); err != nil {
		t.Fatalf("no restart mark: %v", err)
	}
	select {
	case <-restarting:
	case <-ctx.Done():
		t.Fatal("manager did not receive node.restarting")
	}
	select {
	case v := <-barriers:
		if !v {
			t.Fatal("expected restart_barrier=true")
		}
	case <-ctx.Done():
		t.Fatal("manager did not receive restart_barrier=true")
	}
	if _, err := reload.enter(); err == nil {
		t.Fatal("enter() succeeded while parked for bundle update")
	}
	if err := reload.enterHeadless(); err == nil {
		t.Fatal("enterHeadless() succeeded while parked for bundle update")
	}

	if got := bundleSock(t, reload, "bundle_update.cancel", `{"token":"`+token+`"}`); got["canceled"] != true {
		t.Fatalf("cancel = %v", got)
	}
	select {
	case v := <-barriers:
		if v {
			t.Fatal("expected restart_barrier=false after cancel")
		}
	case <-ctx.Done():
		t.Fatal("manager did not receive restart_barrier=false on cancel")
	}
	if leave, err := reload.enter(); err != nil {
		t.Fatalf("enter() after cancel failed: %v", err)
	} else {
		leave()
	}
}

func sendSockLine(t *testing.T, serve func(net.Conn), line string) map[string]any {
	t.Helper()
	sConn, cConn := net.Pipe()
	defer cConn.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(sConn)
	}()
	if _, err := cConn.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
	respLine, err := bufio.NewReader(cConn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	_ = cConn.Close()
	<-done
	var out map[string]any
	if err := json.Unmarshal(respLine, &out); err != nil {
		t.Fatalf("unmarshal %q: %v", respLine, err)
	}
	return out
}

func TestBundleUpdateCommitExitOverActiveAndStandbySockets(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	exitCh := make(chan struct{}, 2)
	reload := &ResidentReload{bundle: nodeupdate.NewBundlePark(func() { exitCh <- struct{}{} })}

	n := assistantNode(t)
	n.Program = nodeproto.ProgramPersonaNode
	n.Version = "1.2.3"
	n.SetResidentReload(reload)

	t.Run("active-node-socket", func(t *testing.T) {
		ping := sendSockLine(t, func(c net.Conn) { n.serveSock(t.Context(), c) }, `{"kind":"ping"}`)
		if ping["pid"] != float64(os.Getpid()) {
			t.Fatalf("ping pid = %v, want %d", ping["pid"], os.Getpid())
		}
		prep := sendSockLine(t, func(c net.Conn) { n.serveSock(t.Context(), c) }, `{"kind":"bundle_update.prepare","input":{"handoff_grace_seconds":1,"park_ttl_seconds":5}}`)
		if prep["ok"] != true || prep["parked"] != true {
			t.Fatalf("prepare resp = %#v", prep)
		}
		token, _ := prep["token"].(string)
		if token == "" {
			t.Fatalf("missing park token in %#v", prep)
		}

		bad := sendSockLine(t, func(c net.Conn) { n.serveSock(t.Context(), c) }, `{"kind":"bundle_update.commit_exit","input":{"token":"wrong"}}`)
		if bad["ok"] != false {
			t.Fatalf("mismatched token commit_exit = %#v, want ok=false", bad)
		}

		exitResp := sendSockLine(t, func(c net.Conn) { n.serveSock(t.Context(), c) }, `{"kind":"bundle_update.commit_exit","input":{"token":"`+token+`"}}`)
		if exitResp["ok"] != true || exitResp["exiting"] != true {
			t.Fatalf("commit_exit resp = %#v", exitResp)
		}
		select {
		case <-exitCh:
		case <-time.After(time.Second):
			t.Fatal("bundleExit callback did not fire after commit_exit")
		}
		reload.Resume()
	})

	t.Run("standby-socket-and-busy-refusal", func(t *testing.T) {
		sb := newStandby(nil, t.Logf)
		sb.reload = reload

		ping := sendSockLine(t, func(c net.Conn) { sb.serve(t.Context(), c) }, `{"kind":"ping"}`)
		if ping["pid"] != float64(os.Getpid()) || ping["standby"] != true {
			t.Fatalf("standby ping = %#v", ping)
		}
		prep := sendSockLine(t, func(c net.Conn) { sb.serve(t.Context(), c) }, `{"kind":"bundle_update.prepare","input":{"park_ttl_seconds":5}}`)
		if prep["ok"] != true {
			t.Fatalf("standby prepare = %#v", prep)
		}
		token, _ := prep["token"].(string)
		cancelResp := sendSockLine(t, func(c net.Conn) { sb.serve(t.Context(), c) }, `{"kind":"bundle_update.cancel","input":{"token":"`+token+`"}}`)
		if cancelResp["ok"] != true || cancelResp["canceled"] != true {
			t.Fatalf("standby cancel = %#v", cancelResp)
		}

		// Busy assistant refuses unparked commit_exit.
		busyProc := testProcAt(agentexec.ProcessStart{ID: "busy-bundle-check", Agent: "claude"}, agentexec.ProcessRun{Busy: true}, modelExecution{})
		busyProc.Lives()
		defer busyProc.Gone()

		refused := sendSockLine(t, func(c net.Conn) { sb.serve(t.Context(), c) }, `{"kind":"bundle_update.commit_exit"}`)
		if refused["ok"] != false {
			t.Fatalf("unparked busy commit_exit = %#v, want ok=false", refused)
		}
	})
}

func TestBundleUpdateNodeInfoAndCapabilities(t *testing.T) {
	home := t.TempDir()
	n := assistantNode(t)
	n.home = home
	n.dir = filepath.Join(home, ".persona")
	for exe, want := range map[string]proto.UpdateManagedBy{
		"/Applications/Persona Link.app/Contents/Helpers/persona-node": proto.UpdateManagedByPersonaLinkApp,
		"/usr/local/bin/personad":                                      "",
	} {
		n.updater = update.NewService(n, nil, nodeupdate.NewAppBundle("darwin", exe), n.logf)
		info := n.info(t.Context())
		if info.UpdateManagedBy != want {
			t.Fatalf("%s: UpdateManagedBy = %q, want %q", exe, info.UpdateManagedBy, want)
		}
		if got := slices.Contains(info.Capabilities, nodeproto.MacBundleUpdate); got != (want != "") {
			t.Fatalf("%s: %q announced %v: %v", exe, nodeproto.MacBundleUpdate, got, info.Capabilities)
		}
	}
}
