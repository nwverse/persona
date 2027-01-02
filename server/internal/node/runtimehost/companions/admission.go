package companions

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/rpc"
)

type selection struct {
	builtin  runtimeowner.CandidateView
	external bool
}

func (s *selection) consider(p runtimeowner.CandidateView) {
	if s.builtin.Conn() == nil || s.builtin.Conn().Serial() < p.Conn().Serial() {
		s.builtin = p
	}
}

type drain struct {
	lock *sync.Mutex
	peer *rpc.Peer
}

type confirmation struct {
	bridge   *lifecycle
	instance string
}

// Admission lives for one incoming hello, from Prepare through Joined.
// It always owns every acquired takeover, including on a later refusal.
type Admission struct {
	set        *Set
	in         runtimeowner.CandidateView
	claim      runtimeowner.HelloClaim
	updateOnly bool
	drains     []drain
	accepted   []confirmation
}

func (a *Admission) Registration() (*runtimeowner.HelloClaim, bool) { return &a.claim, a.updateOnly }

func (a *Admission) confirm(b *lifecycle, instance string) {
	a.accepted = append(a.accepted, confirmation{b, instance})
}

func (a *Admission) Registered() {
	for _, c := range a.accepted {
		c.bridge.note(c.instance)
	}
}

func (a *Admission) Release() {
	for i := len(a.drains) - 1; i >= 0; i-- {
		d := a.drains[i]
		if d.peer != nil {
			d.peer.ResumeCalls()
		}
		d.lock.Unlock()
	}
}

// Take the snapshot after TryLock. Neither the directory nor a lifecycle
// mutex is held while calls and finite background work finish.
func (a *Admission) takeOver(ctx context.Context, name string, b *lifecycle, peers func(string) selection, instance string, named, desktop bool) error {
	if !b.takeover.TryLock() {
		return &rpc.Error{Code: "runtime_conflict", Message: "another " + name + " runtime is taking over"}
	}
	a.drains = append(a.drains, drain{lock: &b.takeover})
	s := peers(instance)
	old := s.builtin.Conn()
	if named {
		a.claim.Replace()
		if old != nil {
			a.claim.Replace(s.builtin)
		}
	}
	if old == nil || s.external {
		return nil
	}
	peer := old.Peer()
	peer.SuspendCalls()
	a.drains[len(a.drains)-1].peer = peer
	drain, cancel := context.WithTimeout(ctx, cmp.Or(b.yieldGrace, 5*time.Second))
	defer cancel()
	if desktop {
		_ = peer.WaitPending(drain)
	} else {
		old.WaitAgyIdle(drain)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.claim.Yield(s.builtin, desktop)
	return nil
}
