//go:build windows && focuslab

package focusbox

import (
	"errors"
	"testing"
)

func TestControlTransitions(t *testing.T) {
	s, target := setup(t)
	command := func(c Command, ok bool) View {
		t.Helper()
		v, e := s.Control(target, c, nil)
		if ok != (e == nil) {
			t.Fatalf("%s: %v", c.Action, e)
		}
		return v
	}
	v := command(Command{Action: "status"}, true)
	if !v.Enabled || len(v.Rows) != 1 || v.Rows[0].State != Held {
		t.Fatal(v)
	}
	old := v.Revision
	command(Command{Action: "disable", Revision: old}, false)
	v = command(Command{Action: "cancel", ID: "m", Revision: old}, true)
	command(Command{Action: "disable", Revision: old}, false)
	v = command(Command{Action: "disable", Revision: v.Revision}, true)
	if v.Enabled {
		t.Fatal(v)
	}
	if _, e := s.Hold(target, "x", "ordinary"); !errors.Is(e, ErrBlocked) {
		t.Fatal(e)
	}
	command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "ordinary"}, false)
	v = command(Command{Action: "enable", Revision: v.Revision}, true)
	v = command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "private"}, true)
	v = command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "private"}, true)
	if len(v.Rows) != 2 || v.Rows[1].State != Held {
		t.Fatal(v)
	}
	command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "changed"}, false)
	f := &fake{}
	manual := func(b Box, id, a string) error { _, e := s.Manual(b, id, a, f); return e }
	v, e := s.Control(target, Command{Action: "release-once", ID: "x", Revision: v.Revision}, manual)
	if e != nil || v.Rows[1].State != Queued || f.calls.Load() != 1 {
		t.Fatal(v, e)
	}
	command(Command{Action: "disable", Revision: v.Revision}, false)
	f.found = Consumed
	v, e = s.Control(target, Command{Action: "check", ID: "x", Revision: v.Revision}, manual)
	if e != nil || v.Rows[1].State != Consumed || f.calls.Load() != 1 {
		t.Fatal(v, e)
	}
	command(Command{Action: "disable", Revision: v.Revision}, true)
}
