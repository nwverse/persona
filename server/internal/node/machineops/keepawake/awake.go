// Package keepawake holds off idle sleep while this computer is operated or its screen is watched
// (docs/extensions/computer-use.md "Locking, preventing sleep and per-App approval").
//
// One hold at a time, kept past the last operation and for as long as any viewer is connected, then let go. No system
// setting is changed and nothing is unlocked: each hold belongs to this process and goes with it.
//
// macOS uses caffeinate, Windows SetThreadExecutionState, Linux systemd-inhibit; elsewhere nothing is held.
//
//persona:layer application
package keepawake

import (
	"sync"
	"time"
)

// Hold is this computer's keep-awake hold.
type Hold struct {
	mu         sync.Mutex
	goos       string
	caffeinate string
	after      time.Duration // how long the last operation holds, and how far ahead a watched screen does
	cur        *lease
	ends       time.Time // when cur lets go by itself
	opsUntil   time.Time
	watching   int
	renew      *time.Timer
	thread     executionThread // Windows
}

type lease struct {
	release func()
	lasting bool // held until released (Windows, Linux); a caffeinate lets go by itself and is replaced
}

// New is a hold on a computer running goos; caffeinate is the program a Mac uses.
func New(goos, caffeinate string, after time.Duration) *Hold {
	return &Hold{goos: goos, caffeinate: caffeinate, after: after}
}

// Operated records an operation on this computer now.
func (h *Hold) Operated() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.opsUntil = time.Now().Add(h.after)
	h.reconcile()
}

// Watch records that a viewer connected; done, when it leaves.
func (h *Hold) Watch() (done func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watching++
	h.reconcile()
	return sync.OnceFunc(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.watching--
		h.reconcile()
	})
}

// Forget drops the operations' hold; a screen still watched keeps its own.
func (h *Hold) Forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.opsUntil = time.Time{}
	h.reconcile()
}

// Held is how long the current hold has left; 0 when there is none.
func (h *Hold) Held() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cur == nil {
		return 0
	}
	return time.Until(h.ends)
}

// reconcile holds what is wanted now (h.mu held): while watched, h.after ahead, renewed shortly before it ends
// (a tenth of it, at most a minute); else until h.after past the last operation; nothing once that has passed.
func (h *Hold) reconcile() {
	if h.renew != nil {
		h.renew.Stop()
		h.renew = nil
	}
	now := time.Now()
	want := h.opsUntil
	if h.watching > 0 {
		want = now.Add(h.after)
	}
	if !want.After(now) {
		if h.cur != nil {
			h.cur.release()
			h.cur = nil
		}
		return
	}
	margin := min(h.after/10, time.Minute)
	switch {
	case h.cur != nil && h.cur.lasting:
		h.ends = want
	case h.cur == nil || h.ends.Before(want.Add(-margin)) || h.ends.After(want.Add(margin)):
		h.start(want.Sub(now))
	}
	switch {
	case h.cur == nil: // could not be taken: ask again
		h.later(h.retry())
	case h.watching == 0:
		if h.cur.lasting {
			h.later(time.Until(h.ends))
		}
	case !h.cur.lasting: // a renewal that failed asks again, not at once
		h.later(max(h.retry(), time.Until(h.ends.Add(-margin))))
	}
}

// retry is how soon a hold that could not be taken or renewed is asked for again.
func (h *Hold) retry() time.Duration { return min(h.after/20, 30*time.Second) }

// later reconciles again in d (h.mu held).
func (h *Hold) later(d time.Duration) {
	if h.renew != nil {
		h.renew.Stop()
	}
	h.renew = time.AfterFunc(d, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.reconcile()
	})
}

// start takes a hold for d, then lets the one before go (no gap between them).
func (h *Hold) start(d time.Duration) {
	secs := int((d + time.Second - 1) / time.Second)
	next := &lease{lasting: h.goos != "darwin"}
	ended := func() { // the hold ran out or its program died; called from another goroutine
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.cur != next {
			return
		}
		h.cur = nil
		if h.watching > 0 || h.opsUntil.After(time.Now()) { // still wanted: try again, not at once
			h.later(h.retry())
		}
	}
	switch h.goos {
	case "darwin":
		next.release = holdCaffeinate(h.caffeinate, secs, ended)
	case "windows":
		next.release = h.thread.hold(setExecutionState)
	case "linux":
		next.release = holdInhibit(ended)
	}
	if next.release == nil {
		return
	}
	old := h.cur
	h.cur, h.ends = next, time.Now().Add(time.Duration(secs)*time.Second)
	if old != nil {
		old.release()
	}
}
