package nodekit

import (
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// testProcess is a process that runs until the test ends.
func testProcess(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

func TestSessionProcesses(t *testing.T) {
	parent, child, other := testProcess(t), testProcess(t), testProcess(t)
	runs, not := proto.Session{SessionID: "s", Status: proto.StatusIdle}, proto.Session{SessionID: "s", Status: proto.StatusOffline}
	second := proto.Session{SessionID: "s2", Status: proto.StatusWorking}
	of := func(line ...int) RuntimeProcess { return NewRuntimeProcess(line) }
	pi := of(parent)
	type list struct {
		p    RuntimeProcess
		own  bool
		rows []proto.Session
	}
	for _, c := range []struct {
		name  string
		lists []list
		kept  string
		pid   int
		alone bool
	}{
		{"none listed", nil, "", 0, false},
		{"a terminal's own", []list{{pi, true, []proto.Session{runs}}}, "", parent, true},
		{"one of several", []list{{pi, true, []proto.Session{runs, second}}}, "", parent, false},
		{"in a process of many", []list{{pi, false, []proto.Session{runs}}}, "", parent, false},
		{"listed by a command's runtime", []list{{pi, true, []proto.Session{runs}}, {of(child, other, parent), false, []proto.Session{runs, second}}}, "", parent, true},
		{"moved to another process", []list{{pi, true, []proto.Session{runs}}, {of(other), false, []proto.Session{runs}}}, "", other, false},
		{"known elsewhere, not running there", []list{{pi, true, []proto.Session{runs}}, {of(other), false, []proto.Session{not}}}, "", parent, true},
		{"not running", []list{{pi, false, []proto.Session{not}}}, "", 0, false},
		{"not running, then listed by a command's runtime", []list{{pi, false, []proto.Session{not}}, {of(child, parent), false, []proto.Session{runs}}}, "", parent, false},
		{"listed no more", []list{{pi, true, []proto.Session{runs}}, {pi, true, []proto.Session{second}}}, "", 0, false},
		{"in the place of one that had listed none", []list{{of(child, parent).InPlaceOf(pi, "pi", "pi-1"), false, []proto.Session{runs}}}, "", parent, true},
		{"in the place of a program that is no parent", []list{{of(child, other).InPlaceOf(pi, "pi", "pi-1"), false, []proto.Session{runs}}}, "", child, false},
		{"kept from before", nil, visitorProcess(parent, true), parent, true},
		{"kept from before, its runtime runs it no more", []list{{pi, true, []proto.Session{second}}}, visitorProcess(parent, true), 0, false},
		{"kept from before, listed by a command's runtime", []list{{of(child, parent), false, []proto.Session{runs}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, listed in the place of a command's runtime", []list{{of(child, other, parent).InPlaceOf(of(other, parent), "pi", "pi-1"), false, []proto.Session{runs}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, moved since", []list{{of(other), false, []proto.Session{runs}}}, visitorProcess(parent, true), other, false},
		{"kept from before, listed elsewhere as not running", []list{{of(other), false, []proto.Session{not}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, listed elsewhere as not running, then by its own", []list{{of(other), false, []proto.Session{not}}, {pi, true, []proto.Session{runs}}}, visitorProcess(parent, true), parent, true},
		{"kept from before, listed elsewhere as not running, its runtime runs it no more", []list{{of(other), false, []proto.Session{not}}, {pi, true, []proto.Session{second}}}, visitorProcess(parent, true), 0, false},
		{"a process the system does not tell", []list{{of(0), false, []proto.Session{runs}}, {RuntimeProcess{}, false, []proto.Session{runs}}}, "", 0, false},
	} {
		var s SessionProcesses
		for _, l := range c.lists {
			s.List(l.p, l.own, listOf(l.rows))
		}
		for range 2 { // asked again, it says the same
			if pid, alone := VisitorProcessRunning(s.Where("s", c.kept)); pid != c.pid || alone != c.alone {
				t.Errorf("%s: in %d, alone %v, want %d, %v", c.name, pid, alone, c.pid, c.alone)
			}
		}
	}
}

func TestSessionProcessThatHasEnded(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	next := testProcess(t)
	var s SessionProcesses
	rows := []proto.Session{{SessionID: "s", Status: proto.StatusIdle}}
	s.List(NewRuntimeProcess([]int{cmd.Process.Pid, os.Getpid()}), true, listOf(rows))
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if kept := s.Where("s", ""); kept != "" {
		t.Errorf("runs in %q, which ended", kept)
	}
	s.List(NewRuntimeProcess([]int{next, cmd.Process.Pid}), true, listOf(rows))
	if pid, _ := VisitorProcessRunning(s.Where("s", "")); pid != next {
		t.Errorf("runs in %s, want %s", strconv.Itoa(pid), strconv.Itoa(next))
	}
}

func listOf(rows []proto.Session) func(add func([]proto.Session)) {
	return func(add func([]proto.Session)) { add(rows) }
}

// What is recorded of a process goes once that has ended, and does not stand before one kept from before that runs.
func TestSessionProcessesOfThoseThatEndedGo(t *testing.T) {
	start := func() *exec.Cmd {
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Skip(err)
		}
		return cmd
	}
	end := func(cmd *exec.Cmd) { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	row := func(id string) func(func([]proto.Session)) {
		return listOf([]proto.Session{{SessionID: id, Status: proto.StatusWorking}})
	}
	lasting := testProcess(t)
	var s SessionProcesses
	s.List(NewRuntimeProcess([]int{lasting}), true, row("lasting"))
	for i := range 10 {
		cmd := start()
		s.List(NewRuntimeProcess([]int{cmd.Process.Pid}), true, row(strconv.Itoa(i)))
		end(cmd)
	}
	s.List(NewRuntimeProcess([]int{testProcess(t)}), true, row("last"))
	if len(s.at) != 2 || len(s.heard) != 2 {
		t.Errorf("keeps %d sessions of %d processes, want those of the 2 that run", len(s.at), len(s.heard))
	}
	if pid, _ := VisitorProcessRunning(s.Where("lasting", "")); pid != lasting {
		t.Errorf("the one that runs is in %d, want %d", pid, lasting)
	}
	cmd := start()
	s.List(NewRuntimeProcess([]int{cmd.Process.Pid}), true, row("moved"))
	end(cmd)
	before := visitorProcess(testProcess(t), true)
	if got := s.Where("moved", before); got != before {
		t.Errorf("in %q, want the one kept from before that runs, %q", got, before)
	}
}
