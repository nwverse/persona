package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A Cursor runtime modes readback applies model and effort independently: a
// model-only report clears the effort, an effort-only report keeps the model.
func TestCursorPartialSelection(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "cursor-cli", "Cursor CLI", "cursor", cursorAgent
	hello["caps"].(map[string]any)["modes"] = true
	hello["caps"].(map[string]any)["model"] = true
	host := dialRuntime(t, n, hello)
	id := "cursor-rt-partial"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: cursorAgent, Cwd: "/tmp/proj", AppMode: proto.ModeDefault, Model: "m1", ModelEffort: "high"})
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			return map[string]any{"model": "m2"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	conn := n.runtimes.Ready()[0]
	call := func(params map[string]any) {
		b, _ := json.Marshal(params)
		if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.modes", b); !handled || err != nil {
			t.Fatalf("runtimeHandle session.modes = handled=%v err=%v", handled, err)
		}
	}
	call(map[string]any{"session_id": id, "model": "m2"})
	if st, ok := recordtest.Get(n.state, id); !ok || st.Model != "m2" || st.ModelEffort != "" {
		t.Fatalf("model-only readback = %+v ok=%v", st, ok)
	}
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			return map[string]any{"effort": "low"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	call(map[string]any{"session_id": id, "effort": "low"})
	if st, ok := recordtest.Get(n.state, id); !ok || st.Model != "m2" || st.ModelEffort != "low" {
		t.Fatalf("effort-only readback = %+v ok=%v", st, ok)
	}
}

func newRuntimeDir() *runtimeowner.Directory {
	return runtimeowner.NewWith(resident.NewCardTimes(""), nil, runtimeowner.NewTiming().WithPresenceNow(func() time.Time { return agyPresenceNow() }))
}

type testFatal interface {
	Helper()
	Fatal(args ...any)
}

// linkRuntime connects a runtime to b as process pid (0: unknown): its connection is opened, its hello taken, and it is a
// full connection from then on.
func linkRuntime(t testFatal, b *runtimeowner.Directory, peer *rpc.Peer, pid int, hello runtimewire.Hello) *runtimeowner.Conn {
	t.Helper()
	spec := runtimeowner.NewOpenConn(peer).WithPID(pid)
	if pid > 0 {
		spec = spec.WithProcID(osproc.Identify(pid))
	}
	return linkRuntimeSpec(t, b, spec, hello)
}

// linkDaemon is linkRuntime for a daemon connection dialed by the node.
func linkDaemon(t testFatal, b *runtimeowner.Directory, peer *rpc.Peer, daemon string, hello runtimewire.Hello) *runtimeowner.Conn {
	t.Helper()
	if hello.Runtime == "" {
		hello.Runtime = daemon
	}
	return linkRuntimeSpec(t, b, runtimeowner.NewOpenConn(peer).WithDaemon(daemon), hello)
}

func linkRuntimeSpec(t testFatal, b *runtimeowner.Directory, spec runtimeowner.OpenConn, hello runtimewire.Hello, builtin ...bool) *runtimeowner.Conn {
	t.Helper()
	h := b.Open(spec)
	var claim runtimeowner.HelloClaim
	claim.AgyOrigin(len(builtin) > 0 && builtin[0], false)
	_, _, err := b.RegisterHello(h, hello, nil, &claim)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// linkAgy is linkRuntime for an Antigravity that runs the assistant, with what else caps names: "builtin" is Persona's own
// runtime, "env", "guest" and "inbox" its assistant environment, guest isolation and inbox policy.
func linkAgy(t testing.TB, b *runtimeowner.Directory, pid int, instance, caps string) *runtimeowner.Conn {
	t.Helper()
	hello := runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: instance}
	c := &hello.Caps
	c.Assistant, c.AssistantEnvironment = true, strings.Contains(caps, "env")
	c.GuestIsolation, c.InboxPolicy = strings.Contains(caps, "guest"), strings.Contains(caps, "inbox")
	spec := runtimeowner.NewOpenConn(nil).WithPID(pid)
	if pid > 0 {
		spec = spec.WithProcID(osproc.Identify(pid))
	}
	return linkRuntimeSpec(t, b, spec, hello, strings.Contains(caps, "builtin"))
}

// attestWorker has process pid proven to work session id of h.
func attestWorker(t testing.TB, b *runtimeowner.Directory, h *runtimeowner.Conn, id string, pid int) {
	t.Helper()
	if err := b.BindAttestedAssistantWorkerChecked(h, id, pid, false, false, 0, nil); err != nil {
		t.Fatal(err)
	}
}

