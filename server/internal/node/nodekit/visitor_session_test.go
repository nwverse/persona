package nodekit

import (
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// A visitor's session may ask until something shows it over. Time alone, or not knowing, never does, and what is known of it
// since brings it back.
func TestVisitorMayAskUntilShownOver(t *testing.T) {
	now := time.Now()
	days, hour, minute := now.Add(-72*time.Hour), now.Add(-61*time.Minute), now.Add(-time.Minute)
	yes, no := func() bool { return true }, func() bool { return false }
	for _, c := range []struct {
		what string
		seen bool
		last time.Time
		gone func() bool
		over []time.Time
		want bool
	}{
		{"nothing known since days ago", false, days, no, nil, true},
		{"nothing ever known", false, time.Time{}, no, nil, true},
		{"seen, though archived", true, days, yes, []time.Time{minute}, true},
		{"seen no more, read whole", false, hour, yes, nil, false},
		{"seen no more just after a message", false, minute, yes, nil, true},
		{"archived since", false, days, no, []time.Time{{}, minute}, false},
		{"archived just after a message", false, minute, no, []time.Time{now}, false},
		{"a message since it was archived", false, minute, no, []time.Time{hour}, true},
		{"never archived, the computer's start not known", false, days, no, []time.Time{{}, {}}, true},
	} {
		if got := VisitorMayAsk(c.seen, c.last, now, c.gone, c.over...); got != c.want {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}

func TestExitsTellsOneThatEndedFromOneNeverSeen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("starts sleep")
	}
	var e Exits
	if e.Exited("s", 0) {
		t.Error("one never seen has ended")
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if e.Exited("s", cmd.Process.Pid) || e.Exited("s", 0) {
		t.Error("one that runs has ended, listed or not")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if !e.Exited("s", 0) || e.Exited("other", 0) {
		t.Error("the one that ended is not told")
	}
}

// What a visitor's start whose answer was lost made is told by the runtime, the folder and being new; an owner's start under
// way there leaves it open.
func TestMadeByALostVisitorStart(t *testing.T) {
	var v VisitorStarts
	before := map[string]bool{"old": true}
	s := v.Begin("rt", "given", before, true).In("/work")
	if v.Made("rt", "new", "/work") {
		t.Error("made by a start not answered yet")
	}
	s.End(false, true)
	owners := v.Begin("rt", "mine", nil, false).In("/work")
	if v.Made("rt", "new", "/work") {
		t.Error("made by the visitor's while the owner's may have")
	}
	owners.End(false, false)
	for _, c := range []struct {
		scope, session, cwd string
		want                bool
	}{{"rt", "new", "/work", true}, {"rt", "old", "/work", false}, {"rt", "new", "/home", false}, {"other", "new", "/work", false}} {
		if got := v.Made(c.scope, c.session, c.cwd); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// A visitor's start under way on a runtime is known to the node made for the next hub connection, and to the next process of
// the node as one whose answer was lost. An owner's, and one long ago, are not kept.
func TestVisitorStartsOutliveTheNode(t *testing.T) {
	dir := t.TempDir()
	open := func() *VisitorStarts {
		v := new(VisitorStarts)
		v.Share(dir)
		return v
	}
	restarted := func() *VisitorStarts {
		visitorBooks.Lock()
		delete(visitorBooks.in, dir)
		visitorBooks.Unlock()
		return open()
	}
	asks := func(when string, v *VisitorStarts, session string, want bool) {
		t.Helper()
		if _, may := v.Asks("rt", session); may != want {
			t.Errorf("%s: %q may be a visitor's %v", when, session, may)
		}
	}
	first := open()
	s := first.Begin("rt", "given", map[string]bool{"old": true}, true).In("/work")
	first.Begin("rt2", "mine", nil, false)
	next := open()
	asks("the next connection", next, "new", true)
	asks("the next connection", next, "old", false)
	if next.Made("rt", "new", "/work") {
		t.Error("made by a start that goes on")
	}
	after := restarted()
	asks("the next process", after, "new", true)
	asks("the next process", after, "old", false)
	if _, gave := after.Gave("rt2", "mine"); gave || !after.Made("rt", "new", "/work") {
		t.Error("the next process has the owner's start, or not what the visitor's made")
	}
	s.End(false, false) // answered in the process before: it is not in this one's book
	if v := restarted(); v.Any() {
		t.Error("an answered start is kept")
	}
	late := open().Begin("rt", "late", map[string]bool{}, true)
	late.began = time.Now().Add(-2 * lostStartFor)
	late.In("/work")
	if v := restarted(); v.Any() {
		t.Error("a start of long ago is kept")
	}
}
