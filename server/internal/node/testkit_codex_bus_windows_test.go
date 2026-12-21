package node

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox"
	"github.com/nwverse/persona/server/internal/node/codexdesktop"
	"github.com/tailscale/go-winio"
)

// The Codex App's bus on Windows is the named pipe \\.\pipe\codex-ipc (codex_desktop_windows.go). Tests serve a fake
// one under a name of their own (codexDesktopPipe): none may reach the user's App.

var fakePipeSeq atomic.Int64

// fakeCodexPipeName is a pipe name no other test, nor the App, serves.
func fakeCodexPipeName() string {
	return fmt.Sprintf(`\\.\pipe\persona-test-codex-ipc-%d-%d`, os.Getpid(), fakePipeSeq.Add(1))
}

// useCodexPipe points the App bus at name for the test (and forgets whether the last one was up). The App is never
// asked to open a thread either: codex:// would reach the user's App.
func useCodexPipe(t *testing.T, name string) {
	t.Helper()
	old, open := codexDesktopPipe, openCodexThread
	codexDesktopPipe = name
	openCodexThread = func(string) error { return fmt.Errorf("tests do not open codex:// links") }
	resetCodexPipeSeen()
	t.Cleanup(func() { codexDesktopPipe, openCodexThread = old, open; resetCodexPipeSeen() })
}

func resetCodexPipeSeen() { codexPipeSeen = codexdesktop.PipeProbe{} }

// listenFakeCodexBus serves a fake App bus where the App on Windows does: a named pipe, one per session — here one
// per test — with the App's home elsewhere. Its buffers are libuv's (the App is Node): with go-winio's default of none,
// a write waits for the other side to read, and the bus's question after initialize deadlocks with the next request.
func listenFakeCodexBus(t *testing.T) (home string, l net.Listener) {
	t.Helper()
	name := fakeCodexPipeName()
	l, err := winio.ListenPipe(name, &winio.PipeConfig{InputBufferSize: 64 << 10, OutputBufferSize: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	useCodexPipe(t, name)
	home = filepath.Join(t.TempDir(), ".codex")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, l
}

// noFakeCodexBus: the App bus is a pipe nobody serves.
func noFakeCodexBus(t *testing.T) { useCodexPipe(t, fakeCodexPipeName()) }

// The App's chat is sendable only while its bus is there and its home is the App's (the pipe does not say which home).
func setupPrivateQueue(t *testing.T) (*Node, focusbox.Store, focusbox.Target, string, string, context.Context) {
	t.Helper()
	cli := os.Getenv("FOCUS_TEST_EXE")
	if cli == "" {
		t.Skip("explicit bundled test CLI required")
	}
	base := t.TempDir()
	home := filepath.Join(base, ".codex")
	if e := os.Mkdir(home, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("USERPROFILE", base)
	t.Setenv("HOME", base)
	t.Setenv("CODEX_HOME", home)
	noFakeCodexBus(t)
	openCodexThread = func(string) error { t.Fatal("URI invoked"); return nil }
	old := codexDesktopQueueCLI
	t.Cleanup(func() { codexDesktopQueueCLI = old })
	codexDesktopQueueCLI = func(h string) string {
		if h == home {
			return cli
		}
		return ""
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	t.Cleanup(cancel)
	s, e := startCodexStdio(ctx, cli, home, base)
	if e != nil {
		t.Fatal(e)
	}
	var seed struct{ Thread struct{ ID string } }
	if e = s.call(ctx, "thread/start", map[string]any{"cwd": base}, &seed); e != nil {
		s.close()
		t.Fatal(e)
	}
	id := seed.Thread.ID
	e = s.call(ctx, "thread/name/set", map[string]any{"threadId": id, "name": "Isolated focus test"}, nil)
	s.close()
	if e != nil || !rolloutUUID(id) {
		t.Fatal("seed", e)
	}
	if e = os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	st := focusbox.Open(dir)
	target := focusbox.Target{Session: id, Home: home, Thread: id}
	if e = st.Init(target); e != nil {
		t.Fatal(e)
	}
	mid := newUUID()
	t.Setenv("PERSONA_FOCUS_LAB_DIR", dir)
	n, _ := testNode(t)
	n.codices = newCodexRegistry()
	n.codices.threads[id] = codexSource{home, id, rolloutPath(home, id)}
	return n, st, target, mid, cli, ctx
}
func setupPrivateChat(t *testing.T, kind string) (*Node, focusbox.Store, *fakeCodexBus, string, string) {
	t.Helper()
	id := newUUID()
	owner := "other"
	if kind == "loaded" {
		owner = id
	}
	home, bus := startFakeCodexBus(t, owner)
	if kind == "absent" {
		noFakeCodexBus(t)
	}
	openCodexThread = func(string) error { t.Fatal("unexpected wake"); return nil }
	old := codexDesktopQueueCLI
	t.Cleanup(func() { codexDesktopQueueCLI = old })
	codexDesktopQueueCLI = func(string) string { t.Fatal("automatic queue fallback"); return "" }
	path := writeCodexAppRollout(t, home, id, codexAppClient, t.TempDir())
	n, _ := testNode(t)
	n.codices = newCodexRegistry()
	n.codices.threads[id] = codexSource{home, id, path}
	dir := t.TempDir()
	s := focusbox.Open(dir)
	if e := s.Init(focusbox.Target{Session: id, Home: home, Thread: id}); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PERSONA_FOCUS_LAB_DIR", dir)
	other := newUUID()
	n.codices.threads[other] = codexSource{home, other, writeCodexAppRollout(t, home, other, codexAppClient, t.TempDir())}
	return n, s, bus, id, other
}