// closedWorker is process pid as b keeps it once its session's authority ended.
func closedWorker(b *runtimeowner.Directory, pid int) (runtimeowner.AssistantWorker, bool) {
	ws := b.ClosedAssistantWorkers()
	i := slices.IndexFunc(ws, func(w runtimeowner.AssistantWorker) bool { return w.PID() == pid })
	if i < 0 {
		return runtimeowner.AssistantWorker{}, false
	}
	return ws[i], true
}

// anySession lets a runtime report the worker of every session.
func anySession(string) bool { return true }

// rememberRuntimeSession records session id as known to belong to runtime rt (without keeping a live connection).
func rememberRuntimeSession(t testing.TB, b *runtimeowner.Directory, rt, label, id string) {
	t.Helper()
	h := linkRuntime(t, b, nil, 0, runtimewire.Hello{Runtime: rt, Name: label})
	b.Claim(h, id)
	b.Remove(h)
}

// dialRuntimeAs connects a fake runtime over an in-process pipe with an explicit daemon/pid/sameUser identity.
func dialRuntimeAs(t *testing.T, n *Node, daemon string, pid int, sameUser bool, hello map[string]any) *fakeRuntime {
	t.Helper()
	serverEnd, clientEnd := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	peer := rpc.New("r", serverEnd)
	peer.TrackReplies = true
	h := n.runtimes.Open(runtimeowner.NewOpenConn(peer).WithDrop(cancel).WithDaemon(daemon).WithPID(pid).WithProcID(osproc.Identify(pid)).WithProc(nodekit.NewRuntimeProcess(toolgate.Lineage(pid, parentPID))).WithSameUser(sameUser))
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return n.runtimeHost.Request(ctx, h, method, params)
	}
	peer.OnEvent = func(event string, params json.RawMessage) { n.runtimeHost.Event(h, event, params) }
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer serverEnd.Close()
		err := peer.Serve(ctx, serverEnd)
		n.runtimes.Remove(h)
		peer.Close(err)
		h.StopNotifying()
	}()
	t.Cleanup(func() { cancel(); serverEnd.Close(); <-done })
	return runtimeOn(t, clientEnd, hello)
}

func runtimeNodeTimed(t *testing.T, timing runtimeowner.Timing) (*Node, *runtimeHub) {
	t.Helper()
	dir := shortTempDir(t)
	rh := runtimehost.New("test", filepath.Join(dir, "r.sock"), runtimeConfig(dir, log.New(io.Discard, "", 0), runtimeowner.NewWith(resident.NewCardTimes(""), nil, timing), companionEnv{}, companions.AgySettings{}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); rh.WaitDone() })
	if err := listenTestRuntime(ctx, rh); err != nil {
		t.Fatal(err)
	}
	return runtimeNodeOn(t, rh)
}

