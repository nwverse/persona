//go:build unix

package runtimereg

import (
	"os"
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

// What a runtime said of its processes counts while each is the very process it said: a list with none, with what is no
// process, or with one that has ended tells nothing, and a PID that could not be identified is not another process's later.
func TestReportedProcessesCountWhileTheyAreCurrent(t *testing.T) {
	self := os.Getpid()
	for _, c := range []struct {
		pids []int
		want bool
	}{{nil, false}, {[]int{}, false}, {[]int{0}, false}, {[]int{-1, 0}, false}, {[]int{40, 0}, false}, {[]int{40, self}, false}, {[]int{40, 41, 40}, true}} {
		if got := WholeHostPIDs(c.pids, self); got != c.want {
			t.Errorf("WholeHostPIDs(%v) = %v", c.pids, got)
		}
	}
	still := func(id osproc.ProcIdentity, pid int) bool { return id.StillIs(pid) }
	one, two := exec.Command("sleep", "60"), exec.Command("sleep", "60")
	for _, cmd := range []*exec.Cmd{one, two} {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	pids := []int{one.Process.Pid, two.Process.Pid}
	ids := IdentifyPIDs(pids, nil, osproc.Identify, still)
	if !Current(pids, ids, still) || Gone(pids, ids) {
		t.Error("two that run are not current")
	}
	_ = one.Process.Kill()
	_ = one.Wait()
	if Current(pids, ids, still) || Gone(pids, ids) || !Gone(pids[:1], ids) {
		t.Error("one of two ended: neither current nor gone")
	}
	if late := IdentifyPIDs(pids[:1], nil, osproc.Identify, still); Current(pids[:1], late, still) || Gone(pids[:1], late) {
		t.Error("one that had ended when it was said is current, or known to have been there")
	}
	if Current(nil, nil, still) || Gone(nil, nil) {
		t.Error("none is current, or gone")
	}
	if !PIDMatches(pids[0], nil, osproc.Identify, still) || PIDMatches(pids[1], nil, osproc.Identify, still) {
		t.Error("a PID nothing was read of is another process's")
	}
}
