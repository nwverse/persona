package node

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/codexdriver"
)

func resetCodexPipeSeen() { codexdesktop.CodexPipeUp = new(codexdesktop.PipeProbe).Up }

// An image goes to the App as a local file the node saved, next to the text.
func TestSendCodexDesktopSendsImagesAsLocalFiles(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	n := &Node{dir: t.TempDir()}
	resetCodexPool(n)
	img := proto.Image{Mime: "image/png", Data: "iVBORw0KGgo="}
	if err := n.codexApp.Send(context.Background(), codexdaemon.NewSource(home, "thread-a", "").Desktop(), "look", []proto.Image{img}, false, n); err != nil {
		t.Fatal(err)
	}
	p := <-bus.turns
	in := p["turnStart"].(map[string]any)["request"].(map[string]any)["input"].([]any)
	if len(in) != 2 || in[1].(map[string]any)["type"] != "localImage" {
		t.Fatalf("input = %v", in)
	}
	path, _ := in[1].(map[string]any)["path"].(string)
	if !strings.HasPrefix(path, n.dir) || !strings.HasSuffix(path, ".png") {
		t.Fatalf("image path %q not under %s", path, n.dir)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// TestCodexHolderHelper is the child the open-rollout scan reads: it holds a file open (as Codex holds its rollout)
// until killed.
func TestCodexHolderHelper(t *testing.T) {
	path := os.Getenv("PERSONA_CODEX_HOLD")
	if path == "" {
		t.Skip("helper process only")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		exitNodeTest(3)
	}
	defer f.Close()
	os.WriteFile(path+".ready", nil, 0o600)
	time.Sleep(time.Minute)
}

// holdOpenPID's holder on Windows, where a child gets no extra files.
func init() {
	windowsHoldOpen = func(t *testing.T, path string) int { return holdOpen(t, path).Process.Pid }
}

// holdOpen starts a child that holds path open and waits until it does.
func holdOpen(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCodexHolderHelper$")
	cmd.Env = append(os.Environ(), "PERSONA_CODEX_HOLD="+path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(path + ".ready"); err == nil {
			return cmd
		}
		if time.Now().After(deadline) {
			t.Fatal("the holder did not open the file")
		}
	}
}

// The rollouts a process holds open come from its handle table: what another process holds is seen (with its path
// as Windows resolves it), a file it does not hold is not, and a process that has gone is no failure.
func TestScanOpenRolloutsReadsTheHandleTable(t *testing.T) {
	dir := t.TempDir()
	held := filepath.Join(dir, "rollout-2026-11-07T10-00-00-0e000000-0000-4000-8000-000000000001.jsonl")
	other := filepath.Join(dir, "rollout-2026-11-07T10-00-00-0e000000-0000-4000-8000-000000000002.jsonl")
	for _, p := range []string{held, other} {
		if err := os.WriteFile(p, []byte(`{"type":"session_meta","payload":{}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := holdOpen(t, held)
	open, ok := scanOpenRollouts([]codexdiscovery.Process{{PID: cmd.Process.Pid}})
	if !ok {
		t.Fatal("the holder could not be read")
	}
	paths := open[cmd.Process.Pid]
	if len(paths) != 1 || !sameDir(paths[0], held) || filepath.Base(paths[0]) != filepath.Base(held) {
		t.Fatalf("held open: %v, want %s", paths, held)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	open, ok = scanOpenRollouts([]codexdiscovery.Process{{PID: cmd.Process.Pid}})
	if !ok || len(open) != 0 {
		t.Fatalf("after the holder exited: %v %v", open, ok)
	}
}

// A Codex CLI running in a plain terminal holds its rollout open: the node sees it as running, so it is not offered
// for a resume (a second `codex resume` would write the same thread), and its state comes from the rollout.
func TestCodexHeldByARunningCLIIsNotResumable(t *testing.T) {
	n, _, _ := codexHistoryNode(t)
	path := codexhistory.RolloutPath(n.codexHome(), startThread)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(event("task_started") + "\n")
	f.Close()
	cmd := holdOpen(t, path)
	setProcesses(n, func() []codexdiscovery.Process { return []codexdiscovery.Process{{PID: cmd.Process.Pid}} }) // a CLI: no endpoint

	n.codexPool.Discover()
	s := byID(listSessions(t, n))[startThread]
	if s.Capabilities == nil || s.Capabilities.Send || s.Status != proto.StatusWorking || !strings.HasPrefix(s.ReadOnlyReason, codexHolderCLI) {
		t.Fatalf("running CLI's thread: status %q reason %q caps %+v", s.Status, s.ReadOnlyReason, s.Capabilities)
	}
	if n.handoff().Resumable(t.Context(), startThread, n.inspectList(nil)) {
		t.Fatal("resumable while a Codex holds its rollout")
	}
	// The list's scan may be up to 30 seconds old: a resume looks again.

	fixtureHolder(n, "", "")

	if !n.handoff().HeldNow(path) {
		t.Fatal("a resume does not see the CLI holding the rollout")
	}
}

// The process scan finds codex.exe, reads CODEX_HOME and the herdr pane from its environment, and app-server's
// --listen from its command line. A child named codex.exe (this test binary copied) plays it.
func TestScanCodexProcessesOSReadsCodexExe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex.exe")
	b, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, b, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "codex home")
	cmd := exec.Command(exe, "-test.run=^TestProcHelper$", "app-server", "--listen", "ws://127.0.0.1:4500")
	cmd.Env = append(os.Environ(), "PERSONA_PROC_HELPER=1", "CODEX_HOME="+home, "HERDR_PANE_ID=w1:p1", "OPENAI_API_KEY=never-kept")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var got *codexdiscovery.Process
	for deadline := time.Now().Add(10 * time.Second); got == nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		procs, ok := codexdiscovery.Scan()
		if !ok {
			t.Fatal("the scan could not read a codex.exe of this session")
		}
		if i := slices.IndexFunc(procs, func(p codexdiscovery.Process) bool { return p.PID == cmd.Process.Pid && p.Home != "" }); i >= 0 {
			got = &procs[i]
		}
	}
	if got == nil {
		t.Fatal("codex.exe not found")
	}
	if got.Home != home || got.Pane != "w1:p1" || got.Endpoint != "ws://127.0.0.1:4500" {
		t.Fatalf("got %+v", *got)
	}
}

func TestWindowsQueueWithoutFollower(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	profile := filepath.Join(home, ".codex")
	noFakeCodexBus(t)
	oldCLI := codexdesktop.CodexDesktopQueueCLI
	t.Cleanup(func() { codexdesktop.CodexDesktopQueueCLI = oldCLI })
	probes := 0
	codexdesktop.CodexDesktopQueueCLI = func(h string) string {
		probes++
		if h == profile {
			return "codex.exe"
		}
		return ""
	}
	if !codexdesktop.CodexDesktopAvailable(profile) || codexdesktop.CodexDesktopBusAvailable(profile) || codexdesktop.CodexDesktopAvailable("") {
		t.Fatal("queue availability must not imply a follower pipe")
	}
	const id = "11111111-2222-4333-8444-555555555555"
	codexdesktop.OpenCodexThread = func(got string) error {
		if got != id {
			t.Fatal(got)
		}
		return nil
	}
	if cli, queue, err := codexdesktop.StartCLI(profile, codexAppCLI); err != nil || !queue || cli != "codex.exe" {
		t.Fatalf("start CLI = %q, queue = %t, err = %v", cli, queue, err)
	}
	if _, _, err := codexdesktop.StartCLI(home, codexAppCLI); err == nil {
		t.Fatal("selected a CLI for a different profile")
	}
	src := codexdaemon.NewSource(profile, id, "")
	pass := newListRound()
	probes = 0
	if !pass.codex.desktopQueueAvailable(src) || !pass.codex.desktopQueueAvailable(src) || probes != 1 {
		t.Fatalf("expected one queue probe per home, got %d", probes)
	}
	if pass.codex.desktopQueueAvailable(codexdaemon.NewSource(profile, "invalid", "")) {
		t.Fatal("advertised send for an invalid thread")
	}
	if err := codexdesktop.OpenCodexQueueThread(t.Context(), "other.exe", src.Desktop()); err == nil {
		t.Fatal("accepted a different installation")
	}
	if err := codexdesktop.OpenCodexQueueThread(t.Context(), "codex.exe", src.Desktop()); err != nil {
		t.Fatal(err)
	}
}

// useCodexPipe points the App bus at name for the test (and forgets whether the last one was up). The App is never
// asked to open a thread either: codex:// would reach the user's App.
func useCodexPipe(t *testing.T, name string) {
	t.Helper()
	old, open := codexdesktop.CodexPipeName, codexdesktop.OpenCodexThread
	codexdesktop.CodexPipeName = func() string { return name }
	codexdesktop.OpenCodexThread = func(string) error { return fmt.Errorf("tests do not open codex:// links") }
	resetCodexPipeSeen()
	t.Cleanup(func() { codexdesktop.CodexPipeName, codexdesktop.OpenCodexThread = old, open; resetCodexPipeSeen() })
}

func listenFakeCodexBus(t *testing.T) (string, net.Listener) {
	return codexdriver.ListenBus(t, useCodexPipe)
}

// noFakeCodexBus: the App bus is a pipe nobody serves.
func noFakeCodexBus(t *testing.T) { useCodexPipe(t, codexdriver.PipeName()) }
