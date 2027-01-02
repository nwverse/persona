//go:build !node_shard || node_codex

package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The thinking effort of a Codex thread the phone drives through its app-server (codex_effort.go), against the
// synthetic app-server of codex_remote_test.go.

func joinPane(t *testing.T, n *Node) {
	t.Helper()
	n.codexPool.JoinPanes(context.Background(), n.codexPool.ObserveExits(&n.codexPanes))
	waitFor(t, "joined", func() bool {
		route, _ := n.codexPool.Route(remoteRaw, n.state, n.codexArgv)
		return route == codexdaemon.RouteAppServer
	})
}

func threadOf(c *codexdaemon.Remote, id string) codexdaemon.Thread {
	return c.LoadedThreads()[id]
}

// pendingOf is the choice kept for a session's next turn/start, as stored ("" none; not checked against a connection).
func pendingOf(n *Node, id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.settings.CodexPending(id); p != nil {
		_, effort := p.Values()
		return effort
	}
	return ""
}

// endTurn finishes the pane's running turn, so the phone's next message is a turn/start again.
func endTurn(t *testing.T, f *codexdriver.Server, c *codexdaemon.Remote) {
	t.Helper()
	turn := threadOf(c, remoteRaw).Turn()
	f.Push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": remoteRaw, "turn": map[string]any{"id": turn}}})
	waitFor(t, "the turn ends", func() bool { return threadOf(c, remoteRaw).Turn() == "" })
}

func paneSettings(t *testing.T) codexapptest.RemoteSettings {
	n, f, c := effortPane(t)
	return settingsFixture(t, n, f, c)
}

func externalSettings(t *testing.T, threads ...string) codexapptest.RemoteSettings {
	n := remoteTestNode(t)
	resetSettingsBook(n)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "one", threads...)
	return settingsFixture(t, n, f, c)
}

func settingsFixture(t *testing.T, n *Node, f *codexdriver.Server, c *codexdaemon.Remote) codexapptest.RemoteSettings {
	return codexapptest.RemoteSettings{
		ThreadID: remoteRaw, OtherID: remoteOther, Home: f.Home,
		JoinPane:     func(t *testing.T) { joinPane(t, n) },
		WriteRollout: func(t *testing.T) { writeRollout(t, n.home, remoteRaw, n.home, time.Now(), time.Now()) },
		Row:          func(t *testing.T, id string) proto.Session { return paneRow(t, n, id) },
		Rows:         n.codexSessions, SessionInfo: n.sessionInfo, SetModes: n.setModes, SendCodex: n.codexPool.Send,
		Register: func(thread string) string { return n.codexPool.Register(f.Home, thread, "") },
		Reconnect: func(t *testing.T) codexapptest.RemoteSettings {
			peer, remote := connectRemoteFixture(t, n, f.Home, "one", remoteRaw)
			return settingsFixture(t, n, peer, remote)
		},
		SetModel: func(ctx context.Context, id, model, mode, effort string) error {
			_, _, _, err := n.setModelAndModes(ctx, id, model, mode, effort, false, nil)
			return err
		},
		Request: func(t *testing.T, method string, params map[string]any) (map[string]any, error) {
			return request(t, n, method, params)
		},
		Send: func(ctx context.Context, id, text string) error {
			return n.sender().Send(ctx, id, text, nil, inputwire.SendOptions{})
		},
		Pending: func(id string) string { return pendingOf(n, id) },
		PendingOn: func(id, thread string) string {
			_, effort := n.settings.CodexLedger(&n.mu).CodexFor(id, c.Generation(), thread, nil).Values()
			return effort
		},
		Code: refusalCode, Wait: waitFor,
		Thread: func(id string) codexapptest.ThreadState {
			th := threadOf(c, id)
			return codexapptest.ThreadState{Model: th.Model(), Effort: th.Effort(), Turn: th.Turn()}
		},
		Join: c.Join, HasControl: func(id string) bool {
			owner, _, ok := n.codexPool.EffortThread(id)
			row := proto.Session{SessionID: id, Capabilities: &proto.SessionCapabilities{Send: true}}
			n.codexPool.SpeedRow(&row)
			return ok && owner == c && row.PermissionMode != ""
		},
		EndTurn: func(t *testing.T) { endTurn(t, f, c) }, Refresh: func() error {
			if len(c.LoadedThreads()) == 0 {
				waitWithin(t, 8*time.Second, "reloaded threads", func() bool { return len(c.LoadedThreads()) > 0 })
				return nil
			}
			return fixtureRefresh(c)
		}, LoadModels: func() { c = fixtureModelConnection(t, n, f, c) }, Close: func() { fixtureDisconnect(c) },
		Server: codexapptest.SettingsServer{
			Count: f.Count, Push: f.Push, Sent: f.Sent, ReplyCount: f.ReplyCount,
			Reject: func(method string, code int) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Reject, f.RejectCode, f.Drop = method, code, ""
			},
			Drop: func(method string) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Reject, f.Drop = "", method
			},
			Hangup: func(method string) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Hangup = method
			},
			Threads: func(ids []string) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Threads = ids
			},
			Catalog: func(models any, model, effort string) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Models, f.ThreadModel, f.ThreadEffort = models, model, effort
			},
			SetEffort: func(effort string) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.ThreadEffort = effort
			},
			SwitchModel: func(model string) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Reject, f.ThreadModel = "", model
			},
			Respond: func(response func(string, map[string]any) (any, bool)) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Response = response
			},
		},
	}
}

