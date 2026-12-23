package nodekit

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWhoseProcess(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	min := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }
	p := func(pid, started int) Process { return Process{pid: pid, start: min(started)} }
	unknown := Process{pid: 7}
	system, web := Process{pid: 2, start: min(-900), adopts: true}, Process{pid: 100, start: min(-600), shared: true}
	alone := VisitorSpan{session: "alone", from: min(0), pid: 200, alone: true}      // at work since
	shared := VisitorSpan{session: "shared", from: min(0), until: min(10), pid: 100} // in a process of several, for ten minutes
	gone := VisitorSpan{session: "gone", from: min(0), until: min(10)}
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
		{"in a Pi started from there", []Process{p(9, 6), {pid: 300, start: min(5), shared: true}, p(8, 5), web, system}, []VisitorSpan{shared}, "", []string{"shared"}, true},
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
	self, mark := os.Getpid(), procinfo.StartMark(os.Getpid())
	if mark == "" {
		t.Skip("the system does not tell when a process started")
	}
	run := VisitorRun{from: dayAgo, seen: hourAgo, pid: self, start: mark, alone: true}
	reused := run // another process has its id
	reused.start = "linux:1"
	for _, c := range []struct {
		name   string
		run    VisitorRun
		status string // "" not listed
		up     time.Time
		open   bool
		pid    int
	}{
		{"at work", run, proto.StatusWorking, dayAgo, true, self},
		{"idle", run, proto.StatusIdle, dayAgo, false, self},
		{"idle, a message just sent", *VisitorRun{from: dayAgo, seen: hourAgo}.Sent(now.Add(-time.Minute)), proto.StatusIdle, dayAgo, true, 0},
		{"its runtime is away", run, "", dayAgo, true, self},
		{"its process has ended", reused, "", dayAgo, false, 0},
		{"another process has its id", reused, proto.StatusIdle, dayAgo, false, 0},
		{"its process ended before the node started", reused, "", now.Add(-time.Minute), false, 0},
	} {
		s := c.run.Span("s", proto.Session{Status: c.status}, c.status != "", c.up, now)
		if s.until.IsZero() != c.open || s.pid != c.pid || s.alone != (c.pid != 0) || !s.from.Before(c.run.from) {
			t.Errorf("%s: %+v; want open %v in process %d", c.name, s, c.open, c.pid)
		}
		if !c.open && (s.until.Before(hourAgo) || s.until.After(now)) {
			t.Errorf("%s: at work until %s", c.name, s.until)
		}
	}
	if s := (VisitorRun{seen: hourAgo}).Span("s", proto.Session{}, true, dayAgo, now); s.from.Before(dayAgo.Add(-time.Minute)) {
		t.Errorf("a session of no known start counts from %s, before the node started", s.from)
	}
	b, err := json.Marshal(run)
	var kept VisitorRun
	if err != nil || json.Unmarshal(b, &kept) != nil || kept != run {
		t.Errorf("kept as %s, read back as %+v (%v)", b, kept, err)
	}
}