func runtimeRepoNodeTimed(t *testing.T, timing runtimeowner.Timing) *runtimeRepo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	n, _ := runtimeNodeTimed(t, timing)
	if err := n.useEngine(context.Background(), proto.EnginePaseo); err != nil {
		t.Fatal(err)
	}
	r := &runtimeRepo{n: n}
	r.repo = resolved(t, mkdir(t, filepath.Join(t.TempDir(), "proj")))
	r.trees = filepath.Join(resolved(t, t.TempDir()), "worktrees", "abcd1234")
	runPullGit(t, r.repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(r.repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, r.repo, "add", "app.txt")
	runPullGit(t, r.repo, "commit", "-m", "first")
	runPullGit(t, r.repo, "branch", "spare")
	r.rt = dialRuntime(t, n, paseoWorkspacesHello())
	r.rt.answer = func(method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		switch method {
		case "workspace.prepare":
			return map[string]any{"checkouts": r.trees}, nil
		case "workspace.create":
			r.creates.Add(1)
			branch, name := str(p["branch"]), str(p["name"])
			if branch == "" {
				branch = fmt.Sprintf("generated-%d", r.creates.Load())
			}
			if name == "" {
				name = branch
			}
			dest := filepath.Join(r.trees, name)
			args := []string{"worktree", "add", "--", dest, branch}
			if p["create_branch"] == true {
				args = []string{"worktree", "add", "-b", branch, "--", dest, str(p["base"])}
			}
			if err := os.MkdirAll(r.trees, 0o755); err != nil {
				return nil, err
			}
			if _, err := git(context.Background(), str(p["cwd"]), args...); err != nil {
				return nil, err
			}
			return map[string]any{"workspace": map[string]any{"workspace_id": fmt.Sprintf("wks_new%d", r.creates.Load()), "title": branch,
				"cwd": dest, "kind": "worktree", "branch": branch, "space_id": "prj_1", "space_name": "proj", "repo_root": r.repo, "owned": true}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	r.mainWorkspace = map[string]any{"workspace_id": "wks_main", "title": "main", "cwd": r.repo, "kind": "checkout", "branch": "main",
		"space_id": "prj_1", "space_name": "proj", "repo_root": r.repo}
	_ = r.rt.peer.Notify("runtime.workspaces", map[string]any{"workspaces": []any{r.mainWorkspace}})
	waitFor(t, "the runtime's workspaces", func() bool { return n.isRuntimeWorkspace("wks_main") })
	return r
}

// The agent a hello names decides, not the runtime id it is hosted under: a Cursor in Antigravity Desktop has its model
// kept and said again, and its stops are marked as that host's are, until a message of its own.
func TestNamedAgentOutranksItsHostsRuntimeID(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = agyDesktopRuntimeID, "Antigravity", "cursor", cursorAgent
	caps := hello["caps"].(map[string]any)
	caps["model"], caps["modes"], caps["queue_send_now"] = true, true, true
	host := dialRuntime(t, n, hello)
	const id = "cursor-rt-hosted"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: cursorAgent, Cwd: "/tmp/proj", Model: "m1"})
	setRuntimeAnswer(host, func(method string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "model": "m2"}, nil
	})
	conn := n.runtimes.Ready()[0]
	if !conn.Traits().StopMarks {
		t.Error("the host's stops are no longer marked")
	}
	if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.modes", json.RawMessage(`{"session_id":"`+id+`","model":"m2"}`)); !handled || err != nil {
		t.Fatalf("session.modes = handled=%v err=%v", handled, err)
	}
	if st, _ := recordtest.Get(n.state, id); st.Model != "m2" {
		t.Errorf("model kept = %q, want m2", st.Model)
	}
	if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.send", json.RawMessage(`{"session_id":"`+id+`","text":"hi","origin_known":true}`)); !handled || err != nil {
		t.Fatalf("session.send = handled=%v err=%v", handled, err)
	}
	if sent := host.got("session.send"); len(sent) != 1 || !strings.Contains(string(sent[0]), `"m2"`) {
		t.Errorf("the message does not say the kept model: %s", sent)
	}
	n.agyStopped = map[string]agyStop{agyTestID: agy.NewStopMark(agyTestRow, time.Now())}
	if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.queue.send_now", json.RawMessage(`{"session_id":"agy-`+agyTestID+`"}`)); !handled || err != nil {
		t.Fatalf("session.queue.send_now = handled=%v err=%v", handled, err)
	}
	if len(n.agyStopped) != 1 {
		t.Error("Send now ended a stop mark, which only Antigravity's own does")
	}
}

// A connection replaced while it answers a model change must not write over what its replacement kept since.
func TestReplacedConnectionsLateModelIsNotKept(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "cursor-cli", "Cursor CLI", "cursor", cursorAgent
	hello["instance"] = "cursor-late-inst"
	hello["caps"].(map[string]any)["model"], hello["caps"].(map[string]any)["modes"] = true, true
	host := dialRuntime(t, n, hello)
	const id = "cursor-rt-late"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: cursorAgent, Cwd: "/tmp/proj", Model: "m1"})
	conn := n.runtimes.Ready()[0]
	setRuntimeAnswer(host, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			// Replace conn with a newer connection of the same runtime before returning the late answer.
			linkRuntime(t, n.runtimes, nil, 0, conn.Facts().Hello())
			n.state.RecordRuntimeModelEffort(id, modelswitch.RuntimeModelChange(cursorAgent, "newer", "", "newer", ""))
		}
		return map[string]any{"ok": true, "model": "late"}, nil
	})
	_, _, _ = n.runtimeHandle(t.Context(), conn, "session.modes", json.RawMessage(`{"session_id":"`+id+`","model":"late"}`))
	if got := len(host.got("session.modes")); got != 1 {
		t.Fatalf("the old connection was asked %d times, want once", got)
	}
	if st, _ := recordtest.Get(n.state, id); st.Model != "newer" {
		t.Fatalf("model kept = %q, want the replacement's", st.Model)
	}
}

