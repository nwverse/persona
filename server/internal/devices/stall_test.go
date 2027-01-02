package devices

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func shortStall(t *testing.T, backoff time.Duration) {
	t.Helper()
	oldLimit, oldBackoff, oldMax, oldWait := stallMissLimit, stallBackoff, stallBackoffMax, pingWait
	stallMissLimit, stallBackoff, stallBackoffMax, pingWait = 2, backoff, 4*backoff, 30*time.Millisecond
	t.Cleanup(func() {
		stallMissLimit, stallBackoff, stallBackoffMax, pingWait = oldLimit, oldBackoff, oldMax, oldWait
	})
}

func readOnce(m *Machine, wait time.Duration) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	start := time.Now()
	err := m.call(ctx, "usage.windows", map[string]any{}, nil)
	return time.Since(start), err
}

// A half-open link: after stallMissLimit reads in a row run out of time with nothing received, the next reads on that
// connection fail at once as offline and not sent, instead of each waiting out its own timeout.
func TestStalledConnectionRefusesReadsAtOnce(t *testing.T) {
	shortStall(t, time.Hour)
	peer := rpc.New("h", io.Discard) // writes go nowhere: no answer ever comes
	_, m := pingMachine(t, peer)
	for i := 0; i < stallMissLimit; i++ {
		took, err := readOnce(m, 40*time.Millisecond)
		if !errors.Is(err, context.DeadlineExceeded) || took < 30*time.Millisecond {
			t.Fatalf("read %d: took %s, err %v; want it to wait out its deadline", i+1, took, err)
		}
	}
	if !m.stall.stalled(peer, time.Now()) {
		t.Fatal("not stalled after two unanswered reads")
	}
	took, err := readOnce(m, time.Second)
	if !errors.Is(err, errOffline) || !errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("stalled read: %v, want offline and not sent", err)
	}
	if took > 200*time.Millisecond {
		t.Fatalf("stalled read took %s, want it refused at once", took)
	}
	if callResult(err) != callOffline {
		t.Fatalf("logged as %q, want offline (rate-limited)", callResult(err))
	}
	assertPeerOpen(t, peer) // the ping loop, not the gate, decides when to reconnect
}

// Calls that change something are never refused by the gate, and the ping that probes recovery is not gated either.
func TestStallGatesOnlyReads(t *testing.T) {
	for _, method := range []string{"session.send", "session.start", "assistant.send", "ping"} {
		if stallGated(method) {
			t.Errorf("%s is gated", method)
		}
	}
	for _, method := range []string{"usage.windows", "agentbot.roster", "launchers.list", "session.echo_status", "session.items"} {
		if !stallGated(method) {
			t.Errorf("%s is not gated", method)
		}
	}
}

