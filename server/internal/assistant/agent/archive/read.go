package archive

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
)

// Published is the read-only surface used by fleet and task projections.
// It follows the current publication and never waits on a storage operation.
type Published struct{ p *archiveread.Publication }

func (o *Owner) Published() Published                            { return Published{&o.ledger.snapshot} }
func (v Published) Row(m, id string) (proto.Session, bool, bool) { return v.p.Row(m, id) }
func (v Published) Archived(m string, row proto.Session) bool    { return v.p.Archived(m, row) }
func (v Published) ArchivedAt(m, id string) (time.Time, bool)    { return v.p.ArchivedAt(m, id) }
func (v Published) ArchivedAtSession(m, id string, aliases ...string) (time.Time, bool) {
	return v.p.ArchivedAtSession(m, id, aliases...)
}
func (v Published) All() archiveread.Part { return v.p.All() }

func (v Published) ClosedAfter(machine, id string, at time.Time) bool {
	defer v.p.Read()()
	records := v.p.Load()
	return records != nil && (*records)[archiveread.RuntimeListID(machine, id)].ClosedAt.After(at)
}

func (v Published) MarkRows(machine string, rows []proto.Session) {
	if snap := v.p.Load(); snap != nil {
		defer v.p.Read()()
		archiveread.MarkSessions(machine, rows, *snap, nil, 0)
	}
}

// EnsureLoaded includes stop evidence predating the completed-task setting.
func (o *Owner) EnsureLoaded(ctx context.Context) error {
	b := &o.ledger
	if b.snapshot.Load() != nil {
		return nil
	}
	if err := b.lock(ctx); err != nil {
		return err
	}
	defer b.unlock()
	return o.loadAgentArchivesLocked(ctx)
}

// ReadListed applies pending restores without queuing or persisting any.
func (o *Owner) ReadListed(ctx context.Context, machine string, rows []proto.Session, mark uint64) error {
	b := &o.ledger
	if err := b.lock(ctx); err != nil {
		return err
	}
	defer b.unlock()
	if err := o.loadAgentArchivesLocked(ctx); err != nil {
		return err
	}
	archiveread.MarkSessions(machine, rows, b.records, b.pending, mark)
	return nil
}

// Apart returns the visible rows and a lazy read-only archived partition.
func (o *Owner) Apart(ctx context.Context, machine string, list []proto.Session, mark uint64) ([]proto.Session, archiveread.Part, error) {
	a, _, err := o.applyArchives(ctx, machine, list, mark, true)
	shown, part := a.Apart()
	return shown, part, err
}

// StoredActivity reads persisted activity for reports built without a running manager.
// The caller gets timestamps only, indexed by the same storage keys.
func StoredActivity(ctx context.Context, store interface {
	Setting(context.Context, string, any) (bool, error)
}) (map[string]time.Time, error) {
	records := map[string]archiveread.Record{}
	if _, err := store.Setting(ctx, SettingKey, &records); err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for id, record := range records {
		if record.Archived {
			out[id] = record.Session.UpdatedAt
		}
	}
	return out, nil
}
