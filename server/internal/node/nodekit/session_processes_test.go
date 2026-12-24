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
		{"kept from before, moved since", []list{{of(other), false, []proto.Session{runs}}}, visitorProcess(parent, true), other, false},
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
