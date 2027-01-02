package devices

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A half-open link (an ssh proxy that still holds the connection while the node behind it is gone, a node whose
// process hangs) leaves every call written on it waiting out its whole timeout. Until the ping loop closes the
// connection (two missed pings, at least a ping interval apart, paths_view.go) and again after every reconnect to a
// node that goes silent at once, each periodic read (usage.windows every 30s with 8s, agentbot.roster every 30s with
// 20s, launchers.list, session.echo_status, the apps' session.items for 30s) waited its full timeout, one log line
// each. callStall counts those calls: stallMissLimit written read calls in a row that ran out of time with nothing
// at all received on the connection meanwhile open the stall, and read calls on that connection then fail at once
// as offline (not sent) until stallBackoff has passed. Then one read goes out as a trial while the others keep
// failing fast. Any reply the connection receives after the stall opened ends it at the next read: the trial's
// answer, a send's or start's answer (callStalled also ends it directly), a late answer, a ping's pong (the ping loop
// keeps probing outside this gate, and a probe goes out when a stall opens). A new connection starts without one. A
// trial that runs out of time opens it again for twice as long, up to stallBackoffMax; reads that were already out
// when it opened and time out later change nothing. Calls that change something are never refused here: they keep
// their own timeouts, so a send is never turned away by a guess about the link.
var (
	stallMissLimit  = 2
	stallBackoff    = 5 * time.Second
	stallBackoffMax = time.Minute
)

// errStalled is a read refused while its machine's connection is stalled. It wraps errOffline, so the call log
// limits it as offline (one line a minute, calllog.go) and the hub serves its cached tail as it does offline.
var errStalled = fmt.Errorf("no answer on the connection (a half-open link?): %w", errOffline)

// callStall is a machine's stall state; its zero value is a connection with no stall. Its methods take the
// connection's last reply time (rpc.Peer.PingActivity) and the clock as arguments, so the state machine depends on
// nothing else (stall_rapid_test.go checks it against a model).
type callStall struct {
	mu       sync.Mutex
	peer     *rpc.Peer     // the connection the misses and the stall belong to
	misses   int           // read calls in a row on peer that ran out of time with nothing received meanwhile
	until    time.Time     // the stall holds reads until then; zero while there is none
	openedAt time.Time     // when the stall last opened: a reply after it ends the stall
	backoff  time.Duration // the next stall's length; kept across connections until a call is answered
	trial    uint64        // the outstanding trial read's number; zero while none is out
	trials   uint64        // trial numbers handed out so far
}

// admit says whether a read on peer may go out now, given when peer last received a reply. trial is nonzero for the
// one read let through after a stall ran out; its outcome must be passed back to note. A reply received since the
// stall opened (a non-read call's answer, a late answer, a pong) ends the stall before anything is refused.
func (s *callStall) admit(peer *rpc.Peer, activity, now time.Time) (ok bool, trial uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer != peer { // reads go out on a new connection now: it starts without misses or a stall
		s.peer, s.misses, s.until, s.openedAt, s.trial = peer, 0, time.Time{}, time.Time{}, 0
	}
	if s.until.IsZero() {
		return true, 0
	}
	if activity.After(s.openedAt) {
		s.clearLocked()
		return true, 0
	}
	if now.Before(s.until) || s.trial != 0 {
		return false, 0
	}
	s.trials++
	s.trial = s.trials
	return true, s.trial
}

// note records a read's outcome on peer, begun at start, with activity the connection's last reply time afterwards.
// A miss is a call that was written and ran out of time with nothing received on peer since it began. Anything the
// node answered, an error included, ends the misses and a stall; a call that never went out, a canceled one, or one
// whose connection closed counts neither way. Only two misses change the stall: the one that opens it from none,
// and the outstanding trial's, which opens it again for twice as long. A read that was already out when the stall
// opened and runs out of time afterwards is ignored, so a batch of them neither stretches the stall nor sends probes.
// A read that went out on a connection reads no longer use (admit moved on to another) changes nothing either.
// opened reports a stall (re)opened by this call, for backoff.
func (s *callStall) note(peer *rpc.Peer, start time.Time, trial uint64, err error, activity, now time.Time) (opened bool, backoff time.Duration) {
	if peer == nil {
		return false, 0
	}
	missed := timedOut(err) && !errors.Is(err, rpc.ErrNotSent) && !errors.Is(err, rpc.ErrNotWritten) &&
		(activity.IsZero() || activity.Before(start)) // a reply arrived meanwhile: the node is alive, this method is just slow
	answered := err == nil || isNodeAnswer(err)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.peer == nil:
		s.peer = peer
	case s.peer != peer:
		return false, 0 // a superseded connection: its outcome says nothing about the current one
	}
	isTrial := trial != 0 && trial == s.trial
	if isTrial {
		s.trial = 0
	}
	switch {
	case answered:
		s.clearLocked()
		return false, 0
	case !missed:
		return false, 0
	case !s.until.IsZero() && !isTrial:
		return false, 0 // out before the stall opened, or a stale trial: the stall already accounts for it
	}
	s.misses++
	if s.misses < stallMissLimit && !isTrial {
		return false, 0
	}
	if s.backoff <= 0 {
		s.backoff = stallBackoff
	}
	d := s.backoff
	s.until, s.openedAt = now.Add(d), now
	s.backoff = min(2*s.backoff, max(stallBackoffMax, stallBackoff))
	return true, d
}