func TestAutoDegradedEndToEnd(t *testing.T) {
	t.Run("assistant start auto degraded vs native bypass and mode clear", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		hello := assistantRuntimeHello()
		hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "agy", "Antigravity", "agy", "agy"
		hello["caps"].(map[string]any)["modes"] = true
		host := dialRuntime(t, n, hello)
		cwd := identity.AssistantDir(n.home)
		nextID := "agy-degraded-1"
		host.answer = func(method string, params json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				return map[string]any{"session": map[string]any{
					"session_id": nextID, "cwd": cwd, "status": "idle", "agent": "agy",
					"permission_mode": proto.ModeBypass,
					"capabilities": map[string]any{
						"rewind":           false,
						"permission_modes": []string{proto.ModeDefault, "acceptEdits", proto.ModePlan, proto.ModeBypass},
					},
				}}, nil
			case "session.modes":
				var p struct {
					PermissionMode string `json:"permission_mode"`
				}
				_ = json.Unmarshal(params, &p)
				if p.PermissionMode == "auto" {
					return map[string]any{"permission_mode": proto.ModeBypass}, nil
				}
				return map[string]any{"permission_mode": p.PermissionMode}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}

		// 1. Explicit "auto" degraded to bypassPermissions sets AutoDegraded=true and persists it.
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd": cwd, "launcher": "agy", "text": "hello",
			"permission_mode": "auto", "permission_mode_explicit": true,
		}); err != nil {
			t.Fatalf("assistant.send(auto): %v", err)
		}
		if !n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("expected autoDegradedOf=true after auto start degraded to bypass")
		}
		if st, _ := recordtest.Get(n.state, "agy-degraded-1"); !st.AutoDegraded {
			t.Fatalf("expected persisted st.AutoDegraded=true, got %+v", st)
		}

		// 2. Native/explicit bypassPermissions start keeps AutoDegraded=false.
		nextID = "agy-native-bypass-1"
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd": cwd, "launcher": "agy", "text": "hello",
			"permission_mode": proto.ModeBypass, "permission_mode_explicit": true,
		}); err != nil {
			t.Fatalf("assistant.send(bypass): %v", err)
		}
		if n.autoDegradedOf("agy-native-bypass-1") {
			t.Fatalf("native bypass start unexpectedly set auto_degraded=true")
		}
		if st, _ := recordtest.Get(n.state, "agy-native-bypass-1"); st.AutoDegraded {
			t.Fatalf("native bypass start persisted AutoDegraded=true: %+v", st)
		}

		// 3. Explicitly choosing bypassPermissions on the degraded session clears AutoDegraded.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": proto.ModeBypass,
		}); err != nil {
			t.Fatalf("session.modes(bypass): %v", err)
		}
		if n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("explicit bypassPermissions did not clear auto_degraded")
		}

		// 4. Re-requesting auto re-flags AutoDegraded; switching to default clears it.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": "auto",
		}); err != nil {
			t.Fatalf("session.modes(auto): %v", err)
		}
		if !n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("auto degradation via session.modes did not set auto_degraded")
		}
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("session.modes(default): %v", err)
		}
		if n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("switching to default did not clear auto_degraded")
		}
	})

	t.Run("external session non-fabrication", func(t *testing.T) {
		n, _ := runtimeNode(t)
		// External session without state record stays in-memory only (no fabricated personaStart).
		n.setAutoDegraded("agy-external-1", true)
		if !n.autoDegradedOf("agy-external-1") {
			t.Fatalf("in-memory auto_degraded not recorded")
		}
		if _, ok := n.state.PersonaStart("agy-external-1"); ok {
			t.Fatalf("setAutoDegraded fabricated personaStart for external session")
		}
	})

	t.Run("non-assistant runtime session.modes sets and clears auto_degraded", func(t *testing.T) {
		n, _ := runtimeNode(t)
		hello := assistantRuntimeHello()
		hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = agyRuntimeID, "Antigravity", "agy", agyAgent
		hello["caps"].(map[string]any)["modes"] = true
		host := dialRuntime(t, n, hello)
		recordtest.Put(n.state, "agy-rt-mode-1", recordtest.Row{Launcher: agyAgent, Cwd: "/tmp/proj", AppMode: proto.ModeDefault})
		host.answer = func(method string, params json.RawMessage) (any, error) {
			if method != "session.modes" {
				return map[string]any{"ok": true}, nil
			}
			var p struct {
				PermissionMode string `json:"permission_mode"`
			}
			_ = json.Unmarshal(params, &p)
			if p.PermissionMode == "auto" {
				return map[string]any{"permission_mode": proto.ModeBypass}, nil
			}
			return map[string]any{"permission_mode": p.PermissionMode}, nil
		}
		ready := n.runtimes.Ready()
		var conn *runtimeowner.Conn
		if len(ready) > 0 {
			conn = ready[0]
		}
		if conn == nil {
			t.Fatalf("runtime %q not registered", agyRuntimeID)
		}
		callModes := func(mode string) {
			b, _ := json.Marshal(map[string]any{"session_id": "agy-rt-mode-1", "permission_mode": mode})
			if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", b); !handled || err != nil {
				t.Fatalf("runtimeHandle session.modes(%q): handled=%v err=%v", mode, handled, err)
			}
		}
		callModes("auto")
		if !n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=true after runtime auto degrade")
		}
		callModes(proto.ModeBypass)
		if n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=false after explicit bypassPermissions")
		}
		callModes("auto")
		callModes(proto.ModeDefault)
		if n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=false after default")
		}
	})
}
