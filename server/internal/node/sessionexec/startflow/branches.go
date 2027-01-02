package startflow

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// Branches tracks whether a branch may take a first message. The list owns
// visibility, which outlives this marker. Both change under the pane lock.
type Branches struct {
	log   *State
	mu    *sync.Mutex
	state *record.Store
}

func (l *State) Branches(mu *sync.Mutex, store *record.Store) Branches {
	return Branches{l, mu, store}
}

// BranchCreatedLocked is part of publishing the branch under the pane lock.
func (n *State) BranchCreatedLocked(newID string) {
	if n.freshForks == nil {
		n.freshForks = map[string]bool{}
	}
	n.freshForks[newID] = true // its first message starts it (stopped.go)
}

// freshFork says session id is a branch nothing has started yet (fork.go): its first message starts it. The mark is
// kept in the session's state too (record.View.FreshFork), which outlives a node restart (#23004).
func (n Branches) Pending(id string) bool {
	n.mu.Lock()
	fresh := n.log.freshForks[id]
	n.mu.Unlock()
	if fresh || n.state == nil {
		return fresh
	}
	st, ok := n.state.Get(id)
	return ok && st.FreshFork()
}

// forkStarted: session id's branch has run, and is an agent like any other from now on.
func (n Branches) Started(id string) {
	n.mu.Lock()
	delete(n.log.freshForks, id)
	n.mu.Unlock()
	if n.state != nil {
		n.state.StartFreshFork(id)
	}
}

func (n Branches) Running(id string) {
	now := time.Now()
	n.log.Resumes().Seen(id)
	n.mu.Lock()
	delete(n.log.freshForks, id) // a branch seen running has run, whichever way it started (a Resume as well as a message)
	n.mu.Unlock()
	n.state.ObserveRunning(id, now)
}
