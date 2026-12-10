package assistant

import "context"

// The kept owner messages' side of the root package (undelivered.go): what the book asks of the rest of the
// assistant, each one narrow question rather than the collaborator behind it.

// claimKeptSettleLocked claims the supervisor's exact choice waiting on kept message k, which just went in
// (claimKeptSupervisorSettleLocked; s.undelivered.mu is held), and returns what settles it once that lock is released
// (settleKeptSupervisorChoice). It settles nothing when no choice waits on k.
func (s *Service) claimKeptSettleLocked(k keptMessage) func(context.Context) {
	p, ok := s.claimKeptSupervisorSettleLocked(k)
	return func(ctx context.Context) { s.settleKeptSupervisorChoice(ctx, k, p, ok) }
}

// voidHumanSend forgets the owner's send id to conversation session, which will not go (secret_handoff.go).
func (s *Service) voidHumanSend(session, id string) { s.humanSent.voidSend(session, id) }

// drainQueued sends conversation id's queued messages on machine, if it has any, now that no kept owner message waits
// ahead of them.
func (s *Service) drainQueued(machine, id string) {
	if s.queuedFor(id) > 0 {
		go s.drainConversations(machine, []string{id})
	}
}
