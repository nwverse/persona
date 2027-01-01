//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover/codexhandoff"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/codexdriver"
)

var (
	_ host.Host     = (*fakeTakeoverLauncherHost)(nil)
	_ host.Launcher = (*fakeTakeoverLauncherHost)(nil)
)

func codexEventAt(kind string, at time.Time) string {
	b, _ := json.Marshal(map[string]any{
		"timestamp": at.UTC().Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload":   map[string]any{"type": kind},
	})
	return string(b)
}

func requireCodexSession(t *testing.T, list []proto.Session, id string) proto.Session {
	t.Helper()
	s, ok := byID(list)[id]
	if !ok {
		t.Fatalf("missing session %s", id)
	}
	if s.Capabilities == nil {
		t.Fatalf("session %s has nil Capabilities: %+v", id, s)
	}
	return s
}

func TestCodexHeldOpenTurnDegradesWhenStalled(t *testing.T) {
	cases := []struct {
		name       string
		age        time.Duration
		endpoint   string
		holder     string
		touchNow   bool
		wantStatus string
		wantReason string
	}{
		{
			name:       "cli recent open turn stays working",
			age:        2 * time.Minute,
			endpoint:   "",
			holder:     codexHolderCLI,
			wantStatus: proto.StatusWorking,
			wantReason: codexHolderCLI + " 正在运行，但未提供共享入口；只能同步本地历史",
		},
		{
			name:       "cli stalled 19h46m degrades to unknown with stalled reason",
			age:        19*time.Hour + 46*time.Minute,
			endpoint:   "",
			holder:     codexHolderCLI,
			wantStatus: proto.StatusUnknown,
			wantReason: i18n.T(i18n.Default, "codex-history.stalled_turn", i18n.Args{"holder": codexHolderCLI}),
		},
		{
			name:       "stdio app-server stalled past threshold degrades to unknown",
			age:        codexHeldWorkingStale + 2*time.Minute,
			endpoint:   "stdio://",
			holder:     codexHolderAppServer,
			wantStatus: proto.StatusUnknown,
			wantReason: i18n.T(i18n.Default, "codex-history.stalled_turn", i18n.Args{"holder": codexHolderAppServer}),
		},
		{
			name:       "old task_started with recent mtime stays working",
			age:        3 * time.Hour,
			endpoint:   "",
			holder:     codexHolderCLI,
			touchNow:   true,
			wantStatus: proto.StatusWorking,
			wantReason: codexHolderCLI + " 正在运行，但未提供共享入口；只能同步本地历史",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			home := t.TempDir()
			cwd := t.TempDir()
			at := time.Now().Add(-tc.age)
			path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", at, codexEventAt("task_started", at))
			if tc.touchNow {
				now := time.Now()
				if err := os.Chtimes(path, now, now); err != nil {
					t.Fatal(err)
				}
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			setProcesses(n, func() []codexdiscovery.Process {
				return []codexdiscovery.Process{{PID: os.Getpid(), Home: home, Endpoint: tc.endpoint}}
			})
			n.codexPool.Discover()
			id := n.codexPool.Register(home, remoteRaw, path)
			s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
			if s.Status != tc.wantStatus || s.ReadOnlyReason != tc.wantReason || s.Capabilities.Send {
				t.Fatalf("status=%q reason=%q send=%v, want status=%q reason=%q",
					s.Status, s.ReadOnlyReason, s.Capabilities.Send, tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func TestCodexHeldSharedAppServerSurfacesConnectionReason(t *testing.T) {
	t.Run("unreachable ws endpoint", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		cwd := t.TempDir()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		endpoint := "ws://" + addr

		at := time.Now().Add(-time.Minute)
		path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", at, codexEventAt("task_started", at), codexEventAt("task_complete", at))
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		setProcesses(n, func() []codexdiscovery.Process {
			return []codexdiscovery.Process{{PID: os.Getpid(), Home: home, Endpoint: endpoint}}
		})
		n.codexPool.Discover()
		n.codexPool.AttachServers(t.Context(), []proto.CodexServer{{ID: "srv-unreachable", Home: canonicalCodexHome(home, n.home), Endpoint: endpoint}})
		waitFor(t, "unreachable diagnostic recorded", func() bool {

			return n.codexPool.SharedReadOnlyReason(home, endpoint) == i18n.T(i18n.Default, "codex-history.shared_unreachable")
		})
		id := n.codexPool.Register(home, remoteRaw, path)
		s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
		want := i18n.T(i18n.Default, "codex-history.shared_unreachable")
		if s.ReadOnlyReason != want {
			t.Fatalf("ReadOnlyReason = %q, want %q", s.ReadOnlyReason, want)
		}
	})

	t.Run("home mismatch on initialize", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		otherHome := t.TempDir()
		cwd := t.TempDir()
		fix := &codexdriver.Server{Home: otherHome}
		srv := httptest.NewServer(http.HandlerFunc(fix.Serve))
		defer srv.Close()
		endpoint := "ws" + strings.TrimPrefix(srv.URL, "http")

		at := time.Now().Add(-time.Minute)
		path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", at, codexEventAt("task_started", at), codexEventAt("task_complete", at))
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		setProcesses(n, func() []codexdiscovery.Process {
			return []codexdiscovery.Process{{PID: os.Getpid(), Home: home, Endpoint: endpoint}}
		})
		n.codexPool.Discover()
		n.codexPool.AttachServers(t.Context(), []proto.CodexServer{{ID: "srv-mismatch", Home: canonicalCodexHome(home, n.home), Endpoint: endpoint}})
		waitFor(t, "home mismatch diagnostic recorded", func() bool {

			return n.codexPool.SharedReadOnlyReason(home, endpoint) == i18n.T(i18n.Default, "codex-history.shared_home_mismatch")
		})
		id := n.codexPool.Register(home, remoteRaw, path)
		s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
		want := i18n.T(i18n.Default, "codex-history.shared_home_mismatch")
		if s.ReadOnlyReason != want {
			t.Fatalf("ReadOnlyReason = %q, want %q", s.ReadOnlyReason, want)
		}
	})

	t.Run("invalid missing unix socket", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		cwd := t.TempDir()

		at := time.Now().Add(-time.Minute)
		path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", at, codexEventAt("task_started", at), codexEventAt("task_complete", at))
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		setProcesses(n, func() []codexdiscovery.Process {
			return []codexdiscovery.Process{{PID: os.Getpid(), Home: home, Endpoint: "unix://"}}
		})
		n.codexPool.Discover()
		id := n.codexPool.Register(home, remoteRaw, path)
		s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
		want := i18n.T(i18n.Default, "codex-history.shared_endpoint_invalid")
		wantEP := codexhome.ResolvedEndpoint(canonicalCodexHome(home, n.home), "unix://", codexhome.ControlEndpoint(canonicalCodexHome(home, n.home)))

		_, _, _, _, _, endpoints := n.codexPool.ListSnapshot(n.codexPool.Inventory())
		gotEP := endpoints[id]

		if s.ReadOnlyReason != want || gotEP != wantEP {
			t.Fatalf("ReadOnlyReason = %q (want %q), endpoint=%q (want %q)", s.ReadOnlyReason, want, gotEP, wantEP)
		}
	})

	t.Run("connected shared app-server without thread loaded", func(t *testing.T) {
		n := remoteTestNode(t)
		home := t.TempDir()
		cwd := t.TempDir()
		_, remote := connectRemoteFixture(t, n, home, "srv-ready")
		at := time.Now().Add(-time.Minute)
		path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", at, codexEventAt("task_started", at), codexEventAt("task_complete", at))
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		setProcesses(n, func() []codexdiscovery.Process {
			return []codexdiscovery.Process{{PID: os.Getpid(), Home: home, Endpoint: remote.Spec().Endpoint}}
		})
		n.codexPool.Discover()
		id := n.codexPool.Register(home, remoteRaw, path)
		s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
		want := i18n.T(i18n.Default, "codex-history.shared_not_loaded")
		if s.ReadOnlyReason != want {
			t.Fatalf("ReadOnlyReason = %q, want %q", s.ReadOnlyReason, want)
		}
	})
}

// The takeover's terminal goes to the start's host, Orca too since #17044 (it resumes a Codex thread as herdr does),
// else the first other terminal host of the set; a runtime engine is never one.
func TestCodexTakeoverHostSelectsAvailableLauncher(t *testing.T) {
	for _, tc := range []struct {
		name           string
		hosts          []string
		def            string
		wantKind       string
		wantCanResume  bool
		wantCapability bool
	}{
		{"orca default takes it over in orca", []string{proto.EngineOrca, proto.EngineHerdrCore}, proto.EngineOrca, host.Orca, true, true},
		{"herdr-core default takes it over in herdr-core", []string{proto.EngineOrca, proto.EngineHerdrCore}, proto.EngineHerdrCore, host.HerdrCore, true, true},
		{"orca default with tern takes it over in orca", []string{proto.EngineOrca, proto.EngineTern}, proto.EngineOrca, host.Orca, true, true},
		{"paseo default falls back to herdr-core", []string{proto.EnginePaseo, proto.EngineHerdrCore}, proto.EnginePaseo, host.HerdrCore, true, true},
		{"paseo default falls back to orca", []string{proto.EnginePaseo, proto.EngineOrca}, proto.EnginePaseo, host.Orca, true, true},
		{"orca alone takes it over in orca", []string{proto.EngineOrca}, proto.EngineOrca, host.Orca, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			var regs []host.Host
			for _, k := range tc.hosts {
				if proto.RuntimeEngine(k) {
					continue
				}
				regs = append(regs, &fakeTakeoverLauncherHost{kind: k})
			}
			n.hosts = host.NewRegistry(regs...)
			choice := proto.EngineChoice{Hosts: tc.hosts, Default: tc.def}
			n.eng.mu.Lock()
			n.eng.set = &choice
			n.eng.name = proto.LegacyEngine(choice)
			n.eng.mu.Unlock()

			gotCtx, err := n.takeoverHost(context.Background())
			if tc.wantKind != "" {
				if err != nil || n.StartKind(gotCtx) != tc.wantKind {
					t.Fatalf("takeoverHost = (%q, %v), want %q", n.StartKind(gotCtx), err, tc.wantKind)
				}
			} else if err == nil {
				t.Fatalf("expected error from takeoverHost, got %q", n.StartKind(gotCtx))
			}

			cwd := t.TempDir()
			path := writeCodexTestRollout(t, n.codexHome(), startThread, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
			id := n.codexPool.Register(n.codexHome(), startThread, path)
			s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
			if (s.Capabilities.Takeover != nil) != tc.wantCapability {
				t.Fatalf("takeover cap = %+v, want present=%v", s.Capabilities.Takeover, tc.wantCapability)
			}
			if s.Capabilities.Takeover != nil && s.Capabilities.Takeover.CanResume != tc.wantCanResume {
				t.Fatalf("CanResume = %v, want %v (%+v)", s.Capabilities.Takeover.CanResume, tc.wantCanResume, s.Capabilities.Takeover)
			}
		})
	}
}

func TestCodexTakeoverColdActivatesOnSharedRemoteWithoutTerminalEngine(t *testing.T) {
	n := remoteTestNode(t) // no terminal hosts at all
	home := n.codexHome()
	cwd := t.TempDir()
	path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
	id := n.codexPool.Register(home, remoteRaw, path)

	f, remote := connectRemoteFixture(t, n, home, "shared-cold")
	f.Mu.Lock()
	f.Response = func(method string, p map[string]any) (any, bool) {
		if method == "thread/resume" {
			tid, _ := p["threadId"].(string)
			f.Mu.Lock()
			if !slices.Contains(f.Threads, tid) {
				f.Threads = append(f.Threads, tid)
			}
			f.Mu.Unlock()
			return map[string]any{
				"thread": map[string]any{
					"id":     tid,
					"name":   "Cold Resumed Thread",
					"cwd":    cwd,
					"path":   path,
					"status": map[string]any{"type": "idle"},
				},
			}, true
		}
		return nil, false
	}
	f.Mu.Unlock()
	n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
	n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

	s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
	if s.Capabilities.Takeover == nil || !s.Capabilities.Takeover.CanResume || s.Capabilities.Takeover.Running {
		t.Fatalf("expected cold-activatable takeover cap, got %+v", s.Capabilities.Takeover)
	}
	plan, err := n.handoff().Prepare(context.Background(), id)
	if err != nil || !plan.CanResume || plan.Running {
		t.Fatalf("prepare = (%+v, %v)", plan, err)
	}
	activated, err := n.handoff().Commit(context.Background(), id, plan.Token, false)
	if err != nil {
		t.Fatalf("commit cold activation failed: %v", err)
	}
	if activated.SessionID != id || activated.SourceKind != "codex_app_server" || activated.SourceInstanceID != remote.Spec().ID || !activated.Capabilities.Send || !activated.Attached || activated.ReadOnlyReason != "" {
		t.Fatalf("activated session = %+v, caps = %+v", activated, activated.Capabilities)
	}
	if f.Count("thread/resume") != 1 {
		t.Fatalf("thread/resume calls = %d, want 1", f.Count("thread/resume"))
	}
}

// A stopped thread a connected shared app-server has not loaded is read-only like any stopped Agent (#4754, #17809): a
// message to it is refused and loads nothing there; the explicit takeover above is what activates it.
func TestSendCodexDoesNotColdResumeOnSharedRemote(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	path := writeCodexTestRollout(t, home, remoteRaw, t.TempDir(), "codex-tui", "cli", time.Now())
	id := n.codexPool.Register(home, remoteRaw, path)
	f, _ := connectRemoteFixture(t, n, home, "shared-cold")
	row := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
	if row.Capabilities.Send || row.Capabilities.Takeover == nil || !row.Capabilities.Takeover.CanResume {
		t.Fatalf("cold history should be read-only with its takeover offered: %+v (%+v)", row.Capabilities, row.Capabilities.Takeover)
	}
	err := n.sender().Send(t.Context(), id, "continue", nil, inputwire.SendOptions{})
	if refusalCode(err) == "" || f.Count("thread/resume") != 0 || f.Count("turn/start") != 0 {
		t.Fatalf("send = %v, resumes = %v, turns = %v", err, f.Sent("thread/resume"), f.Sent("turn/start"))
	}
}

func TestCodexTakeoverColdActivateMapsWriterConflictAndEncryptedFailure(t *testing.T) {
	t.Run("active writer conflict from app-server", func(t *testing.T) {
		n := remoteTestNode(t)
		home := n.codexHome()
		cwd := t.TempDir()
		path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
		id := n.codexPool.Register(home, remoteRaw, path)
		f, _ := connectRemoteFixture(t, n, home, "shared-conflict")
		f.Mu.Lock()
		f.Reject = "thread/resume"
		f.RejectCode = -32600
		f.RejectMessage = "thread already has an active writer"
		f.Mu.Unlock()
		n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
		n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

		plan, err := n.handoff().Prepare(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.handoff().Commit(context.Background(), id, plan.Token, false); refusalCode(err) != "codex_takeover_writer_busy" {
			t.Fatalf("writer conflict err = %v, want codex_takeover_writer_busy", err)
		}
	})

	t.Run("encrypted context refusal marks continue-only", func(t *testing.T) {
		n := remoteTestNode(t)
		home := n.codexHome()
		cwd := t.TempDir()
		path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
		id := n.codexPool.Register(home, remoteRaw, path)
		f, _ := connectRemoteFixture(t, n, home, "shared-encrypted")
		f.Mu.Lock()
		f.Reject = "thread/resume"
		f.RejectCode = -32000
		f.RejectMessage = "invalid_encrypted_content: unable to decrypt"
		f.Mu.Unlock()
		n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
		n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

		plan, err := n.handoff().Prepare(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.handoff().Commit(context.Background(), id, plan.Token, false); refusalCode(err) != "codex_takeover_continue_only" {
			t.Fatalf("encrypted failure err = %v, want codex_takeover_continue_only", err)
		}
		s := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
		if s.Capabilities.Takeover == nil || s.Capabilities.Takeover.CanResume || s.Capabilities.Takeover.Reason != "encrypted_context" {
			t.Fatalf("post-failure cap = %+v", s.Capabilities.Takeover)
		}
	})
}

func TestCodexTakeoverSupportsNonDefaultCodexHome(t *testing.T) {
	t.Run("terminal takeover passes CODEX_HOME and raw thread id", func(t *testing.T) {
		n, f, cwd := codexHistoryNode(t)
		altHome := t.TempDir()
		rawThread := remoteOther
		path := writeCodexTestRollout(t, altHome, rawThread, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
		id := n.codexPool.Register(altHome, rawThread, path)
		if id == rawThread || !strings.HasPrefix(id, "c0de-") {
			t.Fatalf("expected opaque non-default id, got %q", id)
		}
		listSessions(t, n)
		file := resumeFile(f, cwd)
		f.setScreen("w1:p2", cxReady)
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
				src, _ := n.codexPool.Source(id)

				fixtureOwner(t, n, src.Home(), "takeover-alt", rawThread, true)

			}
		})
		n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
		n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}
		n.writerSystem = sharedFixture{n.handoff().OS, func(context.Context, codexdaemon.Source) ([]string, error) {
			return []string{"codex", "--remote", "unix:///shared/alt.sock"}, nil
		}}

		s := requireCodexSession(t, listSessions(t, n), id)
		if s.Capabilities.Takeover == nil || !s.Capabilities.Takeover.CanResume {
			t.Fatalf("non-default home takeover cap = %+v", s.Capabilities.Takeover)
		}
		plan, err := n.handoff().Prepare(context.Background(), id)
		if err != nil || !plan.CanResume {
			t.Fatalf("prepare = (%+v, %v)", plan, err)
		}
		resumed, err := n.handoff().Commit(context.Background(), id, plan.Token, false)
		if err != nil {
			t.Fatal(err)
		}
		if resumed.SessionID != id {
			t.Fatalf("resumed SessionID = %q, want %q", resumed.SessionID, id)
		}
		canonicalAlt := canonicalCodexHome(altHome, n.home)
		wantArgv := []string{"CODEX_HOME=" + canonicalAlt, "codex", "--remote", "unix:///shared/alt.sock", "-C", cwd, "resume", rawThread}
		if !slices.Equal(file().Argv, wantArgv) {
			t.Fatalf("argv = %v, want %v", file().Argv, wantArgv)
		}
	})

	t.Run("shared remote cold activation on non-default home uses raw thread id", func(t *testing.T) {
		n := remoteTestNode(t)
		altHome := t.TempDir()
		cwd := t.TempDir()
		rawThread := remoteOther
		path := writeCodexTestRollout(t, altHome, rawThread, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
		id := n.codexPool.Register(altHome, rawThread, path)
		if !strings.HasPrefix(id, "c0de-") {
			t.Fatalf("expected opaque id, got %q", id)
		}
		f, _ := connectRemoteFixture(t, n, altHome, "shared-alt")
		var resumedRaw string
		f.Mu.Lock()
		f.Response = func(method string, p map[string]any) (any, bool) {
			if method == "thread/resume" {
				resumedRaw, _ = p["threadId"].(string)
				return map[string]any{"thread": map[string]any{"id": resumedRaw, "cwd": cwd, "path": path, "status": map[string]any{"type": "idle"}}}, true
			}
			return nil, false
		}
		f.Mu.Unlock()
		n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
		n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

		plan, err := n.handoff().Prepare(context.Background(), id)
		if err != nil || !plan.CanResume {
			t.Fatalf("prepare = (%+v, %v)", plan, err)
		}
		sess, err := n.handoff().Commit(context.Background(), id, plan.Token, false)
		if err != nil {
			t.Fatal(err)
		}
		if resumedRaw != rawThread || sess.SessionID != id || sess.SourceThreadID != rawThread || !sess.Capabilities.Send {
			t.Fatalf("resumedRaw=%q sess=%+v caps=%+v", resumedRaw, sess, sess.Capabilities)
		}
	})
}

func TestCodexTakeoverInteractiveAndDesktopViewOnlyOrigins(t *testing.T) {
	t.Run("interactive non-tui originator is eligible", func(t *testing.T) {
		n, _, cwd := codexHistoryNode(t)
		path := writeCodexTestRollout(t, n.codexHome(), remoteOther, cwd, "persona", "cli", time.Now().Add(-time.Minute))
		id := n.codexPool.Register(n.codexHome(), remoteOther, path)
		n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
		n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}
		s := requireCodexSession(t, listSessions(t, n), id)
		if s.Capabilities.Takeover == nil || !s.Capabilities.Takeover.CanResume {
			t.Fatalf("interactive originator cap = %+v", s.Capabilities.Takeover)
		}
		plan, err := n.handoff().Prepare(context.Background(), id)
		if err != nil || !plan.CanResume || plan.ContinuationPrompt == "" {
			t.Fatalf("prepare = (%+v, %v)", plan, err)
		}
	})

	checkDesktopViewOnly := func(t *testing.T, originator string, terminalWhenClosed bool) {
		n, _, cwd := codexHistoryNode(t)
		home := n.codexHome()
		if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["`+remoteOther+`"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-time.Minute)
		path := writeCodexTestRollout(t, home, remoteOther, cwd, originator, "vscode", at, codexEventAt("task_started", at), codexEventAt("task_complete", at))
		id := n.codexPool.Register(home, remoteOther, path)
		n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
		n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

		// The App's bundled stdio app-server keeps the App thread in continuation-only mode.
		desktopRunning := true
		setProcesses(n, func() []codexdiscovery.Process {
			if desktopRunning {
				return []codexdiscovery.Process{{PID: 999999, Home: home, Endpoint: "stdio://", Desktop: true}}
			}
			return nil
		})

		n.codexPool.Discover()

		s := requireCodexSession(t, listSessions(t, n), id)
		if s.Capabilities.Terminal {
			t.Fatal("running App offered ordinary terminal resume")
		}
		if takeover := s.Capabilities.Takeover; takeover == nil || takeover.CanResume || takeover.Reason != "app_running" || !takeover.AppOwned {
			t.Fatalf("running App takeover cap = %+v", takeover)
		}
		plan, err := n.handoff().Prepare(context.Background(), id)
		if err != nil || plan.CanResume || plan.Reason != "app_running" || plan.ContinuationPrompt == "" {
			t.Fatalf("running App prepare = (%+v, %v)", plan, err)
		}

		// Desktop closed, no writer lock, no conflict: CanResume becomes true.
		desktopRunning = false
		n.codexPool.Discover()
		s = requireCodexSession(t, listSessions(t, n), id)
		if s.Capabilities.Terminal != terminalWhenClosed {
			t.Fatalf("closed App terminal cap = %t, want %t", s.Capabilities.Terminal, terminalWhenClosed)
		}
		if takeover := s.Capabilities.Takeover; takeover == nil || !takeover.CanResume || !takeover.AppOwned {
			t.Fatalf("closed App takeover cap = %+v", takeover)
		}
		plan, err = n.handoff().Prepare(context.Background(), id)
		if err != nil || !plan.CanResume || !plan.AppOwned {
			t.Fatalf("closed App prepare = (%+v, %v)", plan, err)
		}

		// If desktop app starts between prepare and commit, commit must refuse writer_busy.
		desktopRunning = true
		if _, err := n.handoff().Commit(context.Background(), id, plan.Token, true); refusalCode(err) != "codex_takeover_writer_busy" {
			t.Fatalf("desktop started mid-takeover err = %v, want codex_takeover_writer_busy", err)
		}
	}
	t.Run("desktop origin respects the running App", func(t *testing.T) { checkDesktopViewOnly(t, "Codex Desktop", true) })
	t.Run("sidebar-confirmed shared origin respects the running App", func(t *testing.T) { checkDesktopViewOnly(t, "persona", false) })

	t.Run("exec, sdk, subagent, and guardian remain rejected", func(t *testing.T) {
		n, _, cwd := codexHistoryNode(t)
		for _, tc := range []struct {
			name, originator string
			source           any
		}{
			{"codex_exec", "codex_exec", "exec"},
			{"codex_sdk", "codex_sdk_ts", "cli"},
			{"subagent", "codex-tui", map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": startThread}}}},
			{"guardian", "codex-tui", map[string]any{"subagent": map[string]any{"other": "guardian"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tid := newUUID()
				path := writeCodexTestRollout(t, n.codexHome(), tid, cwd, tc.originator, tc.source, time.Now().Add(-time.Minute))
				id := n.codexPool.Register(n.codexHome(), tid, path)
				if _, err := n.handoff().Prepare(context.Background(), id); refusalCode(err) != "codex_takeover_unsupported" {
					t.Fatalf("%s accepted: %v", tc.name, err)
				}
			})
		}
	})
}

// TestCodexProcessArgsExtractsTerminalEnvs moved to
// agentexec/codex/codexdiscovery/terminal_envs_test.go with the ParseArgs rule
// (#33387, W10-1a3).

func TestCodexTakeoverColdResumeSurvivesConcurrentRefresh(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	cwd := t.TempDir()
	path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
	id := n.codexPool.Register(home, remoteRaw, path)

	readEntered := make(chan struct{})
	releaseRead := make(chan struct{})
	var mu sync.Mutex
	blockNextRead := false
	loaded := []string{remoteOther}
	var writeMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		send := func(v any) {
			b, _ := json.Marshal(v)
			writeMu.Lock()
			defer writeMu.Unlock()
			wctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			_ = c.Write(wctx, websocket.MessageText, b)
		}
		for {
			_, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var m agentexec.CodexMessage
			if json.Unmarshal(b, &m) != nil || len(m.ID) == 0 {
				continue
			}
			go func(m agentexec.CodexMessage) {
				var p map[string]any
				_ = json.Unmarshal(m.Params, &p)
				tid, _ := p["threadId"].(string)
				switch m.Method {
				case "initialize":
					send(map[string]any{"id": m.ID, "result": map[string]any{"codexHome": home}})
				case "thread/loaded/list":
					mu.Lock()
					ids := slices.Clone(loaded)
					mu.Unlock()
					send(map[string]any{"id": m.ID, "result": map[string]any{"data": ids}})
				case "thread/read":
					mu.Lock()
					shouldBlock := tid == remoteOther && blockNextRead
					if shouldBlock {
						blockNextRead = false
					}
					mu.Unlock()
					if shouldBlock {
						close(readEntered)
						<-releaseRead
					}
					send(map[string]any{"id": m.ID, "result": map[string]any{
						"thread": map[string]any{"id": tid, "name": "Other", "cwd": cwd, "status": map[string]any{"type": "idle"}},
					}})
				case "thread/resume":
					mu.Lock()
					if !slices.Contains(loaded, tid) {
						loaded = append(loaded, tid)
					}
					mu.Unlock()
					send(map[string]any{"id": m.ID, "result": map[string]any{
						"thread": map[string]any{"id": tid, "name": "Cold Resumed Thread", "cwd": cwd, "path": path, "status": map[string]any{"type": "idle"}},
					}})
				default:
					send(map[string]any{"id": m.ID, "result": map[string]any{}})
				}
			}(m)
		}
	}))
	t.Cleanup(srv.Close)

	remote := connectFixtureEndpoint(t, n, home, "shared-race", "ws"+strings.TrimPrefix(srv.URL, "http"))
	n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
	n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

	mu.Lock()
	blockNextRead = true
	mu.Unlock()
	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- fixtureRefresh(remote)
	}()
	<-readEntered

	plan, err := n.handoff().Prepare(context.Background(), id)
	if err != nil || !plan.CanResume {
		close(releaseRead)
		t.Fatalf("prepare = (%+v, %v)", plan, err)
	}
	activated, err := n.handoff().Commit(context.Background(), id, plan.Token, false)
	if err != nil {
		close(releaseRead)
		t.Fatalf("commit cold activation failed: %v", err)
	}
	close(releaseRead)
	if err := <-refreshDone; err != nil {
		t.Fatalf("concurrent refresh failed: %v", err)
	}

	owner, thread, err := n.codexPool.Owner(id)
	if err != nil || owner != remote || !thread.Joined() || !activated.Capabilities.Send {
		t.Fatalf("cold-resumed thread lost after concurrent refresh: owner=%v thread=%+v err=%v", owner, thread, err)
	}
}

