package archive

import (
	"context"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stage is one provisional archive generation written before an idle close. The idle owner keeps it only as an
// opaque token: the ledger fields stay private to this package.
type Stage struct {
	key       string
	hadPrev   bool
	prev      archiveread.Record
	changedAt time.Time
	snapshot  proto.Session
}

// ChangedAt is the generation written by the stage.
func (st Stage) ChangedAt() time.Time { return st.changedAt }

// Snapshot is the row the native archive wish follows on success.
func (st Stage) Snapshot() proto.Session { return st.snapshot }

// Records returns a copy of the archive records under the ledger gate, for idle audit recovery.
func (svc *Owner) Records(ctx context.Context) (map[string]archiveread.Record, error) {
	readCtx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(readCtx); err != nil {
		return nil, err
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(readCtx); err != nil {
		return nil, err
	}
	return maps.Clone(b.records), nil
}

// stageIdleArchiveRecord writes Persona's archive record under the archive gate without emitting
// native-archive wishes or publishing the session list, recording the prior slot so a failed close
// or audit write can restore exact pre-call state without clobbering a concurrent change.
// StageIdle writes a provisional generation without native wishes or list publication.
func (svc *Owner) StageIdle(ctx context.Context, row proto.Session, provisionalClose bool) (Stage, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil {
		return Stage{}, err
	}
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		b.unlock()
		return Stage{}, err
	}
	snapshot := archiveread.KeepSession(archiveread.Snapshot(row))
	snapshot.SessionID = archiveread.SessionIDOf(row)
	key := archiveread.RuntimeListID(row.MachineID, snapshot.SessionID)
	prev, hadPrev := b.records[key]
	baseChanged := prev.ChangedAt
	if row.ArchiveChangedAt != nil && row.ArchiveChangedAt.After(baseChanged) {
		baseChanged = *row.ArchiveChangedAt
	}
	changedAt := archiveread.NextChangedAt(baseChanged, time.Now().UTC())
	rec := archiveread.Record{Session: snapshot, Archived: true, ChangedAt: changedAt, Source: idleclose.ArchiveSourceFrom(ctx)}
	if provisionalClose {
		rec.ClosedAt = time.Now().UTC().Add(CloseTimeout + Timeout)
	}
	next := maps.Clone(b.records)
	next[key] = rec.Continues(row.MachineID, row, b.records)
	if err := svc.saveAgentArchivesLocked(ctx, next); err != nil {
		b.unlock()
		return Stage{}, err
	}
	delete(b.pending, key)
	b.unlock()
	return Stage{
		key:       key,
		hadPrev:   hadPrev,
		prev:      prev,
		changedAt: changedAt,
		snapshot:  snapshot.Expand(),
	}, nil
}

// StageCurrent reports whether st is still the archived generation in force.
func (svc *Owner) StageCurrent(ctx context.Context, st Stage) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil {
		return false, err
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return false, err
	}
	rec, ok := b.records[st.key]
	return ok && rec.Archived && rec.ChangedAt.Equal(st.changedAt), nil
}

// rollbackIdleArchiveRecord reverts only the exact generation written by stageIdleArchiveRecord,
// preserving any newer concurrent archive or restore.
// RollbackStage restores only the exact generation st wrote; a newer archive or restore survives.
func (svc *Owner) RollbackStage(ctx context.Context, st Stage) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil {
		return err
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return err
	}
	rec, ok := b.records[st.key]
	if !ok || !rec.ChangedAt.Equal(st.changedAt) {
		return nil
	}
	next := maps.Clone(b.records)
	if !st.hadPrev {
		delete(next, st.key)
	} else {
		next[st.key] = st.prev
	}
	return svc.saveAgentArchivesLocked(ctx, next)
}
