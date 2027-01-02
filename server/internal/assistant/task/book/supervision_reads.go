package book

import (
	"github.com/nwverse/persona/server/internal/assistant/duphints"
)

// FollowUpsHeld reports whether the open task bound to this session is held after an owner rejection.
func (b *Book) FollowUpsHeld(machine, session string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.rows[b.activeBySession[[2]string{machine, session}]]
	var v *Supervision
	if t != nil {
		v = t.Supervision
	}
	return OwnerHeld(v)
}

func (b *Book) DecisionCandidates(supervisorID string) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return DecisionCandidates(b.rows, supervisorID)
}

func (b *Book) PromiseCovered(requestID string, requestItems map[string]bool, message, itemID, chatID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PromiseCovered(b.rows, requestID, requestItems, message, itemID, chatID)
}

func (b *Book) HasChildren(id string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return HasChildren(b.rows, id)
}

func (b *Book) FindingDoneCovered(parent Todo, v *Supervision, next string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return FindingDoneCovered(b.rows, parent, v, next)
}

func (b *Book) ReceivedFindings(id string) []ReceivedFinding {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ReceivedFindings(b.rows, b.history, id)
}

func (b *Book) FindingTargets() map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return FindingTargets(b.rows, b.history)
}

// ParkedSession reports whether the open task this session works for is parked.
func (b *Book) ParkedSession(machine, session string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.rows[b.activeBySession[[2]string{machine, session}]]
	return OpenParked(t)
}

func (b *Book) RecoveredStarts(ids []string) map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return RecoveredStarts(b.rows, ids)
}

func (b *Book) OpenTodos() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenTodos(b.rows)
}

func (b *Book) MachineDuplicates(machine string) []duphints.Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return MachineDuplicates(b.rows, machine)
}

func (b *Book) OpenDuplicates(own map[string]bool) []duphints.Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return OpenDuplicates(b.rows, own)
}

// ReuseCandidates are the active agents on self's open to-dos: near cwd, or all of them when cwd is "".
func (b *Book) ReuseCandidates(self, cwd string) []ReuseCandidate {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return ReuseCandidates(b.rows, self, cwd)
}

func (b *Book) HasOpenSupervised(id string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return HasOpenSupervised(b.rows, id)
}

func (b *Book) CardTodos(todoRefs, planRefs map[string]bool) map[string]Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return CardTodos(b.rows, todoRefs, planRefs)
}

func (b *Book) PipelineScanIDs() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return PipelineScanIDs(b.rows)
}