// answered ends the misses and any stall on peer: something came back on it (a pong, a non-read call's answer).
func (s *callStall) answered(peer *rpc.Peer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer == peer {
		s.clearLocked()
	}
}

func (s *callStall) clearLocked() {
	s.misses, s.until, s.openedAt, s.trial, s.backoff = 0, time.Time{}, time.Time{}, 0, 0
}

// stalled says whether reads on peer are being refused now.
func (s *callStall) stalled(peer *rpc.Peer, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peer == peer && !s.until.IsZero() && now.Before(s.until)
}

// timedOut: the call's wait ran out, here or further on. A member hub or connector relays its own wait running out as
// an uncoded rpc.Error with the words of context.DeadlineExceeded (pingAnswered and callResult read it the same way).
func timedOut(err error) bool {
	var re *rpc.Error
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &re) && re.Code == "" && re.Message == context.DeadlineExceeded.Error()
}

// isNodeAnswer: the node (or a relay for it) answered with a coded refusal, so the link works.
func isNodeAnswer(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code != ""
}

// stallGated: a read the stall may refuse. ping is the probe that ends a stall and never goes through m.call.
func stallGated(method string) bool {
	return method != "ping" && isReadOnlyDeviceMethod(method)
}

// callStalled is the stall gate around one call on p. A read is refused at once while p is stalled; otherwise it
// runs and its outcome is noted. Any other call runs ungated, and its answer ends a stall on p: the link works.
func (m *Machine) callStalled(p *rpc.Peer, method string, call func() error) error {
	if !stallGated(method) {
		err := call()
		if err == nil || isNodeAnswer(err) {
			m.stall.answered(p)
		}
		return err
	}
	ok, trial := m.stall.admit(p, p.PingActivity(), time.Now())
	if !ok {
		return rpc.NotSent(fmt.Errorf("%s: %w", m.name(), errStalled))
	}
	start := time.Now()
	err := call()
	if opened, d := m.stall.note(p, start, trial, err, p.PingActivity(), time.Now()); opened {
		m.d.logf("[%s] %s ran out of time with nothing received over %s: refusing reads on this connection for %s", m.cfg.ID, method, m.transportNow(), d)
		go m.probeStall(p, pingWait)
	}
	return err
}

// probeStall pings p once when a stall opens: a node that is only slow at some method answers at once and its reads
// go out again without waiting for the ping loop's next round.
func (m *Machine) probeStall(p *rpc.Peer, wait time.Duration) {
	parent := m.ctx // until the machine is let go
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, wait)
	defer cancel()
	if _, err := buswire.Call(ctx, p, devicewire.PingMethod, buswire.None{}); err == nil {
		m.stall.answered(p)
	}
}
