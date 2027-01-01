package node

import (
	"context"
	"log"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProxySignature(t *testing.T) {
	old := detectSystemProxy
	t.Cleanup(func() { detectSystemProxy = old })
	detectSystemProxy = func(context.Context) systemProxy {
		return systemProxy{SOCKS: "socks5h://127.0.0.1:1080"}
	}
	want := strings.Join([]string{
		"ALL_PROXY=socks5h://127.0.0.1:1080",
		"NO_PROXY=" + loopbackNoProxy,
		"all_proxy=socks5h://127.0.0.1:1080",
		"no_proxy=" + loopbackNoProxy,
	}, "\n")
	if got := agyProxySignature(t.Context()); got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
	detectSystemProxy = func(context.Context) systemProxy { return systemProxy{} }
	if got := agyProxySignature(t.Context()); got != "" {
		t.Fatalf("no proxy signature = %q", got)
	}
}

func TestAgyProxyChangeDebounce(t *testing.T) {
	for _, initial := range []string{"", "proxy-a"} {
		var change agyProxyChange
		other := "proxy-b"
		if initial != "" {
			other = "" // Removing the proxy must also debounce.
		}
		for _, probe := range []struct {
			sig  string
			want bool
		}{
			{initial, false}, {other, false}, {initial, false},
			{other, false}, {"proxy-c", false}, {other, false},
			{other, true}, {other, true}, {initial, false}, {other, false}, {other, true},
		} {
			if got := change.See(initial, probe.sig); got != probe.want {
				t.Fatalf("initial %q, probe %q: confirmed = %v, want %v", initial, probe.sig, got, probe.want)
			}
		}
	}
}

func TestAgyBridgeProxyRestartWaitsForIdle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX child fixture")
	}
	for _, busy := range []bool{false, true} {
		t.Run(map[bool]string{false: "no connected companion", true: "active companion"}[busy], func(t *testing.T) {
			oldFind, oldCmd, oldProbe, oldSig, oldDrain := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery, agyProxySignature, agyBridgeDrainMax
			t.Cleanup(func() {
				findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery, agyProxySignature, agyBridgeDrainMax = oldFind, oldCmd, oldProbe, oldSig, oldDrain
			})
			agyBridgeProbeEvery, agyBridgeDrainMax = time.Millisecond, time.Nanosecond
			bin := filepath.Join(t.TempDir(), "agy")
			writeAgy(t, bin, "v1")
			findAgyExecutable = func() string { return bin }
			agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
				return exec.Command("sleep", "30"), nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			requests := make(chan chan string)
			agyProxySignature = func(ctx context.Context) string {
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
			host := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
			logs := &syncBuffer{}
			host.logger = log.New(logs, "", 0)
			type result struct {
				restart bool
				err     error
			}
			finished := make(chan result, 1)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				restart, err := host.runAgyBridge(ctx, bin, nil)
				finished <- result{restart, err}
			}()
			defer func() { cancel(); <-stopped }()
			next := func() chan string {
				t.Helper()
				select {
				case reply := <-requests:
					return reply
				case got := <-finished:
					t.Fatalf("bridge exited before the next probe: %+v", got)
				case <-ctx.Done():
					t.Fatal("timed out waiting for proxy probe")
				}
				return nil
			}
			next() <- "proxy-a" // Initial signature, before child startup.
			probe := next()
			var builtin *runtimeowner.Conn
			if busy {
				client, hello := startAgyHello(t, ctx, host, host.builtinAgyInstance())
				defer client.Close()
				if err := <-hello; err != nil {
					t.Fatal(err)
				}
				waitFor(t, "companion registered", func() bool { builtin, _ = host.agyPeers(host.builtinAgyInstance()); return builtin != nil })
				host.reg.SetSessions(builtin, []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}})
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
				host.reg.SetSessions(builtin, []proto.Session{{SessionID: "s1", Status: proto.StatusIdle}})
			}
			probe <- "proxy-b"
			select {
			case got := <-finished:
				if !got.restart || got.err != nil || !strings.Contains(logs.String(), "agy runtime: system proxy changed; restarting") {
					t.Fatalf("proxy restart = %+v, log: %s", got, logs.String())
				}
			case <-ctx.Done():
				t.Fatal("confirmed proxy change did not restart idle companion")
			}
		})
	}
}
