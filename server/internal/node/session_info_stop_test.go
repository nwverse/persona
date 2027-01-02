//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover/codexhandoff"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionInfoReportsSavedStopCause(t *testing.T) {
	for _, source := range []string{"archived rollout", "history unavailable"} {
		t.Run(source, func(t *testing.T) {
			n := remoteTestNode(t)
			if source == "archived rollout" {
				writeRollout(t, n.home, remoteRaw, n.home, time.Now(), time.Now())
				moveCodexRollout(t, n.codexHome(), remoteRaw, true)
				if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 {
					t.Fatalf("archived rollout still listed: %+v", rows)
				}
			} else {
				fixtureSource(n.codexPool, remoteRaw, codexdaemon.NewSource(n.codexHome(), remoteRaw, ""))
			}
			codexapptest.CheckSavedStopCauses(t, n.state, remoteRaw, n.home, source == "history unavailable", n.sessionInfo, n.stopCause)
		})
	}
}

func stopVetoEnv(t *testing.T, n *Node, id, extHome, runtimeThread, serverHome string, archived bool) codexapptest.StopVetoEnv {
	if n.runtimes == nil {
		n.attachRuntime(testRuntimeHost(t, "test", "runtime.sock"))
	}
	var rt *runtimeowner.Conn
	return codexapptest.StopVetoEnv{
		ID: id, Home: n.home, ExtHome: extHome, RawThread: runtimeThread, ServerHome: serverHome,
		Archived: archived, ProbeMaxAge: sessionexec.SessionProbeInventoryMaxAge,
		State: n.state, Inventory: &n.inventory, Panes: &n.panes, PaneGrants: readonlyreport.NewPaneGrants(&n.reportGrants),
		Pool: func() *codexdaemon.Registry { return n.codexPool }, Exec: n.execution(), Handle: n.handle, SessionInfo: n.sessionInfo,
		RPCCode: runtimeextras.RPCCode, NotFound: notFoundReason,
		SetWriter: func(mode string) {
			n.writerSystem = nil
			if mode == "arrive" {
				n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) {
					n.execution().Input().Arrive(id)()
					return nil, nil
				}}
			} else if mode == "active" {
				n.writerSystem = writerFixture{n.handoff().OS, func(codexdaemon.Source) ([]codexhandoff.Writer, error) { return []codexhandoff.Writer{{}}, nil }}
			}
		},
		StartsBegun: func() func() { return n.sessionLaunch.Recent().Begin(id, time.Now(), n.startWait()) },
		LiveAgent: func(on bool) {
			if on {
				seedLiveAgent(n, id, host.Agent{Agent: "codex", PaneID: "live", AgentStatus: proto.StatusIdle})
				return
			}
			deleteLiveAgent(n, id)
		},
		LockHeld: func(on bool) {
			n.writerSystem = nil
			if on {
				n.writerSystem = lockFixture{n.handoff().OS, func(codexdaemon.Source) bool { return true }}
			}
		},
		ExternalStart: func() func() { _, finish := n.processes.BeginExternalStart(t.Context(), id); return finish },
		RuntimeKnown: func(on bool) {
			if on {
				rememberRuntimeSession(t, n.runtimes, "worker", "Worker", id)
				return
			}
			saved := n.runtimes.RetainedCodexHomes()
			n.attachRuntime(testRuntimeHost(t, "test", "runtime.sock"))
			n.runtimes.NoteCodexHomes(saved...)
		},
		RuntimeLive: func(on bool) {
			if on {
				rt = linkRuntime(t, n.runtimes, nil, 0, runtimewire.Hello{Runtime: "worker", Name: "Worker"})
				n.runtimes.TakeSessionList(rt, runtimeowner.NewListPush([]proto.Session{{SessionID: "worker"}}).
					WithExtras(&runtimewire.RowExtras{Threads: map[string]string{"worker": runtimeThread}}), nil)
				return
			}
			if rt != nil {
				n.runtimes.Remove(rt)
				rt = nil
			}
		},
		RuntimeAway: func(on bool) {
			if on {
				return
			}
			h2 := linkRuntime(t, n.runtimes, nil, 0, runtimewire.Hello{Runtime: "worker", Name: "Worker"})
			n.runtimes.TakeSessionList(h2, runtimeowner.NewListPush(nil), nil)
			n.runtimes.Remove(h2)
		},
		ResetPool: func(cfg proto.CodexConfig, handed bool) {
			resetCodexPool(n)
			fixtureCodexIndex(n)
			n.codexPool.Configure(cfg)
			if handed {
				n.codexPool.Handed()
			}
		},
		SetProcs: func(mode string) {
			setCheckedProcesses(n, func() ([]codexdiscovery.Process, bool) {
				if mode == "arrive" {
					n.sessionLaunch.Recent().Begin(id, time.Now(), n.startWait())
				}
				return nil, mode != "incomplete"
			})
		},
		ConnectRemote: func(other string) func([]string) {
			srv, _ := connectRemoteFixture(t, n, extHome, "ext-peer", other)
			return func(ts []string) { srv.Mu.Lock(); srv.Threads = ts; srv.Mu.Unlock() }
		},
	}
}