// A pong (the ping loop's, or the probe a stall sends when it opens) ends the stall at once.
func TestStallEndsWhenTheNodeAnswers(t *testing.T) {
	shortStall(t, time.Hour)
	peer := rpc.New("h", io.Discard)
	_, m := pingMachine(t, peer)
	for i := 0; i < stallMissLimit; i++ {
		_, _ = readOnce(m, 20*time.Millisecond)
	}
	if !m.stall.stalled(peer, time.Now()) {
		t.Fatal("not stalled")
	}
	m.stall.answered(peer)
	took, err := readOnce(m, 30*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || took < 20*time.Millisecond {
		t.Fatalf("after a pong the read was refused (%s, %v); want it sent", took, err)
	}
}

// A new connection starts without a stall: a machine that comes back is never kept refused.
func TestStallBelongsToOneConnection(t *testing.T) {
	shortStall(t, time.Hour)
	old := rpc.New("h", io.Discard)
	_, m := pingMachine(t, old)
	for i := 0; i < stallMissLimit; i++ {
		_, _ = readOnce(m, 20*time.Millisecond)
	}
	fresh := rpc.New("h", io.Discard)
	m.mu.Lock()
	m.peer = fresh
	m.mu.Unlock()
	if m.stall.stalled(fresh, time.Now()) {
		t.Fatal("the new connection inherited the stall")
	}
	took, err := readOnce(m, 30*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || took < 20*time.Millisecond {
		t.Fatalf("read on the new connection was refused (%s, %v)", took, err)
	}
}

// When the stall runs out exactly one trial read goes out while concurrent reads keep failing fast; a trial that also
// runs out of time opens the stall again for twice as long.
func TestStallLetsOneTrialThroughAndBacksOff(t *testing.T) {
	var s callStall
	peer := rpc.New("h", io.Discard)
	old, oldMax := stallBackoff, stallBackoffMax
	stallBackoff, stallBackoffMax = time.Second, 4*time.Second
	t.Cleanup(func() { stallBackoff, stallBackoffMax = old, oldMax })
	var quiet time.Time // nothing ever received on the connection
	now := time.Unix(1000, 0)
	for i := 0; i < stallMissLimit; i++ {
		s.note(peer, now, 0, context.DeadlineExceeded, quiet, now)
	}
	if !s.stalled(peer, now) {
		t.Fatal("not stalled")
	}
	if ok, _ := s.admit(peer, quiet, now.Add(500*time.Millisecond)); ok {
		t.Fatal("admitted during the stall")
	}
	after := now.Add(1100 * time.Millisecond)
	var admitted, trials atomic.Int32
	var trial atomic.Uint64
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if ok, n := s.admit(peer, quiet, after); ok {
				admitted.Add(1)
				if n != 0 {
					trials.Add(1)
					trial.Store(n)
				}
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 1 || trials.Load() != 1 {
		t.Fatalf("admitted %d reads (%d trials) after the stall, want exactly one trial", admitted.Load(), trials.Load())
	}
	opened, d := s.note(peer, after, trial.Load(), context.DeadlineExceeded, quiet, after)
	if !opened || d != 2*time.Second {
		t.Fatalf("failed trial reopened=%v for %s, want 2s", opened, d)
	}
	// The next trial is answered: the stall and its backoff end.
	next := after.Add(2100 * time.Millisecond)
	ok, n := s.admit(peer, quiet, next)
	if !ok || n == 0 {
		t.Fatal("no trial after the longer stall")
	}
	s.note(peer, next, n, nil, quiet, next)
	if s.stalled(peer, next) || s.backoff != 0 {
		t.Fatalf("answered trial left stall=%v backoff=%s", s.stalled(peer, next), s.backoff)
	}
	// A coded refusal is an answer too; a canceled or never-sent call counts neither way.
	s.note(peer, next, 0, context.DeadlineExceeded, quiet, next)
	s.note(peer, next, 0, rpc.NotSent(errOffline), quiet, next)
	s.note(peer, next, 0, context.Canceled, quiet, next)
	if s.misses != 1 {
		t.Fatalf("misses = %d, want 1", s.misses)
	}
	s.note(peer, next, 0, &rpc.Error{Code: "not_found"}, quiet, next)
	if s.misses != 0 {
		t.Fatalf("coded refusal left misses = %d", s.misses)
	}
}

// Review on #53332: reads already out when a stall opens and timing out afterwards must not re-arm it. Before the
// fix each of them stretched the stall, doubled its backoff up to the cap and sent another probe.
func TestStallIgnoresLateTimeoutsOfReadsOutBeforeItOpened(t *testing.T) {
	var s callStall
	peer := rpc.New("h", io.Discard)
	old, oldMax := stallBackoff, stallBackoffMax
	stallBackoff, stallBackoffMax = 5*time.Second, time.Minute
	t.Cleanup(func() { stallBackoff, stallBackoffMax = old, oldMax })
	var quiet time.Time
	start := time.Unix(1000, 0)
	opens := 0
	for i := range 20 { // a batch of reads all sent at start, timing out one after another
		if opened, _ := s.note(peer, start, 0, context.DeadlineExceeded, quiet, start.Add(time.Duration(i)*time.Millisecond)); opened {
			opens++
		}
	}
	if opens != 1 {
		t.Fatalf("a batch of late timeouts opened the stall %d times, want once", opens)
	}
	if got := s.until.Sub(start); got > 5*time.Second+20*time.Millisecond {
		t.Fatalf("stall runs %s, want its first 5s", got)
	}
	if s.backoff != 10*time.Second {
		t.Fatalf("next backoff %s, want 10s", s.backoff)
	}
	// A stale trial number (from a stall that was cleared since) is a straggler too.
	if opened, _ := s.note(peer, start, 99, context.DeadlineExceeded, quiet, start.Add(time.Second)); opened {
		t.Fatal("a stale trial re-armed the stall")
	}
}

// Review on #53332: an answered non-read call (a send, a start) shows the link works and must end a stall; so does
// any reply the connection received after the stall opened.
func TestStallEndsWhenAnotherCallIsAnswered(t *testing.T) {
	shortStall(t, time.Hour)
	peer := rpc.New("h", io.Discard)
	_, m := pingMachine(t, peer)
	for i := 0; i < stallMissLimit; i++ {
		_, _ = readOnce(m, 20*time.Millisecond)
	}
	if !m.stall.stalled(peer, time.Now()) {
		t.Fatal("not stalled")
	}
	if err := m.callStalled(peer, "session.send", func() error { return &rpc.Error{Code: "busy"} }); err == nil {
		t.Fatal("the fake send did not return its refusal")
	}
	if m.stall.stalled(peer, time.Now()) {
		t.Fatal("a coded answer to a send left the stall open")
	}
	// Reopen it; then a reply recorded on the connection after it opened ends it at the next admission.
	for i := 0; i < stallMissLimit; i++ {
		_, _ = readOnce(m, 20*time.Millisecond)
	}
	var s callStall
	now := time.Unix(1000, 0)
	for i := 0; i < stallMissLimit; i++ {
		s.note(peer, now, 0, context.DeadlineExceeded, time.Time{}, now)
	}
	if ok, _ := s.admit(peer, now.Add(time.Millisecond), now.Add(2*time.Millisecond)); !ok || s.stalled(peer, now) {
		t.Fatal("a reply after the stall opened did not end it")
	}
}

// Many concurrent reads on a stalled connection never race the stall state (run with -race).
func TestStallConcurrentReads(t *testing.T) {
	shortStall(t, 20*time.Millisecond)
	peer := rpc.New("h", io.Discard)
	_, m := pingMachine(t, peer)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 6 {
				_, _ = readOnce(m, 15*time.Millisecond)
			}
		})
	}
	wg.Go(func() {
		for range 20 {
			m.stall.answered(peer)
			runtime.Gosched()
		}
	})
	wg.Wait()
}

