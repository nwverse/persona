package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) terminalReclaimAllowed(ctx context.Context, machine string, q assistantwire.TerminalReclaimQuery, now time.Time) bool {
	if q.SessionID == "" || q.GraceSeconds <= 0 {
		return false
	}
	sessionID := string(q.SessionID)
	row, listed := s.nodeSession(machine, sessionID)
	if listed && (row.State == proto.StateNeedsYou || row.State == proto.StateWorking ||
		row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || row.Starting || sessionHasUnresolvedCard(row)) {
		return false
	}
	ids := sessionCandidateIDs(sessionID, row, listed, row, listed)
	if s.sessionHasPendingInteraction(machine, ids) || s.sessionHasOpenResponsibleTodo(machine, ids) {
		return false
	}
	links := s.sessionLinks()
	for _, id := range ids {
		open, _, _, doneAt := links.link(machine, id)
		if open || !doneAt.IsZero() && now.Unix()-doneAt.Unix() < q.GraceSeconds {
			return false
		}
		archived, _, err := s.archivedRow(ctx, machine, id)
		if err != nil || archived.ArchiveChangedAt != nil && now.Unix()-archived.ArchiveChangedAt.Unix() < q.GraceSeconds {
			return false
		}
	}
	return row.UpdatedAt.IsZero() || now.Unix()-row.UpdatedAt.Unix() >= q.GraceSeconds
}