func TestCodexTakeoverColdResumeReceivesImmediateApprovalRequest(t *testing.T) {
	n := remoteTestNode(t)
	hub := withFakeHub(t, n)
	home := n.codexHome()
	cwd := t.TempDir()
	path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
	id := n.codexPool.Register(home, remoteRaw, path)

	f, _ := connectRemoteFixture(t, n, home, "shared-ask")
	f.Mu.Lock()
	f.ResumeRequest = true
	f.Mu.Unlock()
	n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
	n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

	plan, err := n.handoff().Prepare(context.Background(), id)
	if err != nil || !plan.CanResume {
		t.Fatalf("prepare = (%+v, %v)", plan, err)
	}
	if _, err := n.handoff().Commit(context.Background(), id, plan.Token, false); err != nil {
		t.Fatalf("commit cold activation failed: %v", err)
	}
	waitFor(t, "immediate approval request delivered on cold resume", func() bool {
		return f.ReplyCount() == 1 && len(hub.interactions()) == 1
	})
}

func TestCodexTakeoverRowReusesListPassDesktopProbe(t *testing.T) {
	n, _, cwd := codexHistoryNode(t)
	home := n.codexHome()
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["`+remoteOther+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute)
	path := writeCodexTestRollout(t, home, remoteOther, cwd, "Codex Desktop", "vscode", at, codexEventAt("task_started", at), codexEventAt("task_complete", at))
	id := n.codexPool.Register(home, remoteOther, path)
	src, _ := n.codexPool.Source(id)
	n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
	n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

	// A bus seen by the list pass still reports app_running even though a fresh probe would find no live socket.
	pass := newListRound()
	pass.codex.desktop[src.Home()] = true
	got := n.handoff().Row(id, src, codexhandoff.Turn{}, false, n.inspectRound(pass.codexFacts()))
	if got == nil || got.CanResume || got.Reason != "app_running" || !got.AppOwned {
		t.Fatalf("pass-cached desktop probe was bypassed: got %+v", got)
	}

	// prepareCodexTakeover always performs a fresh live probe (sees no bus) and permits idle activation.
	plan, err := n.handoff().Prepare(context.Background(), id)
	if err != nil || !plan.CanResume {
		t.Fatalf("prepare should perform live desktop probe, got (%+v, %v)", plan, err)
	}
}

func TestCodexTakeoverColdResumeRollbackNotResurrectedByConcurrentRefresh(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	cwd := t.TempDir()
	path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
	id := n.codexPool.Register(home, remoteRaw, path)

	resumeEntered := make(chan struct{})
	releaseResume := make(chan struct{})
	readEntered := make(chan struct{})
	releaseRead := make(chan struct{})
	var mu sync.Mutex
	loaded := []string{}
	blockRead := false
	var writeMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		send := func(v any) {
			b, _ := json.Marshal(v)
			writeMu.Lock()
			defer writeMu.Unlock()
			wctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			_ = c.Write(wctx, websocket.MessageText, b)
		}
		for {
			_, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var m agentexec.CodexMessage
			if json.Unmarshal(b, &m) != nil || len(m.ID) == 0 {
				continue
			}
			go func(m agentexec.CodexMessage) {
				var p map[string]any
				_ = json.Unmarshal(m.Params, &p)
				tid, _ := p["threadId"].(string)
				switch m.Method {
				case "initialize":
					send(map[string]any{"id": m.ID, "result": map[string]any{"codexHome": home}})
				case "thread/loaded/list":
					mu.Lock()
					ids := slices.Clone(loaded)
					mu.Unlock()
					send(map[string]any{"id": m.ID, "result": map[string]any{"data": ids}})
				case "thread/read":
					mu.Lock()
					shouldBlock := tid == remoteRaw && blockRead
					if shouldBlock {
						blockRead = false
					}
					mu.Unlock()
					if shouldBlock {
						close(readEntered)
						<-releaseRead
					}
					send(map[string]any{"id": m.ID, "result": map[string]any{
						"thread": map[string]any{"id": tid, "name": "Server Loaded", "cwd": cwd, "status": map[string]any{"type": "idle"}},
					}})
				case "thread/resume":
					close(resumeEntered)
					<-releaseResume
					send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32600, "message": "thread already has an active writer"}})
				default:
					send(map[string]any{"id": m.ID, "result": map[string]any{}})
				}
			}(m)
		}
	}))
	t.Cleanup(srv.Close)

	remote := connectFixtureEndpoint(t, n, home, "shared-rollback", "ws"+strings.TrimPrefix(srv.URL, "http"))
	n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
	n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

	plan, err := n.handoff().Prepare(context.Background(), id)
	if err != nil || !plan.CanResume {
		t.Fatalf("prepare = (%+v, %v)", plan, err)
	}
	commitDone := make(chan error, 1)
	go func() {
		_, err := n.handoff().Commit(context.Background(), id, plan.Token, false)
		commitDone <- err
	}()
	<-resumeEntered

	// Server now reports remoteRaw loaded while coldResume is still provisional; start refresh and pause it mid-read.
	mu.Lock()
	loaded = []string{remoteRaw}
	blockRead = true
	mu.Unlock()
	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- fixtureRefresh(remote)
	}()
	<-readEntered

	// Now fail & rollback coldResume before refresh merges next into c.threads.
	close(releaseResume)
	if err := <-commitDone; refusalCode(err) != "codex_takeover_writer_busy" {
		close(releaseRead)
		t.Fatalf("commit err = %v, want codex_takeover_writer_busy", err)
	}
	close(releaseRead)
	if err := <-refreshDone; err != nil {
		t.Fatalf("refresh err = %v", err)
	}

	// Thread loaded on the server must be visible to codexOwner as non-provisional and unjoined.
	owner, thread, err := n.codexPool.Owner(id)
	if err != nil || owner != remote || thread.Provisional() || thread.Joined() {
		t.Fatalf("rolled-back provisional state resurrected: owner=%v thread=%+v err=%v", owner, thread, err)
	}
}

