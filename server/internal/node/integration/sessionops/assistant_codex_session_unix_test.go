//go:build !windows

package sessionops_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"golang.org/x/sys/unix"
)

func TestCodexAssistantOwnSessionAndGroupCleanup(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	n.installCodex()
	cwd := filepath.Join(filepath.Dir(n.socket), identity.SpaceHealth)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	rep := n.call("assistant.send", map[string]any{"launcher": "codex", "cwd": cwd, "text": ""})
	id := startAssistantReplyOf(t, rep).SessionID
	p := n.node.Assistants().Session(id)
	if p == nil {
		t.Fatal("missing running codex assistant process")
	}
	t.Cleanup(func() { p.Stop(); p.WaitExitDone() })
	var pid int
	if rp := p.RunnerProc(); rp != nil {
		pid = rp.Meta().ChildPID
	} else if cmd := p.StartedWith().Cmd; cmd != nil && cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	if pid <= 0 {
		t.Fatal("missing codex child pid")
	}
	if sid, err := unix.Getsid(pid); err != nil || sid != pid {
		t.Fatalf("session = %d, %v; want child session %d without the Hub's controlling terminal", sid, err, pid)
	}
	if pgid, err := unix.Getpgid(pid); err != nil || pgid != pid {
		t.Fatalf("process group = %d, %v; want child group %d", pgid, err, pid)
	}
	if closeRep := n.ask("session.close", id, nil); closeRep.result == "" {
		t.Fatalf("session.close: %+v", closeRep)
	}
	select {
	case <-p.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("stopping the assistant did not reap its process")
	}
}
