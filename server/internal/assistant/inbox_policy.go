package assistant

import "context"

// managerOriginDecision is the one-line origin-attestation port used by the node send path in service.go.
func (s *Service) managerOriginDecision(ctx context.Context, machine, session, startOrigin string, newConversation bool) (string, bool) {
	return s.inboxAccess().ManagerOriginDecision(ctx, machine, session, startOrigin, newConversation)
}
