package keepawake

import (
	"runtime"
	"sync"
)

// EXECUTION_STATE flags of SetThreadExecutionState.
const (
	esSystemRequired  uint32 = 0x00000001
	esDisplayRequired uint32 = 0x00000002
	esContinuous      uint32 = 0x80000000
)

// executionThread is the one OS thread all execution states are set and cleared on: a continuous state belongs to the
// thread that set it, and goes with the process.
type executionThread struct {
	once  sync.Once
	calls chan func()
}

func (t *executionThread) run(f func()) {
	t.once.Do(func() {
		t.calls = make(chan func())
		go func() {
			runtime.LockOSThread()
			for call := range t.calls {
				call()
			}
		}()
	})
	t.calls <- f
}

// hold keeps the state until released; a Hold has one at a time. nil: set refused.
func (t *executionThread) hold(set func(flags uint32) bool) (release func()) {
	ok := make(chan bool, 1)
	t.run(func() { ok <- set(esContinuous | esSystemRequired | esDisplayRequired) })
	if !<-ok {
		return nil
	}
	return sync.OnceFunc(func() { t.run(func() { set(esContinuous) }) })
}
