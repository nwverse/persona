package assistant

import (
	"errors"
	"fmt"
)

// errHandoffAgentHeld refuses a membership write for an Agent whose continuation is stopping it right now.
var errHandoffAgentHeld = errors.New("the Agent is being stopped for a continuation; try again when that finishes")

// holdHandoffAgent checks, after the continuation looked the session up, that to-do id still has link a active and
// that no other open to-do owns its session, then reserves the session's membership until release: a link by hand or
// an automatic one (writeTodoAgentMembership, autoLinkTodos) cannot rebind it while its close is in flight, so the
// close never stops an Agent that now works for another task (#12475). Other sessions' links stay free.
func (b *todoBook) holdHandoffAgent(id string, a TodoAgent) (release func(), err error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	key := [2]string{a.MachineID, a.SessionID}
	current := false
	if t := b.todos[id]; t != nil {
		for _, l := range t.Agents {
			if l.MachineID == a.MachineID && l.SessionID == a.SessionID && l.Active() && l.LinkedAt.Equal(a.LinkedAt) {
				current = true
			}
		}
	}
	if owner := b.activeBySession[key]; !current || owner != "" && owner != id || b.handoffHeld[key] {
		return nil, fmt.Errorf("continues: agent %s/%s on to-do %s changed hands or is being stopped already; nothing was stopped",
			a.MachineID, a.SessionID, id)
	}
	if b.handoffHeld == nil {
		b.handoffHeld = map[[2]string]bool{}
	}
	b.handoffHeld[key] = true
	return func() {
		b.mu.Lock()
		delete(b.handoffHeld, key)
		b.mu.Unlock()
	}, nil
}

// handoffAgentHeldLocked reports whether a continuation holds the membership of session sid on machine mid. The
// caller holds mu (read or write).
func (b *todoBook) handoffAgentHeldLocked(mid, sid string) bool {
	return b.handoffHeld[[2]string{mid, sid}]
}
