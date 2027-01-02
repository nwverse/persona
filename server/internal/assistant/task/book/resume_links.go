package book

import (
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func (b *Book) resumeBindingLocked(machine, session string) (*Todo, *TodoAgent) {
	t := b.rows[b.activeBySession[[2]string{machine, session}]]
	if t != nil && t.DoneAt == nil {
		for i := range t.Agents {
			a := &t.Agents[i]
			if a.MachineID == machine && a.SessionID == session && a.Active() {
				return t, a
			}
		}
	}
	return nil, nil
}

// Drop retired evidence in one pass per node list, independently of how many live Agents it contains.
func (b *Book) pruneResumeChecksLocked(now time.Time) {
	maps.DeleteFunc(b.refusedResumes, func(r resumeAttempt, at time.Time) bool {
		t, a := b.resumeBindingLocked(r.agent.MachineID, r.agent.SessionID)
		return a == nil || t.ID != r.todo || at.Before(a.LinkedAt) || !at.After(a.ResumeInvalidatedAt) || now.Sub(at) > decisionRecheckAfter
	})
}

func (b *Book) NoteResumeCheck(sender string, review ResumeReview, machine string, c proto.Session, ownerOnly bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, a := b.resumeBindingLocked(machine, c.SessionID)
	if a == nil || OthersTask(c, *t, sender) != nil || review.listedAt.Before(a.LinkedAt) || !review.listedAt.After(a.ResumeInvalidatedAt) {
		return
	}
	if !ownerOnly {
		a.ResumeInvalidatedAt = review.listedAt
	}
	b.pruneResumeChecksLocked(time.Now())
	if !ownerOnly {
		return
	}
	if b.refusedResumes == nil {
		b.refusedResumes = make(map[resumeAttempt]time.Time)
	}
	attempt := resumeAttempt{todo: t.ID, reviewer: review.reviewer, agent: SessionRef{MachineID: machine, SessionID: c.SessionID}}
	if review.listedAt.After(b.refusedResumes[attempt]) {
		b.refusedResumes[attempt] = review.listedAt
	}
}

func (b *Book) ObserveResumedSessions(machineID string, sessions []proto.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for i := range sessions {
		c := &sessions[i]
		_, a := b.resumeBindingLocked(machineID, c.SessionID)
		if a == nil || c.Archived || stoppedAgent(*c) {
			continue
		}
		switch c.Status {
		case proto.StatusWorking, proto.StatusIdle, proto.StatusDone, proto.StatusBlocked:
		default:
			if c.Capabilities == nil || !c.Capabilities.Send {
				continue
			}
		}
		a.ResumeInvalidatedAt = now
	}
	b.pruneResumeChecksLocked(now)
}

// TakeResumeTerminal consumes confirmed refusals for this review. Only one current binding can identify the target.
func (b *Book) TakeResumeTerminal(id, reviewer string, now time.Time) *SessionRef {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.rows[id]
	if t == nil || t.DoneAt != nil {
		return nil
	}
	b.pruneResumeChecksLocked(now)
	var target *SessionRef
	var count int
	for attempt := range b.refusedResumes {
		if attempt.todo != id || attempt.reviewer != reviewer {
			continue
		}
		delete(b.refusedResumes, attempt)
		target = &attempt.agent
		count++
	}
	if count == 1 {
		return target
	}
	return nil
}
