package fastsend

import "sync"

// ActiveOps tracks client operation IDs currently being admitted or executed inside this Hub process.
// Promoting an admit handle to an execute handle happens under the same lock so there is zero gap
// between BeginClientOp returning and executeClientOp starting.
type ActiveOps struct {
	mu    sync.Mutex
	admit map[string]int
	exec  map[string]int
}

// EnterAdmit records an in-flight BeginClientOp admission for id and returns a release function
// plus a promote function that atomically transfers the handle from admit to exec.
func (a *ActiveOps) EnterAdmit(id string) (promote func() func(), done func()) {
	if id == "" {
		return func() func() { return func() {} }, func() {}
	}
	a.mu.Lock()
	if a.admit == nil {
		a.admit = map[string]int{}
	}
	a.admit[id]++
	a.mu.Unlock()

	var released sync.Once
	releaseAdmitLocked := func() {
		if n := a.admit[id]; n <= 1 {
			delete(a.admit, id)
		} else {
			a.admit[id] = n - 1
		}
	}
	done = func() {
		released.Do(func() {
			a.mu.Lock()
			releaseAdmitLocked()
			a.mu.Unlock()
		})
	}
	promote = func() func() {
		var promoted bool
		released.Do(func() {
			a.mu.Lock()
			releaseAdmitLocked()
			if a.exec == nil {
				a.exec = map[string]int{}
			}
			a.exec[id]++
			promoted = true
			a.mu.Unlock()
		})
		if !promoted {
			return a.BeginExec(id)
		}
		var execDone sync.Once
		return func() {
			execDone.Do(func() {
				a.mu.Lock()
				if n := a.exec[id]; n <= 1 {
					delete(a.exec, id)
				} else {
					a.exec[id] = n - 1
				}
				a.mu.Unlock()
			})
		}
	}
	return promote, done
}

// BeginExec marks id as actively executing in this Hub process and returns a release function.
func (a *ActiveOps) BeginExec(id string) func() {
	if id == "" {
		return func() {}
	}
	a.mu.Lock()
	if a.exec == nil {
		a.exec = map[string]int{}
	}
	a.exec[id]++
	a.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			if n := a.exec[id]; n <= 1 {
				delete(a.exec, id)
			} else {
				a.exec[id] = n - 1
			}
			a.mu.Unlock()
		})
	}
}

// HasActive reports whether any goroutine in this Hub process is currently admitting or executing id.
func (a *ActiveOps) HasActive(id string) bool {
	if id == "" {
		return false
	}
	a.mu.Lock()
	active := a.exec[id] > 0 || a.admit[id] > 0
	a.mu.Unlock()
	return active
}
