//go:build !windows && (!node_shard || node_codex)

package node

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// unavailableCodexBus leaves either no socket or the stale socket file an App update can leave behind.
func unavailableCodexBus(t *testing.T, stale bool) string {
	t.Helper()
	home, l := listenFakeCodexBus(t)
	l.(*net.UnixListener).SetUnlinkOnClose(!stale)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return home
}

// codexDesktopSocket is where the App listens in home.
func codexDesktopSocket(home string) string { return filepath.Join(home, "ipc", "ipc.sock") }

func TestCodexDesktopPATHQueueKeepsOfflineRecovery(t *testing.T) {
	n, _, _, _ := codexAppRecoveryNode(t, true)
	otherHome, _ := startFakeCodexBus(t, "other-thread")
	cli := fakeCodexQueueFallbackCLI(t, otherHome, "", "", codexThreadQueueHelp, 0, "queued")
	withBundledCodexQueues(t)
	t.Setenv("PATH", filepath.Dir(cli)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got := codexdesktop.CodexDesktopQueueCLI(otherHome); got != cli {
		t.Fatalf("live profile queue CLI = %q, want %q", got, cli)
	}
	if codexdesktop.CodexDesktopAvailable(n.codexHome()) {
		t.Fatal("a PATH CLI advertised Send for a different, offline profile")
	}
	if _, err := os.Stat(filepath.Join(n.codexHome(), "help-probes")); !os.IsNotExist(err) {
		t.Fatalf("PATH CLI was probed against the offline profile: %v", err)
	}
	row, ok := byID(listSessions(t, n))[startThread]
	if !ok || row.Capabilities == nil || row.Capabilities.Send || !row.Capabilities.Terminal || row.Capabilities.Takeover == nil || !row.Capabilities.Takeover.CanResume {
		t.Fatalf("offline chat lost recovery controls: %+v", row.Capabilities)
	}
}

func TestCodexDesktopUnavailableKeepsChatsViewOnly(t *testing.T) {
	noFakeCodexBus(t)
	for _, transport := range []string{"missing", "stale"} {
		for _, history := range []string{"idle rollout", "working rollout", "paginated"} {
			t.Run(transport+"/"+history, func(t *testing.T) {
				home := unavailableCodexBus(t, transport == "stale")
				n := remoteTestNode(t)
				cwd := t.TempDir()
				n.home = filepath.Dir(home) // use an ordinary node; scoped nodes refuse all desktop starts
				n.codexPool.Configure(proto.CodexConfig{})
				var path string
				if history == "paginated" {
					writeMigratedCodexApp(t, home, codexAppSchema+codexAppRow(appChat, "", cwd, "Saved chat", time.Now(), 0))
				} else {
					if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["`+appChat+`"]}`), 0o600); err != nil {
						t.Fatal(err)
					}
					path = writeAppRollout(t, home, appChat, cwd, time.Now())
					appendLines(t, path, event("task_started"))
					if history == "idle rollout" {
						appendLines(t, path, event("task_complete"))
					}
				}
				id := n.codexPool.Register(home, appChat, path)
				src, _ := n.codexPool.Source(id)
				withCodexAppModels(t, n, src.Home(), map[string]agentexec.CodexModelEfforts{})
				row := appChatRow(t, n)
				if row.AgentName != "Codex App" || row.SpaceKind != "codex_app" || row.SourceKind != "codex_history" {
					t.Fatalf("App identity or grouping lost: %+v", row)
				}
				caps := row.Capabilities
				if caps == nil || !caps.Read || caps.Send || caps.Interrupt || caps.Attach || caps.Approve || caps.Terminal || caps.Model != nil || caps.Takeover != nil || len(row.Efforts) != 0 {
					t.Fatalf("view-only chat advertises controls: %+v, efforts %v", caps, row.Efforts)
				}
				if row.ReadOnlyReason != i18n.T(i18n.Default, codexDesktopUnavailableKey) {
					t.Fatalf("view-only reason = %q", row.ReadOnlyReason)
				}
				if history == "working rollout" && row.Status != proto.StatusWorking {
					t.Fatalf("a running view-only chat lost its status: %q", row.Status)
				}
				if path != "" {
					if _, err := n.files().Open(id); err != nil {
						t.Fatalf("the original history is unreadable: %v", err)
					}
				}

				// Requests from an old session list must refuse before opening a chat or accepting a queued send.
				oldOpen := codexdesktop.OpenCodexThread
				codexdesktop.OpenCodexThread = func(string) error { t.Fatal("opened a view-only chat"); return nil }
				t.Cleanup(func() { codexdesktop.OpenCodexThread = oldOpen })
				ctx, queued := sessionexec.WithQueuedFlag(context.Background())
				for name, run := range map[string]func() error{
					"send":       func() error { return n.codexPool.Send(ctx, id, "hello", nil) },
					"send image": func() error { return n.codexPool.Send(ctx, id, "look", []proto.Image{{Data: "invalid base64"}}) },
					"interrupt":  func() error { return n.codexPool.InterruptSession(ctx, id) },
					"start turn": func() error { return n.codexApp.StartCodexDesktopTurn(ctx, src.Desktop(), nil) },
					"settings":   func() error { return modesCall(t, n, id, map[string]any{"effort": "high"}) },
					"new chat": func() error {
						_, err := n.newCodexAppChat(ctx, runtimeStartParams{Prompt: "hello"}, "")
						return err
					},
				} {
					err := run()
					if code, data := refusalOf(t, err); code != "codex_read_only" || data["delivered"] != sessionexec.DeliveredNone || err.Error() != row.ReadOnlyReason {
						t.Fatalf("%s: %v, data %v", name, err, data)
					}
				}
				if *queued {
					t.Fatal("accepted a message for an unavailable App")
				}
				if _, added := codexdesktop.OfferLauncher(nil, n.sessionScope != nil, n.codexHome(), codexAppCLI); added {
					t.Fatal("offered a launcher without an App bus")
				}

				// A live legacy bus restores capabilities on the next list, without a node restart or version gate.
				if transport == "stale" {
					if err := os.Remove(codexDesktopSocket(home)); err != nil {
						t.Fatal(err)
					}
				}
				l, err := net.Listen("unix", codexDesktopSocket(home))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { l.Close() })
				go func() {
					for {
						c, err := l.Accept()
						if err != nil {
							return
						}
						c.Close() // availability probes carry no bus requests
					}
				}()
				row = appChatRow(t, n)
				if !row.Capabilities.Send || row.ReadOnlyReason != "" || row.Capabilities.Interrupt != (history == "working rollout") {
					t.Fatalf("a live bus did not restore App controls: %+v", row)
				}
			})
		}
	}
}

func TestCodexDesktopDriverIsOnePerNode(t *testing.T) {
	n, start, got := stdioTestNode(t, shortHome(t)), make(chan struct{}), make(chan *codexdesktop.Driver, 32)
	for range cap(got) {
		go func() { <-start; got <- n.codexApp }()
	}
	close(start)
	for range cap(got) {
		if d := <-got; d == nil || d != n.codexApp {
			t.Fatalf("a caller got driver %p, want the node's %p", d, n.codexApp)
		}
	}
	if stdioTestNode(t, shortHome(t)).codexApp == n.codexApp {
		t.Fatal("two nodes share one driver")
	}
}

// A resident node makes a new Node for a manager connection that cannot resume (attach.go), so the one before it, and
// all it caches, must be collectable although it used the desktop driver.
func TestNodeThatUsedTheCodexDesktopDriverIsCollected(t *testing.T) {
	old := func() weak.Pointer[Node] {
		n := stdioTestNode(t, shortHome(t))
		if n.codexApp == nil {
			t.Fatal("missing desktop driver")
		}
		// The process scanner fixture holds a strong key until explicitly detached.
		testDirHarnesses.Delete(n)
		return weak.Make(n)
	}()
	for range 20 {
		if runtime.GC(); old.Value() == nil {
			return
		}
	}
	t.Fatal("a Node nothing uses any more is still referenced after it used the desktop driver")
}
