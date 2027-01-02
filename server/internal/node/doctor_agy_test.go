package node

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyBridgeProxyRestartWaitsForIdle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX child fixture")
	}
	for _, busy := range []bool{false, true} {
		t.Run(map[bool]string{false: "no connected companion", true: "active companion"}[busy], func(t *testing.T) {
			prog := testAgyProgram{}
			prog.probe, prog.drain = time.Millisecond, time.Nanosecond
			bin := filepath.Join(t.TempDir(), "agy")
			writeAgy(t, bin, "v1")
			prog.find = func() string { return bin }
			prog.command = func(context.Context, companions.Run, string, string) (*exec.Cmd, error) {
				return exec.Command("sleep", "30"), nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			requests := make(chan chan string)
			prog.proxy = func(ctx context.Context) string {
				reply := make(chan string)
				select {
				case requests <- reply:
				case <-ctx.Done():
					return ""
				}
				select {
				case sig := <-reply:
					return sig
				case <-ctx.Done():
					return ""
				}
			}
			host := prog.at(t, filepath.Join(t.TempDir(), "runtime.sock"))
			logs := &syncBuffer{}
			host.Logger().SetOutput(logs)
			host.Start(ctx, nil)
			enableAgy(host, true)
			defer enableAgy(host, false)
			next := func() chan string {
				t.Helper()
				select {
				case reply := <-requests:
					return reply
				case <-ctx.Done():
					t.Fatal("timed out waiting for proxy probe")
				}
				return nil
			}
			next() <- "proxy-a" // Initial signature, before child startup.
			probe := next()
			var builtin *runtimeowner.Conn
			if busy {
				client, hello := startAgyHello(t, ctx, host, host.Companions().AgyStatus().Instance())
				defer client.Close()
				if err := <-hello; err != nil {
					t.Fatal(err)
				}
				waitFor(t, "companion registered", func() bool { builtin = agyPeer(host, host.Companions().AgyStatus().Instance()); return builtin != nil })
				host.Directory().SetSessions(builtin, []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}})
			}
			probe <- "proxy-b"
			probe = next() // One changed probe cannot restart the child.
			probe <- "proxy-a"
			probe = next() // Returning to the original resets the debounce.
			probe <- "proxy-b"
			probe = next()
			if busy {
				for range 3 {
					probe <- "proxy-b"
					probe = next() // Busy turns survive even beyond the binary drain limit.
				}
				host.Directory().SetSessions(builtin, []proto.Session{{SessionID: "s1", Status: proto.StatusIdle}})
			}
			probe <- "proxy-b"
			waitFor(t, "proxy restart after idle", func() bool {
				return strings.Contains(logs.String(), "agy runtime: system proxy changed; restarting") && host.Companions().AgyStatus().PID() == 0
			})
		})
	}
}