// Codex in a pane with no app-server (the terminal route) whose session no Codex 0.169 or later started has no /model
// to type (codex_terminal_modes.go) and says so; a compatible CLI keeps the old refusal. Neither offers efforts.
func TestCodexEffortRefusedOffTheAppServer(t *testing.T) {
	n := remoteTestNode(t)
	resetSettingsBook(n)
	codexID, traexID := "11111111-2222-3333-4444-555555555555", "66666666-7777-8888-9999-000000000000"
	writeRollout(t, n.home, codexID, n.home, time.Now(), time.Now())
	dir := filepath.Join(n.traexHome(), "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-01-01T00-00-00-"+traexID+".jsonl"), []byte(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"`+traexID+`"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedLiveAgent(n, codexID, host.Agent{Agent: "codex", PaneID: "w1:p1", AgentStatus: proto.StatusIdle})
	seedLiveAgent(n, traexID, host.Agent{Agent: traexAgent, PaneID: "w1:p2", AgentStatus: proto.StatusIdle})
	for _, id := range []string{codexID, traexID} {
		_, err := request(t, n, "session.modes", map[string]any{"session_id": id, "effort": "high"})
		if id == codexID && refusalCode(err) != proto.CodeModesCodexVersion {
			t.Errorf("%s: %v", id, err)
		}
		if id == traexID && (err == nil || !strings.Contains(err.Error(), "Codex / TRAE CLI 的会话不支持")) {
			t.Errorf("%s: %v", id, err)
		}
		if s := paneRow(t, n, id); len(s.Efforts) != 0 {
			t.Errorf("%s offers efforts: %v", id, s.Efforts)
		}
	}
}

func TestCodexEffortOnAJoinedPane(t *testing.T) {
	codexapptest.CheckEffortOnAJoinedPane(t, paneSettings(t))
}

func TestCodexEffortPendingGoesWithTheNextTurn(t *testing.T) {
	codexapptest.CheckEffortPendingGoesWithTheNextTurn(t, paneSettings(t))
}

func TestCodexEffortFailuresKeepNothing(t *testing.T) {
	codexapptest.CheckEffortFailuresKeepNothing(t, paneSettings(t))
}

func TestCodexEffortPendingStaysWithItsConnection(t *testing.T) {
	codexapptest.CheckEffortPendingStaysWithItsConnection(t, externalSettings(t, remoteRaw))
}

func TestCodexEffortFollowsTheModel(t *testing.T) {
	codexapptest.CheckEffortFollowsTheModel(t, externalSettings(t, remoteRaw))
}

func TestCodexAppServerModelSwitchAndPendingFallback(t *testing.T) {
	codexapptest.CheckAppServerModelSwitchAndPendingFallback(t, paneSettings(t))
}

func TestCodexAppServerPendingNoEffortModelClearsThreadEffort(t *testing.T) {
	codexapptest.CheckAppServerPendingNoEffortModelClearsThreadEffort(t, paneSettings(t))
}

// TestCodexDefaultConfirmationKeepsNewMode: a default confirmation after another mode wins writes nothing. The normal
// bypass->default confirmation and write count are covered by codexapptest.CheckAgentPermissionRoundTrip.
func TestCodexDefaultConfirmationKeepsNewMode(t *testing.T) {
	n, f, c := effortPane(t)
	h := settingsFixture(t, n, f, c)
	seen := make(chan map[string]any, 1)
	release := make(chan struct{})
	elevated := 0
	h.Server.Respond(func(method string, p map[string]any) (any, bool) {
		switch method {
		case "configRequirements/read":
			return map[string]any{"requirements": nil}, true
		case "thread/resume":
			return map[string]any{"thread": map[string]any{"id": p["threadId"]}, "model": "first", "reasoningEffort": "low",
				"approvalPolicy": "on-request", "approvalsReviewer": "user",
				"sandbox": map[string]any{"type": "workspaceWrite", "networkAccess": false, "writableRoots": []string{n.home}, "excludeSlashTmp": true, "excludeTmpdirEnvVar": true}}, true
		case "thread/settings/update":
			if _, ok := p["approvalPolicy"].(string); !ok {
				return map[string]any{}, true
			}
			if elevated++; elevated != 2 {
				f.Push(map[string]any{"method": "thread/settings/updated", "params": map[string]any{
					"threadId": p["threadId"], "threadSettings": map[string]any{"model": "first", "reasoningEffort": "low",
						"approvalPolicy": p["approvalPolicy"], "approvalsReviewer": "user", "sandboxPolicy": p["sandboxPolicy"]}}})
				return map[string]any{}, true
			}
			seen <- p
			<-release
			return map[string]any{}, true
		}
		return nil, false
	})
	mustNoErr(t, h.Join(t.Context(), remoteRaw, true))
	h.Wait(t, "native control", func() bool { return h.HasControl(remoteRaw) })
	// Put the native thread in bypass first so the later default change is a real transition.
	_, err := n.codexPool.SetSettings(t.Context(), remoteRaw, c, threadOf(c, remoteRaw), "", proto.ModeBypass, "")
	mustNoErr(t, err)
	recordtest.Put(n.state, remoteRaw, recordtest.Row{Launcher: "codex", Cwd: n.home, Pane: "w1:p1", AppMode: proto.ModeBypass, AppModeExplicit: true})
	writes := 0
	recordtest.OnSave(n.state, func(string, recordtest.Row) { writes++ })
	done := make(chan error, 1)
	go func() {
		_, err := n.codexPool.SetSettings(t.Context(), remoteRaw, c, threadOf(c, remoteRaw), "", proto.ModeDefault, "")
		done <- err
	}()
	var params map[string]any
	select {
	case params = <-seen:
	case <-time.After(5 * time.Second):
		t.Fatal("permission update not sent")
	}
	n.writeModes(remoteRaw, "", "acceptEdits", "", false, false)
	f.Push(map[string]any{"method": "thread/settings/updated", "params": map[string]any{
		"threadId": remoteRaw, "threadSettings": map[string]any{"model": "first", "reasoningEffort": "low",
			"approvalPolicy": params["approvalPolicy"], "approvalsReviewer": "user", "sandboxPolicy": params["sandboxPolicy"]}}})
	close(release)
	mustNoErr(t, <-done) // confirmed, so it is the record that keeps the newer mode
	if st, _ := recordtest.Get(n.state, remoteRaw); st.AppMode != "acceptEdits" || writes != 1 {
		t.Fatalf("want the newer mode and its one write, got %q after %d", st.AppMode, writes)
	}
	for _, mode := range []string{proto.ModeBypass, proto.ModeDefault} { // with no newer mode the confirmed default is recorded
		recordtest.Put(n.state, remoteRaw, recordtest.Row{Launcher: "codex", Cwd: n.home, Pane: "w1:p1", AppMode: proto.ModeBypass, AppModeExplicit: true})
		_, err := n.codexPool.SetSettings(t.Context(), remoteRaw, c, threadOf(c, remoteRaw), "", mode, "")
		mustNoErr(t, err)
	}
	if st, _ := recordtest.Get(n.state, remoteRaw); st.AppMode != proto.ModeDefault {
		t.Fatalf("confirmed default not recorded: %q", st.AppMode)
	}
}

func fixtureModelConnection(t *testing.T, n *Node, f *codexdriver.Server, c *codexdaemon.Remote) *codexdaemon.Remote {
	t.Helper()
	spec := c.Spec()
	fixtureDisconnect(c)
	waitFor(t, "previous connection retired", func() bool { return fixtureRemote(n, spec.ID) != c })
	next := connectFixtureEndpoint(t, n, spec.Home, spec.ID, spec.Endpoint)
	f.Mu.Lock()
	model := f.ThreadModel
	f.Mu.Unlock()
	waitFor(t, "model catalog", func() bool { return !slices.Equal(next.Efforts(model), codex.EffortLevels) })
	return next
}
