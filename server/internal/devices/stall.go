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
// failing fast; its answer, any answer on the connection (a ping's pong included: the ping loop keeps probing on its
// own, outside this gate), or a new connection that answers ends the stall. A trial that runs out of time opens it
// again for twice as long, up to stallBackoffMax. Calls that change something are never refused here: they keep
// their own timeouts, so a send is never turned away by a guess about the link.
var (
	stallMissLimit  = 2
	stallBackoff    = 5 * time.Second
	stallBackoffMax = time.Minute
)

// errStalled is a read refused while its machine's connection is stalled. It wraps errOffline, so the call log
// limits it as offline (one line a minute, calllog.go) and the hub serves its cached tail as it does offline.
var errStalled = fmt.Errorf("no answer on the connection (a half-open link?): %w", errOffline)

// callStall is a machine's stall state; its zero value is a connection with no stall.
type callStall struct {
	mu      sync.Mutex
	peer    *rpc.Peer     // the connection the misses and the stall belong to
	misses  int           // read calls in a row on peer that ran out of time with nothing received meanwhile
	until   time.Time     // the stall holds reads until then; zero while there is none
	backoff time.Duration // the next stall's length; kept across connections until a call is answered
	trial   bool          // a trial read is out
}

// admit says whether a read on peer may go out now. trial: it is the one read let through after a stall ran out,
// whose outcome note must report.
func (s *callStall) admit(peer *rpc.Peer, now time.Time) (ok, trial bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer != peer || s.until.IsZero() {
		return true, false
	}
	if now.Before(s.until) || s.trial {
		return false, false
	}
	s.trial = true
	return true, true
}

// note records a read's outcome on peer, begun at start. A miss is a call that was written and ran out of time with
// nothing received on peer since it began. Anything the node answered, an error included, ends the misses and a
// stall; a call that never went out, a canceled one, or one whose connection closed counts neither way.
func (s *callStall) note(peer *rpc.Peer, start time.Time, trial bool, err error, now time.Time) (opened bool, backoff time.Duration) {
	if peer == nil {
		return false, 0
	}
	missed := errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, rpc.ErrNotSent) && !errors.Is(err, rpc.ErrNotWritten)
	if missed {
		if at := peer.PingActivity(); !at.IsZero() && !at.Before(start) {
			missed = false // a reply arrived meanwhile: the node is alive, this method is just slow
		}
	}
	answered := err == nil || isNodeAnswer(err)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer != peer {
		s.peer, s.misses, s.until, s.trial = peer, 0, time.Time{}, false
	}
	if trial {
		s.trial = false
	}
	switch {
	case answered:
		s.misses, s.until, s.backoff = 0, time.Time{}, 0
		return false, 0
	case !missed:
		return false, 0
	}
	s.misses++
	if s.misses < stallMissLimit && !trial {
		return false, 0
	}
	if s.backoff <= 0 {
		s.backoff = stallBackoff
	}
	d := s.backoff
	s.until = now.Add(d)
	s.backoff = min(2*s.backoff, max(stallBackoffMax, stallBackoff))
	return true, d
}

// answered ends the misses and any stall on peer: something came back on it (a ping's pong).
func (s *callStall) answered(peer *rpc.Peer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer == peer {
		s.misses, s.until, s.trial = 0, time.Time{}, false
	}
	s.backoff = 0
}

// stalled says whether reads on peer are being refused now.
func (s *callStall) stalled(peer *rpc.Peer, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peer == peer && !s.until.IsZero() && now.Before(s.until)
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

// callStalled is the stall gate around one read on p: it refuses the read at once while p is stalled, and otherwise
// runs call and notes how it went.
func (m *Machine) callStalled(p *rpc.Peer, method string, call func() error) error {
	if !stallGated(method) {
		return call()
	}
	ok, trial := m.stall.admit(p, time.Now())
	if !ok {
		return rpc.NotSent(fmt.Errorf("%s: %w", m.name(), errStalled))
	}
	start := time.Now()
	err := call()
	if opened, d := m.stall.note(p, start, trial, err, time.Now()); opened {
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