// Review on #53332: a member hub or connector relays its own wait running out as an uncoded rpc.Error saying
// "context deadline exceeded". That is a miss like a local deadline (pingAnswered reads it so), unless it was never
// sent or never written.
func TestStallCountsRelayedDeadlinesAsMisses(t *testing.T) {
	var s callStall
	peer := rpc.New("h", io.Discard)
	relayed := &rpc.Error{Message: context.DeadlineExceeded.Error()}
	var quiet time.Time
	at := time.Unix(1000, 0)
	for _, err := range []error{rpc.NotSent(relayed), fmt.Errorf("%w: %w", rpc.ErrNotWritten, relayed), &rpc.Error{Message: "other"}} {
		if s.note(peer, at, 0, err, quiet, at); s.misses != 0 {
			t.Fatalf("%v counted as a miss", err)
		}
	}
	for i := 0; i < stallMissLimit; i++ {
		s.note(peer, at, 0, relayed, quiet, at)
	}
	if !s.stalled(peer, at) {
		t.Fatal("relayed deadlines did not open the stall")
	}
}

// Review on #53332: a read from the old connection that finishes after the new one opened a stall must not take the
// stall over. The first version adopted the old peer, cleared the new stall, and reads waited out their deadlines again.
func TestStallIgnoresOutcomesFromASupersededConnection(t *testing.T) {
	var s callStall
	old, fresh := rpc.New("h", io.Discard), rpc.New("h", io.Discard)
	var quiet time.Time
	at := time.Unix(1000, 0)
	if ok, _ := s.admit(old, quiet, at); !ok {
		t.Fatal("first read refused")
	}
	for i := 0; i < stallMissLimit; i++ { // the new connection stalls
		if ok, _ := s.admit(fresh, quiet, at); !ok {
			t.Fatal("read on the new connection refused before its stall")
		}
		s.note(fresh, at, 0, context.DeadlineExceeded, quiet, at)
	}
	for _, err := range []error{nil, context.DeadlineExceeded, &rpc.Error{Code: "not_found"}} {
		if opened, _ := s.note(old, at, 0, err, quiet, at.Add(time.Second)); opened {
			t.Fatalf("the old connection's %v opened a stall", err)
		}
		if ok, _ := s.admit(fresh, quiet, at.Add(time.Second)); ok {
			t.Fatalf("the old connection's %v ended the new connection's stall", err)
		}
	}
}
