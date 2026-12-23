package nodekit

import (
	"slices"
	"testing"
	"time"
)

func TestWhoseProcess(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	min := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }
	p := func(pid, started int) Process { return Process{PID: pid, Start: min(started)} }
	unknown := Process{PID: 7}
	system, web := Process{PID: 2, Start: min(-900), Adopts: true}, Process{PID: 100, Start: min(-600), Shared: true}
	alone := VisitorSpan{Session: "alone", From: min(0), PID: 200, Alone: true}      // at work since
	shared := VisitorSpan{Session: "shared", From: min(0), Until: min(10), PID: 100} // in a process of several, for ten minutes
	gone := VisitorSpan{Session: "gone", From: min(0), Until: min(10)}
	for _, c := range []struct {
		name    string
		line    []Process
		spans   []VisitorSpan
		session string
		unsure  []string
		shared  bool
	}{
		{"in a process of its own", []Process{p(9, 5), p(200, 1), p(3, -50), system}, []VisitorSpan{alone, shared}, "alone", nil, false},
		{"the process itself", []Process{p(200, 1), system}, []VisitorSpan{alone}, "alone", nil, false},
		{"below a process of several sessions", []Process{p(9, 5), p(8, 5), web, system}, []VisitorSpan{shared}, "", []string{"shared"}, true},
		{"of either of two there", []Process{p(9, 5), web, system}, []VisitorSpan{shared, gone, alone}, "", []string{"shared", "gone"}, true},
		{"begun there before it", []Process{p(9, 5), p(8, -3), web, system}, []VisitorSpan{shared}, "", nil, false},
		{"begun there after it was at work", []Process{p(9, 12), web, system}, []VisitorSpan{shared}, "", nil, false},
		{"in a Pi started from there", []Process{p(9, 6), {PID: 300, Start: min(5), Shared: true}, p(8, 5), web, system}, []VisitorSpan{shared}, "", []string{"shared"}, true},
		{"its parent has ended", []Process{p(9, 5), system}, []VisitorSpan{gone}, "", []string{"gone"}, false},
		{"its parent has ended, below a child", []Process{p(9, 30), p(8, 5), system}, []VisitorSpan{gone}, "", []string{"gone"}, false},
		{"its parent has ended, begun later", []Process{p(9, 30), system}, []VisitorSpan{gone}, "", nil, false},
		{"of a program there before", []Process{p(9, 5), p(8, -1), system}, []VisitorSpan{gone, alone}, "", nil, false},
		{"started by nothing known, at no known time", []Process{unknown, system}, []VisitorSpan{gone, alone}, "", []string{"alone"}, false},
		{"not told", nil, []VisitorSpan{gone, alone}, "", []string{"alone"}, false},
		{"no visitor's session", []Process{p(9, 5), system}, nil, "", nil, false},
	} {
		session, unsure, inShared := WhoseProcess(c.line, c.spans)
		if session != c.session || !slices.Equal(unsure, c.unsure) || inShared != c.shared {
			t.Errorf("%s: %q, %q, %v; want %q, %q, %v", c.name, session, unsure, inShared, c.session, c.unsure, c.shared)
		}
	}
}

func TestVisitorSpan(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	hourAgo, dayAgo := now.Add(-time.Hour), now.Add(-24*time.Hour)
	run := VisitorRun{From: dayAgo, Seen: hourAgo, PID: 200, Start: "linux:5", Alone: true}
	runs := func(pid int, start string) bool { return pid == 200 && start == "linux:5" }
	reused := func(int, string) bool { return false }
	for _, c := range []struct {
		name            string
		run             VisitorRun
		listed, working bool
		up              time.Time
		still           func(int, string) bool
		open            bool
		pid             int
	}{
		{"at work", run, true, true, dayAgo, runs, true, 200},
		{"idle", run, true, false, dayAgo, runs, false, 200},
		{"idle, a message just sent", VisitorRun{From: dayAgo, Seen: now.Add(-time.Minute)}, true, false, dayAgo, runs, true, 0},
		{"its runtime is away", run, false, false, dayAgo, runs, true, 200},
		{"its process has ended", run, false, false, dayAgo, reused, false, 0},
		{"another process has its id", run, true, false, dayAgo, reused, false, 0},
		{"its process ended before the node started", run, false, false, now.Add(-time.Minute), reused, false, 0},
	} {
		s := c.run.Span("s", c.listed, c.working, c.up, now, c.still)
		if s.Until.IsZero() != c.open || s.PID != c.pid || s.Alone != (c.pid != 0) || !s.From.Before(c.run.From) {
			t.Errorf("%s: %+v; want open %v in process %d", c.name, s, c.open, c.pid)
		}
		if !c.open && (s.Until.Before(hourAgo) || s.Until.After(now)) {
			t.Errorf("%s: at work until %s", c.name, s.Until)
		}
	}
	if s := (VisitorRun{Seen: hourAgo}).Span("s", true, false, dayAgo, now, runs); s.From.Before(dayAgo.Add(-time.Minute)) {
		t.Errorf("a session of no known start counts from %s, before the node started", s.From)
	}
}
