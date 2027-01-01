package codexdaemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

type testLauncher struct{ home string }

func (l testLauncher) CodexStartCLI(context.Context, []string, []string, []string, string) (string, string, string) {
	return "codex", l.home, ""
}
func (testLauncher) DaemonShell(_, home string) (string, string, []string, string) {
	return "bash", "-c", []string{"CODEX_HOME=" + home}, ""
}
func (testLauncher) DaemonEnv(env []string, _ string) []string { return env }
func testCodexControlSocket(t *testing.T) (home, socket string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	// Keep the Unix socket address under sockaddr_un's platform limit.
	home, err := os.MkdirTemp("/tmp", "cxs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	dir := filepath.Join(home, "app-server-control")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, filepath.Join(dir, "app-server-control.sock")
}
func listenCodexControlSocket(t *testing.T, socket string) *net.UnixListener {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	return listener
}
func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()
	if strings.HasPrefix(body, "#!") {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		return fakeexe.Write(t, path, body)
	}
	writeSocketFixture(t, path, body)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
func mkdir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestCodexSharedDaemonDirectoryFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX daemon launcher fixture")
	}
	for _, tc := range []struct {
		name        string
		noNodeDir   bool
		invalidHome bool
		missingHome bool
	}{
		{name: "absent Codex home", missingHome: true},
		{name: "no stable directory", noNodeDir: true},
		{name: "empty Codex home", invalidHome: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			root := n.home
			mkdir(t, n.dir)
			t.Setenv("HOME", root)
			t.Setenv("SHELL", "bash")
			home := filepath.Join(root, ".codex")
			if !tc.missingHome {
				mkdir(t, home)
			}
			n.home = ""
			if tc.noNodeDir {
				n.dir = filepath.Join(root, "missing-node-dir")
			}
			if tc.invalidHome {
				home = ""
			}
			t.Chdir(mkdir(t, filepath.Join(root, "task")))
			log := filepath.Join(root, "daemon-cwd")
			exe := writeExecutable(t, filepath.Join(root, "codex"), "#!/bin/sh\npwd -P > "+fmt.Sprintf("%q", log)+"\nexit 1\n")

			if remote := n.startEffortRemote(t.Context(), home, "", exe, nil, testLauncher{home}); remote != nil {
				t.Fatal("a failed launch must allow the terminal fallback")
			}
			dir, err := os.ReadFile(log)
			if tc.noNodeDir || tc.invalidHome {
				if !os.IsNotExist(err) {
					t.Fatalf("daemon launched without a usable home or stable directory: %q (%v)", dir, err)
				}
			} else if err != nil || !localpath.SameDir(strings.TrimSuffix(string(dir), "\n"), n.dir) {
				t.Fatalf("daemon cwd = %q (%v), want node state directory", dir, err)
			}
		})
	}
}
func TestCodexStartEffortDelegatesStaleSocketToDaemonStart(t *testing.T) {
	home, socket := testCodexControlSocket(t)
	listener := listenCodexControlSocket(t, socket)
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(socket)
	if err != nil {
		t.Fatal(err)
	}
	n := remoteTestNode(t)

	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	exe := writeExecutable(t, filepath.Join(home, "codex"), `#!/bin/sh
printf '%s\n' "$@" > "$CODEX_HOME/start-args"
exit 1
`)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if remote := n.startEffortRemote(ctx, home, "", exe, nil, testLauncher{home}); remote != nil {
		t.Fatal("a failed daemon start must leave the terminal fallback available")
	}
	args, err := os.ReadFile(filepath.Join(home, "start-args"))
	if err != nil || string(args) != "app-server\ndaemon\nstart\n" {
		t.Fatalf("expected daemon start, got %q (%v)", args, err)
	}
	if after, err := os.Lstat(socket); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the node changed the stale socket instead of delegating it to Codex: %v", err)
	}
}
func TestCodexStartThreadTracksImmediateFileChange(t *testing.T) {
	n := remoteTestNode(t)
	home := n.defaultHome()
	cwd := t.TempDir()
	rf, c := connectRemoteFixture(t, n, home, "one")
	rf.Mu.Lock()
	rf.Response = func(method string, _ map[string]any) (any, bool) {
		return map[string]any{"thread": map[string]any{"id": remoteOther}}, method == "thread/start"
	}
	rf.Mu.Unlock()
	prepared, err := n.PrepareEffort(t.Context(), nil, []string{"codex", "--remote", c.spec.Endpoint}, cwd, modelswitch.Execution{}, nil, testLauncher{home}, nil)
	if err != nil || prepared == nil || prepared.Raw() != remoteOther {
		t.Fatalf("prepare new thread: %+v, %v", prepared, err)
	}
	t.Cleanup(prepared.Discard)
	path := filepath.Join(cwd, "example.go")
	notice, err := json.Marshal(map[string]any{"threadId": remoteOther, "item": map[string]any{
		"type": "fileChange", "id": "edit", "changes": []map[string]string{{"path": path}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	c.message(agentexec.CodexMessage{Method: "item/started", Params: notice})
	paths := threadOf(c, remoteOther).files["edit"]
	if !slices.Equal(paths, []string{path}) {
		t.Fatalf("file change paths = %q, want %q", paths, path)
	}
}

func TestCodexDaemonNeedsStart(t *testing.T) {
	_, socket := testCodexControlSocket(t)
	if !daemonNeedsStart(t.Context(), socket) {
		t.Fatal("a missing socket needs a daemon start")
	}
	listener := listenCodexControlSocket(t, socket)
	if daemonNeedsStart(t.Context(), socket) {
		t.Fatal("a listening socket does not need a daemon start")
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if daemonNeedsStart(ctx, socket) {
		t.Fatal("a canceled dial is not a refused connection")
	}
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	if daemonNeedsStart(t.Context(), socket) {
		t.Fatal("a non-private socket must not trigger a daemon start")
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	writeSocketFixture(t, socket, "not a socket")
	if daemonNeedsStart(t.Context(), socket) {
		t.Fatal("a regular file must not trigger a daemon start")
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(filepath.Dir(socket), "foreign.sock"), socket); err != nil {
		t.Fatal(err)
	}
	if daemonNeedsStart(t.Context(), socket) {
		t.Fatal("an unrecognized dangling alias must not trigger a daemon start")
	}
}
