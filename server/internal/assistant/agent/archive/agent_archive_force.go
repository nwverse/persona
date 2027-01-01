package archive

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Force archive is an explicit cancellation of a confirmation-blocked Agent, not a general busy override.

func (s *Owner) CheckForce(ctx context.Context, mid, sid string) (proto.Session, []string, error) {
	row, err := s.agentArchiveTarget(ctx, mid, sid)
	if err != nil {
		return proto.Session{}, nil, err
	}
	raw, listed, err := s.host.ReadNodeSession(row.MachineID, sid)
	if err != nil {
		return proto.Session{}, nil, err
	}
	ixIDs, refusalKey := idleclose.EvaluateForceArchivePrecheck(row, raw, listed, sid, s.host.PendingInteractions())
	if refusalKey != "" {
		return proto.Session{}, nil, Refuse(http.StatusConflict, "agent_busy", i18n.ErrEnglish("hub-agent_archives."+refusalKey))
	}
	return row, ixIDs, nil
}

func (s *Owner) ForceClose(ctx context.Context, mid, sid string) error {
	row, ixIDs, err := s.CheckForce(ctx, mid, sid)
	if err != nil {
		return err
	}
	// Persist the archive and close fence together before the node can cancel its runtime.
	provisional, err := s.confirmationArchiveFenceAt(ctx, row, true)
	if err != nil {
		return err
	}
	row.ArchiveChangedAt = archiveread.ChangedAt(provisional)
	closeCtx, cancel := context.WithTimeout(ctx, CloseTimeout)
	defer cancel()
	closeParams := idleclose.ForceCloseParams(sid, row.Rev, ixIDs)
	// Closing kills the terminal or closes the provider runtime. Never press Enter or approve the pending request.
	// The node checks blocked again; a failed close leaves the Agent visible and its cards intact.
	if err := s.host.NodeCall(closeCtx, row.MachineID, "session.close", closeParams, nil); err != nil {
		// The request may already be cancelled. Roll back with a separate bounded context.
		_, rollbackErr := s.confirmationArchiveFenceAt(context.WithoutCancel(ctx), row, false)
		return errors.Join(err, rollbackErr)
	}
	closedAt := time.Now().UTC()
	idleclose.CancelCapturedConfirmations(s.host.PendingInteractions(), row.MachineID, sid, ixIDs, s.host.Resolve, func(id string, err error) {
		if !errors.Is(err, cardanswer.ErrNotPending) {
			s.host.Logf("force archive %s: cancel confirmation %s after close: %v", textfmt.Short(sid), id, err)
		}
	})
	publishMark, err := s.CompleteClose(ctx, row, closedAt, true)
	if err != nil {
		return err
	}
	if publishMark != 0 {
		s.host.PublishListAtArchiveMark(row.MachineID, publishMark)
		s.host.RefreshDirectionTree(false)
	}
	return nil
}

// A failed close turns only its own provisional record into a restored
// generation. A newer restore, archive or close always wins.
func (s *Owner) confirmationArchiveFenceAt(ctx context.Context, row proto.Session, closing bool) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	b := &s.ledger
	if err := b.lock(ctx); err != nil {
		return time.Time{}, err
	}
	defer b.unlock()
	if err := s.loadAgentArchivesLocked(ctx); err != nil {
		return time.Time{}, err
	}
	snapshot := archiveread.Snapshot(row)
	snapshot.SessionID = archiveread.SessionIDOf(row) // where RecordAt keeps it
	key := archiveread.RuntimeListID(row.MachineID, snapshot.SessionID)
	prev, hasPrev := b.records[key]
	rec, changedAt, write := idleclose.ApplyConfirmationFence(prev, hasPrev, snapshot, row.ArchiveChangedAt, closing, time.Now().UTC(), CloseTimeout+Timeout, idleclose.ArchiveSourceFrom(ctx))
	if !write {
		return changedAt, nil
	}
	next := maps.Clone(b.records)
	next[key] = rec.Continues(row.MachineID, row, b.records)
	if err := s.saveAgentArchivesLocked(ctx, next); err != nil {
		return time.Time{}, err
	}
	delete(b.pending, key)
	return changedAt, nil
}
