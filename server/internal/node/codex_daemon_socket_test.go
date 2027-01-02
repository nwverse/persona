//go:build !node_shard || node_codex

package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexDaemonHome is a Codex home whose 0.163 control alias points where Codex puts the daemon's socket (nothing is
// there: the test never makes it).
func codexDaemonHome(t *testing.T, home string) {
	t.Helper()
	ctl := filepath.Join(home, ".codex", "app-server-control")
	if err := os.MkdirAll(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	parent, _ := filepath.EvalSymlinks(ctl)
	tmp, _ := filepath.EvalSymlinks("/tmp")
	sum := sha256.Sum256([]byte(filepath.Join(parent, "app-server-control.sock")))
	target := filepath.Join(tmp, "codex-daemon-"+strconv.Itoa(os.Geteuid()), hex.EncodeToString(sum[:]))
	if err := os.Symlink(target, filepath.Join(ctl, "app-server-control.sock")); err != nil {
		t.Fatal(err)
	}
	daemon := filepath.Join(home, ".codex", "app-server-daemon")
	if err := os.MkdirAll(daemon, 0o700); err != nil {
		t.Fatal(err)
	}
}

// A daemon that runs while its control socket is gone takes no new Codex: the start and the check say so and name
// the fix, instead of a minute's wait and the tail of the daemon's old log (2026-11-14). A stopped daemon (codex
// starts a new one), no daemon at all and a managed launcher (its own process) are left alone.
func TestCodexDaemonSocketGone(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, home := testNode(t)
	n.bin = "/opt/persona/personad"
	resetCodexPool(n)
	n.codexPool.Discovery(n.codexTable, n, fixtureDiscovery{Node: n}, n, n.hookDriver(), n, n.codexPool.Index())
	codex := filepath.Join(home, ".codex")
	codexDaemonHome(t, home)
	writeFile(t, filepath.Join(codex, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d,"processStartTime":"x"}`, os.Getpid()))
	if c := n.launcherCheckWith(context.Background(), "codex", launcherCheckOpts{}); c.OK || c.Agent != "codex" || !strings.Contains(c.Error, "codex app-server daemon restart") {
		t.Fatalf("check %+v", c)
	}
	if _, err := n.codexStarter().Launch(context.Background(), nil, home, "codex", []string{"codex"}, modelExecution{}, "hi", "", "", ""); refusalCode(err) != "codex_daemon_socket_gone" {
		t.Fatalf("start: %v", err)
	}
	if codexdaemon.UsesSharedDaemon([]string{"codex", "-c", `model="x"`}, n.bin) || codexdaemon.UsesSharedDaemon([]string{"codex", "--remote", "ws://127.0.0.1:1"}, n.bin) {
		t.Fatal("a Codex in its own process or on its own app-server is not on the shared daemon")
	}
	if codexdaemon.UsesSharedDaemon([]string{n.bin, "launch", "gw"}, n.bin) {
		t.Fatal("a managed launcher runs in its own process")
	}
}

func danglingCodexNode(t *testing.T) (*Node, string) {
	t.Helper()
	t.Setenv("CODEX_HOME", "")
	n := remoteTestNode(t)
	codexDaemonHome(t, n.home)
	home := realPath(n.codexHome())
	writeFile(t, filepath.Join(home, "app-server-daemon", "daemon.pid"), fmt.Sprintf(`{"pid":%d}`, os.Getpid()))
	return n, home
}

func TestCodexDaemonHealingChecksHooksAndRollouts(t *testing.T) {
	for _, kind := range []string{"quiet unverified rollout", "blocked hook", "working hook", "quiet live hook", "closed hook", "subagent", "live rollout", "unindexed rollout", "rollout metadata", "closed rollout"} {
		t.Run(kind, func(t *testing.T) {
			n, home := danglingCodexNode(t)
			activeHome := home
			var id string
			if kind != "unindexed rollout" && kind != "closed rollout" {
				id = n.codexPool.Register(activeHome, remoteRaw, "")
			}
			calls := 0
			switch kind {
			case "quiet unverified rollout":
				setCheckedProcesses(n, func() ([]codexdiscovery.Process, bool) { return nil, false })
				at := time.Now().Add(-2 * codexFreshWorking)
				writeRollout(t, n.home, remoteRaw, n.home, at, at, activeRolloutEvent(at, "task_started"))
			case "blocked hook", "working hook", "quiet live hook", "closed hook", "subagent":
				report := codexhooks.Report{Home: activeHome, At: time.Now(), Event: codexhooks.EventPrompt}
				switch kind {
				case "blocked hook":
					report.Event = codexhooks.EventPreTool
				case "closed hook":
					report.Event = codexhooks.EventInterrupt
				case "subagent":
					report.Event = codexhooks.EventSubagentStart
				case "quiet live hook":
					report.At, report.ParentPID = time.Now().Add(-20*time.Minute), os.Getpid()
				}
				n.hookBook.Record(id, "", report, kind == "subagent", kind == "subagent")
				if kind == "quiet live hook" {
					n.hookBook.PruneCodexHooks(time.Now())
				}
			case "live rollout", "unindexed rollout", "rollout metadata", "closed rollout":
				at := time.Now().UTC()
				events := activeRolloutEvent(at, "task_started")
				if kind == "closed rollout" || kind == "rollout metadata" {
					events += "\n" + activeRolloutEvent(at, "task_complete")
				}
				writeRollout(t, n.home, remoteRaw, n.home, at, at, events)
				if kind == "rollout metadata" {
					path := codexhistory.RolloutPath(home, remoteRaw)
					st, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					n.transcriptMetaCache.Metas().Put(path, metadata.FromTail(transcripttail.QuickMeta{Size: st.Size(), Mtime: st.ModTime(), TurnOpen: true}).WithReadAt(time.Now()))
					if status := codexdesktop.TurnStatus(path); status != proto.StatusDone {
						t.Fatalf("rollout status = %s, want done so only the open metadata blocks restart", status)
					}
				}
				if kind == "live rollout" || kind == "rollout metadata" {
					fixtureHolder(n, id, codexHolderCLI)
				}
			}
			n.codexPool.Discovery(n.codexTable, n, countDaemon{Node: n, calls: &calls}, n, n.hookDriver(), n, n.codexPool.Index())
			if err := n.codexPool.HealDaemonSocket(context.Background(), home); refusalCode(err) != "codex_daemon_socket_gone" {
				t.Fatalf("refusal = %v", err)
			}
			want := 0
			if kind == "closed hook" || kind == "closed rollout" {
				want = 1
			}
			if calls != want {
				t.Fatalf("restart calls = %d, want %d", calls, want)
			}
		})
	}
}

type countDaemon struct {
	*Node
	calls *int
}

func (a countDaemon) DaemonCLI() string { *a.calls++; return "" }