// stoppedCodexFixture builds an unlisted retained launch and checks the full session.info RPC.
func stoppedCodexFixture(t *testing.T, ext string) (*Node, func(bool)) {
	t.Helper()
	n, f, _ := codexHistoryNode(t)
	n.codexPool.Handed()
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	old := time.Now().Add(-8 * 24 * time.Hour)
	codexapptest.SeedSavedCodexLaunch(n.state, remoteRaw, n.home)
	if ext != "" {
		path := filepath.Join(n.codexHome(), "archived_sessions", "rollout-test-"+remoteRaw+ext)
		zsttest.WriteRollout(t, path, zsttest.SyntheticCodexRollout(remoteRaw, n.home, old, "test", 1, time.Second), ext == ".jsonl.zst", old)
	}
	if _, listed := byID(listSessions(t, n))[remoteRaw]; listed {
		t.Fatal("archive was listed")
	}
	args := json.RawMessage(`{"session_id":"` + remoteRaw + `","check_stopped":true}`)
	return n, func(want bool) {
		raw, err := n.handle(t.Context(), "session.info", args)
		codexapptest.AssertStopCheckReply(t, raw, err, remoteRaw, want, want && ext != "")
	}
}

func TestSessionInfoCheckStopped(t *testing.T) {
	for _, ext := range []string{".jsonl", ".jsonl.zst", ""} {
		t.Run("history"+ext, func(t *testing.T) {
			n, _ := stoppedCodexFixture(t, ext)
			codexapptest.CheckStopVetoes(t, stopVetoEnv(t, n, remoteRaw, "", remoteRaw, n.identityReader().LegacyHome(), ext != ""), true, true)
		})
	}
}

func TestSessionInfoChecksUnlistedAppServerThreads(t *testing.T) {
	n, check := stoppedCodexFixture(t, ".jsonl")
	f, _ := connectRemoteFixture(t, n, n.identityReader().LegacyHome(), "peer", "aaaa1111")
	check(true)
	f.Mu.Lock()
	f.Threads = append(f.Threads, remoteRaw)
	f.Mu.Unlock()
	check(false)
}

func TestSessionInfoCheckStoppedUnregisteredOpaqueCodex(t *testing.T) {
	codexapptest.CheckOpaqueSuite(t, func(t *testing.T, saved bool) codexapptest.StopVetoEnv {
		rh := testRuntimeHost(t, "test", "runtime.sock")
		newNode := func(cfg proto.CodexConfig, extHome, opaqueID string) (codexapptest.StopVetoEnv, string, string) {
			n, f, _ := codexHistoryNode(t)
			n.attachRuntime(rh)
			if extHome == "" {
				extHome = canonicalCodexHome(mkdir(t, filepath.Join(t.TempDir(), ".codex-ext")), n.home)
				cfg.Homes = []string{extHome}
			}
			n.codexPool.Configure(cfg)
			n.codexPool.Handed()
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			if opaqueID == "" {
				opaqueID = codexhome.SourceID(extHome, remoteRaw, n.identityReader().LegacyHome())
			}
			if saved {
				codexapptest.SeedSavedCodexLaunch(n.state, opaqueID, n.home)
			}
			if _, listed := byID(listSessions(t, n))[opaqueID]; listed {
				t.Fatal("unregistered opaque session was listed")
			}
			return stopVetoEnv(t, n, opaqueID, extHome, remoteRaw, extHome, false), n.identityReader().LegacyHome(), extHome
		}
		env, legacy, extHome := newNode(proto.CodexConfig{}, "", "")
		env.Reconnect = func() codexapptest.StopVetoEnv {
			e2, _, _ := newNode(proto.CodexConfig{LegacyHome: legacy}, extHome, env.ID)
			return e2
		}
		return env
	})
}