func TestCodexTakeoverColdResumeDeliversApprovalAnsweredBeforeResumeReply(t *testing.T) {
	n := remoteTestNode(t)
	hub := withFakeHub(t, n)
	n.codexPool.Connect(n.peer, n.state, n.execution())
	home := n.codexHome()
	cwd := t.TempDir()
	path := writeCodexTestRollout(t, home, remoteRaw, cwd, "codex-tui", "cli", time.Now().Add(-time.Minute))
	id := n.codexPool.Register(home, remoteRaw, path)

	releaseResume := make(chan struct{})
	replyGot := make(chan agentexec.CodexMessage, 1)
	var writeMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		send := func(v any) {
			b, _ := json.Marshal(v)
			writeMu.Lock()
			defer writeMu.Unlock()
			wctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			_ = c.Write(wctx, websocket.MessageText, b)
		}
		for {
			_, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var m agentexec.CodexMessage
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			if m.Method == "" {
				select {
				case replyGot <- m:
				default:
				}
				continue
			}
			if len(m.ID) == 0 {
				continue
			}
			go func(m agentexec.CodexMessage) {
				var p map[string]any
				_ = json.Unmarshal(m.Params, &p)
				tid, _ := p["threadId"].(string)
				switch m.Method {
				case "initialize":
					send(map[string]any{"id": m.ID, "result": map[string]any{"codexHome": home}})
				case "thread/loaded/list":
					send(map[string]any{"id": m.ID, "result": map[string]any{"data": []string{}}})
				case "thread/resume":
					// Emit the pending approval request BEFORE replying to thread/resume, so fakeHub answers while
					// the thread is still provisional.
					send(map[string]any{
						"id":     77,
						"method": "item/commandExecution/requestApproval",
						"params": map[string]any{"threadId": tid, "itemId": "cmd-early", "command": "echo early"},
					})
					<-releaseResume
					send(map[string]any{"id": m.ID, "result": map[string]any{
						"thread": map[string]any{"id": tid, "name": "Early Ask Thread", "cwd": cwd, "path": path, "status": map[string]any{"type": "active"}},
					}})
				default:
					send(map[string]any{"id": m.ID, "result": map[string]any{}})
				}
			}(m)
		}
	}))
	t.Cleanup(srv.Close)

	rctx, rcancel := context.WithCancel(context.Background())
	t.Cleanup(rcancel)
	spec := proto.CodexServer{ID: "shared-early-ask", Home: canonicalCodexHome(home, n.home), Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http")}
	n.codexPool.AttachServers(rctx, []proto.CodexServer{spec})
	waitFor(t, "early-ask remote connected", func() bool {

		c := fixtureRemote(n, spec.ID)

		if c == nil {
			return false
		}
		return c.LoadedThreads() != nil
	})

	n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return nil, nil }}
	n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return false }}

	plan, err := n.handoff().Prepare(context.Background(), id)
	if err != nil || !plan.CanResume {
		t.Fatalf("prepare = (%+v, %v)", plan, err)
	}
	commitDone := make(chan error, 1)
	go func() {
		_, err := n.handoff().Commit(context.Background(), id, plan.Token, false)
		commitDone <- err
	}()
	// Wait until the hub received & answered the approval while thread/resume is still blocked!
	waitFor(t, "early approval created on hub", func() bool { return len(hub.interactions()) == 1 })
	close(releaseResume)
	if err := <-commitDone; err != nil {
		t.Fatalf("commit err = %v", err)
	}
	select {
	case rep := <-replyGot:
		if string(rep.ID) != "77" {
			t.Fatalf("unexpected approval reply id: %s", rep.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("user approval answered before thread/resume returned was dropped")
	}
}
