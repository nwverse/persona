//go:build !windows

package assistant

import (
	"bufio"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/osproc"
)

type stopRecords struct{}

func (stopRecords) HandOff(ps []*Process) []*Process { return ps }
func (stopRecords) Interrupted(*Process, string)     {}

// keptShell starts script under /bin/sh as a kept conversation's process, leading its own process group as
// spawnClaude's does, and returns once the script has printed its first line (whatever it set up is in place).
func keptShell(t *testing.T, k *Resident, id, script string) *Process {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = osproc.GroupAttr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		_ = osproc.StopGroup(cmd.Process.Pid, true)
		_ = cmd.Wait()
		t.Fatalf("%s did not start: %v", id, err)
	}
	p := NewProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Cmd: cmd, Stdin: stdin, Born: time.Now()}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	p.WatchedOn(nil, nil, false)
	p.Started()
	go func() { _ = cmd.Wait(); p.Ended(); p.ExitHandled() }()
	t.Cleanup(func() {
		if p.Alive() {
			_ = osproc.StopGroup(cmd.Process.Pid, true)
		}
		select {
		case <-p.Exited():
		case <-time.After(10 * time.Second):
			t.Errorf("%s still running after SIGKILL", id)
		}
	})
	NewSeat(k, nil, nil, nil).Keep(p)
	return p
}

// exitSignal is the signal that ended p, or 0 if it exited on its own; p has exited.
func exitSignal(t *testing.T, p *Process) syscall.Signal {
	t.Helper()
	ws, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("%s: no wait status", p.ID())
	}
	if !ws.Signaled() {
		return 0
	}
	return ws.Signal()
}

// A kept conversation that ignores SIGTERM is killed before the end returns: the resident node exits or execs right
// after it, and the delayed SIGKILL stop() leaves to a goroutine would die with the node, leaving the conversation
// running orphaned. One that ends on SIGTERM next to it is not killed.
func TestStopAllKillsAConversationThatIgnoresTerm(t *testing.T) {
	grace, killWait := 200*time.Millisecond, 10*time.Second
	k := newTestResident()
	stubborn := keptShell(t, k, "11111111-2222-3333-4444-000000000021", `trap '' TERM; echo ready; exec sleep 60`)
	polite := keptShell(t, k, "11111111-2222-3333-4444-000000000022", `echo ready; exec cat`)

	if left := k.End(stopRecords{}, grace, killWait); left != 0 {
		t.Fatalf("%d conversations still alive", left)
	}
	if stubborn.Alive() || polite.Alive() {
		t.Fatal("the end returned before exit")
	}
	if sig := exitSignal(t, stubborn); sig != syscall.SIGKILL {
		t.Fatalf("the conversation ignoring SIGTERM ended by %v, want SIGKILL", sig)
	}
	if exitSignal(t, polite) == syscall.SIGKILL {
		t.Fatal("a conversation that ends on SIGTERM was killed")
	}
}

// Conversations that end when asked are waited for, not killed: the end returns once they have exited, without
// waiting out its grace.
func TestStopAllReturnsOnceConversationsEnd(t *testing.T) {
	grace, killWait := time.Minute, 10*time.Second
	k := newTestResident()
	ps := []*Process{
		keptShell(t, k, "11111111-2222-3333-4444-000000000023", `echo ready; exec cat`),
		keptShell(t, k, "11111111-2222-3333-4444-000000000024", `echo ready; exec cat`),
	}

	start := time.Now()
	if left := k.End(stopRecords{}, grace, killWait); left != 0 {
		t.Fatalf("%d conversations still alive", left)
	}
	if d := time.Since(start); d >= grace {
		t.Fatalf("the end took %s: it waited out its grace", d)
	}
	for _, p := range ps {
		if p.Alive() {
			t.Fatal("the end returned before exit")
		}
		if sig := exitSignal(t, p); sig == syscall.SIGKILL {
			t.Fatalf("%s was killed although it ended when asked", p.ID())
		}
	}
	if !(seatAt(k, "next").Holder(ps[0].ID()) == nil && seatAt(k, "next").Holder(ps[1].ID()) == nil) {
		t.Fatal("the end left conversations kept")
	}
}
