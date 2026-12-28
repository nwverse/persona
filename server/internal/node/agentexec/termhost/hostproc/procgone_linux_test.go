//go:build linux

package hostproc

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
)

// A process killed but not reaped yet is a zombie whose /proc entry still has its start: that is
// gone, as is one reaped.
func TestProcGoneZombieAndReaped(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	pid := cmd.Process.Pid
	start := procinfo.StartMark(pid)
	if start == "" || ProcGone(pid, start) {
		t.Fatalf("a running process reads as gone (start %q)", start)
	}
	if !ProcGone(pid, "linux:1") {
		t.Fatal("another start (a reused pid) is not gone")
	}
	_ = cmd.Process.Signal(syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		f, err := procinfo.Stat(pid)
		if err == nil && len(f) > 0 && f[0] == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for zombie")
		}
		<-tick.C
	}
	if !ProcGone(pid, start) {
		t.Fatal("a zombie reads as alive")
	}
	_ = cmd.Wait()
	if !ProcGone(pid, start) {
		t.Fatal("a reaped process reads as alive")
	}
}
