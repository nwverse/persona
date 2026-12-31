package keepawake

import (
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Windows cannot run here: a stand-in for SetThreadExecutionState shows that each state is cleared on the OS thread
// that set it, that it stays while any viewer is connected, and that the last one leaving clears it.
func TestWindowsSetsAndClearsOnOneThread(t *testing.T) {
	type call struct {
		tid   int
		flags uint32
	}
	var mu sync.Mutex
	var calls []call
	got := func() []call { mu.Lock(); defer mu.Unlock(); return slices.Clone(calls) }
	old := setExecutionState
	setExecutionState = func(flags uint32) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call{syscall.Gettid(), flags})
		return true
	}
	t.Cleanup(func() { setExecutionState = old })

	h := New("windows", "", time.Second)
	first, second := h.Watch(), h.Watch()
	first()
	<-time.After(2 * time.Second) // watched past the window
	const on = esContinuous | esSystemRequired | esDisplayRequired
	for _, c := range got() {
		if c.flags != on {
			t.Fatalf("cleared while a viewer is connected: %+v", got())
		}
	}
	second()
	eventually(t, "cleared", func() bool { c := got(); return c[len(c)-1].flags == esContinuous })
	for _, c := range got() {
		if c.tid != got()[0].tid {
			t.Fatalf("more than one thread: %+v", got())
		}
	}
	if h.Held() != 0 {
		t.Fatal(h.Held())
	}
}
