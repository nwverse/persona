package convswitch

import (
	"errors"
	"fmt"
	"testing"
)

func failQueued(t *testing.T, c *Component, s *queuedSwitches, operation string) {
	t.Helper()
	s.busy, s.epoch = false, 2 // the conversation moved on another way
	if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != operation+" failed" {
		t.Fatalf("shown %q %v", shown(t, c), err)
	}
}

func intend(t *testing.T, c *Component, machine, id, msg string) {
	t.Helper()
	if err := c.Intend(t.Context(), machine, id, msg); err != nil {
		t.Fatal(err)
	}
}

// noted is the hold of message msg after the manager heard of it now.
func noted(t *testing.T, c *Component, msg string) Hold {
	t.Helper()
	intend(t, c, "server", "one", msg)
	hold, err := c.HoldOf(t.Context(), "server", "one", msg, true)
	if err != nil {
		t.Fatal(err)
	}
	return hold
}

// heldFor says a send of msg that begins now is kept from the connection.
func heldFor(t *testing.T, c *Component, machine, id, msg string) bool {
	t.Helper()
	hold, err := c.HoldOf(t.Context(), machine, id, msg, true)
	if err != nil {
		t.Fatal(err)
	}
	held, err := c.Queues(t.Context(), machine, id, hold, "a message", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// What was noted for a message is for its own computer, conversation and id, and nothing is saved without a switch.
func TestIntentIsOneMessagesOwn(t *testing.T) {
	c, s := queuedFixture(t)
	intend(t, c, "server", "one", "early")
	if state, found, err := c.Load(t.Context()); err != nil || found || len(state.Sends) != 0 {
		t.Fatalf("saved with no switch waiting: %+v %v", state, err)
	}
	queueOne(t, c, "op-1")
	intend(t, c, "server", "one", "m1")
	intend(t, c, "server", "two", "m2")
	intend(t, c, "elsewhere", "one", "m3")
	failQueued(t, c, s, "op-1")
	intend(t, c, "server", "one", "m1") // a later word of it changes nothing
	for _, of := range []struct {
		machine, id, msg string
		held             bool
	}{
		{"server", "one", "m1", true}, {"server", "two", "m1", false}, {"elsewhere", "one", "m1", false}, {"server", "one", "m2", false},
		{"server", "one", "m3", false}, {"server", "one", "early", false}, {"server", "one", "", false},
	} {
		if held := heldFor(t, c, of.machine, of.id, of.msg); held != of.held {
			t.Errorf("%+v: held %v", of, held)
		}
	}
}

// A full book takes no more messages, whatever the age of those it has: any can still come again.
func TestIntentsAreBounded(t *testing.T) {
	c, s := queuedFixture(t)
	queueOne(t, c, "op-1")
	for i := range maxIntents {
		intend(t, c, "server", "one", fmt.Sprint("m", i))
	}
	intend(t, c, "server", "one", "m0")
	if err := c.intend(t.Context(), "server", "one", "more"); !errors.Is(err, errManyIntents) {
		t.Fatalf("one too many: %v", err)
	}
	failQueued(t, c, s, "op-1")
	if !heldFor(t, c, "server", "one", "m0") {
		t.Fatal("the first of a full book was forgotten")
	}
}
