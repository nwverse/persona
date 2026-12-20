// Package agyresume drives the one automatic Send Now that restarts an
// Antigravity runtime's durable queue after a hub/node slot switch.
//
// The companion restores a killed turn's journal entries behind the
// recovered-resume barrier: the runtime deliberately does not dispatch them
// until an explicit session.queue.send_now validates the resume key, settings
// fingerprint and write authority. The node performs that same RPC on the
// owner's behalf once the reconnecting inventory is idle, so the runtime's
// fail-closed contract is unchanged and the owner does not have to tap Send
// Now after a deploy. A real user Stop clears the journal, and a user close
// projects the row stopped with StopCause=user, so the queues eligible here are
// the restart-cut ones, not a deliberately held Stop queue.
package agyresume

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// SendNow performs one session.queue.send_now RPC for a conversation on a live
// runtime connection. The node shell supplies it so this package stays free of
// the concrete runtimeConn/rpc wiring.
type SendNow func(sessionID string) error

// Options tunes the retry window; tests shorten it.
type Options struct {
	MaxAttempts int
	Backoff     []time.Duration
}

// DefaultOptions is the production cold-start retry budget.
func DefaultOptions() Options {
	return Options{MaxAttempts: 3, Backoff: []time.Duration{80 * time.Millisecond, 250 * time.Millisecond}}
}

// Evaluate reports whether a projected row is a restart-recovered runtime queue
// that may be driven through the same validation as an explicit Send Now.
// stopCause is the node-state provenance (proto.StopCause empty when unknown).
func Evaluate(s proto.Session, stopCause proto.StopCause) bool {
	if len(s.Queued) == 0 {
		return false
	}
	caps := s.Capabilities
	if caps == nil || caps.QueueSendNow == nil || !*caps.QueueSendNow {
		return false
	}
	if s.Status != proto.StatusIdle && s.Status != proto.StatusDone {
		return false
	}
	if s.Starting || s.BackgroundWorking || s.BackgroundWaiting || s.PendingInteractions > 0 ||
		s.State == proto.StateNeedsYou || s.Archived {
		return false
	}
	if caps.StopCause == proto.StopUser || caps.StopCause == proto.StopExit ||
		stopCause == proto.StopUser || stopCause == proto.StopExit {
		return false
	}
	if s.Origin == "inbox" {
		return false
	}
	return true
}

// Retryable reports whether an error is the runtime's transient cold-start/busy
// window. Every other failure (queue_changed review, fingerprint drift, echo
// uncertainty, unsupported) is a deliberate barrier the owner clears manually.
func Retryable(code string) bool {
	switch code {
	case "busy", "agy_prompt_busy", "runtime_away", "runtime_quarantined":
		return true
	}
	return false
}

// Settled reports that the queue is already gone (the owner's own Send Now or
// the runtime reconciled it first); that is a successful outcome.
func Settled(code string) bool {
	switch code {
	case "", "nothing_queued", "no_sendable_head":
		return true
	}
	return false
}

type state struct {
	inFlight bool
	done     bool
	blocked  bool
	attempts int
}

// Tracker keeps per-connection/per-conversation attempt state. A fresh runtime
// connection uses a fresh serial, so a reconnect may try again; closing a
// connection drops its entries via ForgetSerial.
type Tracker struct {
	opts Options
	mu   sync.Mutex
	m    map[string]*state
	// start launches the bounded retry loop. Tests inject a synchronous or
	// controlled runner; production wires the node's runtimeHandle call.
	start func(key, id string, st *state, send SendNow, opts Options)
}

// NewTracker builds a tracker with the default production loop.
func NewTracker(opts Options) *Tracker {
	if opts.MaxAttempts <= 0 {
		opts = DefaultOptions()
	}
	if len(opts.Backoff) == 0 {
		opts.Backoff = DefaultOptions().Backoff
	}
	t := &Tracker{opts: opts, m: map[string]*state{}}
	t.start = t.run
	return t
}

// Key namespaces one conversation under one runtime connection serial.
func Key(serial int, sessionID string) string {
	return itoa(serial) + ":" + sessionID
}

// Observe schedules an automatic Send Now for every eligible row that does not
// already have a pending/terminal attempt on this connection. stopCauseOf reads
// the node's durable stop provenance; nil returns empty.
func (t *Tracker) Observe(serial int, rows []proto.Session, stopCauseOf func(string) proto.StopCause, send SendNow) {
	if t == nil || send == nil {
		return
	}
	for i := range rows {
		s := rows[i]
		var cause proto.StopCause
		if stopCauseOf != nil {
			cause = stopCauseOf(s.SessionID)
		}
		if !Evaluate(s, cause) {
			continue
		}
		key := Key(serial, s.SessionID)
		t.mu.Lock()
		st := t.m[key]
		if st == nil {
			st = &state{}
			t.m[key] = st
		}
		if st.inFlight || st.done || st.blocked {
			t.mu.Unlock()
			continue
		}
		st.inFlight = true
		st.attempts++
		t.mu.Unlock()
		if t.start != nil {
			t.start(key, s.SessionID, st, send, t.opts)
		}
	}
}

// ForgetSerial drops every entry for a closed runtime connection.
func (t *Tracker) ForgetSerial(serial int) {
	if t == nil {
		return
	}
	prefix := itoa(serial) + ":"
	t.mu.Lock()
	for key := range t.m {
		if hasPrefix(key, prefix) {
			delete(t.m, key)
		}
	}
	t.mu.Unlock()
}

// Reset clears all state (tests).
func (t *Tracker) Reset() {
	t.mu.Lock()
	t.m = map[string]*state{}
	t.mu.Unlock()
}

func (t *Tracker) run(key, id string, st *state, send SendNow, opts Options) {
	go func() {
		var code string
		for attempt := 0; attempt < opts.MaxAttempts; attempt++ {
			err := send(id)
			code = ErrorCode(err)
			if Settled(code) {
				t.finish(key, st, true)
				return
			}
			if !Retryable(code) || attempt == opts.MaxAttempts-1 {
				break
			}
			wait := opts.Backoff[min(attempt, len(opts.Backoff)-1)]
			time.Sleep(wait)
		}
		retryable := Retryable(code)
		t.mu.Lock()
		cur := t.m[key]
		if cur == st {
			st.inFlight = false
			if !retryable || st.attempts >= opts.MaxAttempts {
				st.blocked = true
			}
		}
		t.mu.Unlock()
	}()
}

func (t *Tracker) finish(key string, st *state, done bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m[key] != st {
		return
	}
	st.inFlight = false
	st.done = done
}

// Attempts reports the recorded attempt count (tests).
func (t *Tracker) Attempts(serial int, id string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st := t.m[Key(serial, id)]; st != nil {
		return st.attempts
	}
	return 0
}

// Blocked reports whether the conversation is parked behind a terminal barrier.
func (t *Tracker) Blocked(serial int, id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st := t.m[Key(serial, id)]; st != nil {
		return st.blocked
	}
	return false
}
