package source

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

type externalInboxStore interface {
	taskapp.ExternalSweepStore
	ConfiguredExternalRefs(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalRef, error)
	taskapp.ExternalRouteReader
	HasExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string) (bool, error)
	ClaimExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string, time.Time) (assistantwire.ExternalWatch, bool, error)
	ReleaseExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string, time.Time) error
	SaveExternalInboxItems(context.Context, []db.InboxRow, []assistantwire.ExternalInboxEvent, time.Time) error
	ClaimLegacyExternalInbox(context.Context, []assistantwire.ExternalInboxEvent, string, time.Time) (bool, error)
	LoadExternalInboxItem(context.Context, assistantwire.ExternalInboxItemID) (json.RawMessage, error)
}

func externalInboxDB(st platform.Store) externalInboxStore {
	db, _ := st.(externalInboxStore)
	return db
}

// ReserveLegacyExternalInbox claims the events a legacy forward would have sent, under a deterministic owner, so a
// restart cannot deliver them twice.
func (d *Desk) ReserveLegacyExternalInbox(ctx context.Context, snap record.InboxItem, todo string) (func(context.Context) error, bool, error) {
	store := externalInboxDB(d.host.Store())
	if store == nil {
		return nil, true, nil
	}
	d.BackfillExternalPath(&snap)
	events := Events(&snap, assistantwire.ExternalInboxEvent{}, nil, d.host.Claim)
	if len(events) == 0 {
		return nil, true, nil
	}
	owner := d.host.Claim("legacy Inbox forward\n" + snap.ID + "\n" + snap.Last + "\n" + todo)
	if db, ok := store.(interface {
		ReserveLegacyExternalInbox(context.Context, []assistantwire.ExternalInboxEvent, string, time.Time) (func(context.Context) error, bool, error)
	}); ok {
		return db.ReserveLegacyExternalInbox(ctx, events, owner, time.Now().UTC())
	}
	won, err := store.ClaimLegacyExternalInbox(ctx, events, owner, time.Now().UTC())
	return nil, won, err
}

// PrepareExternalInbox checks opt-in in bulk before publishing the batch. The source snapshot is held out of the old
// automatic paths while that decision is pending.
func (d *Desk) PrepareExternalInbox(ctx context.Context, changed []ledger.Ref) {
	store := externalInboxDB(d.host.Store())
	if store == nil {
		return
	}
	refs := d.RouteRefs(changed)
	if len(refs) == 0 {
		return
	}
	routes, err := taskapp.LoadExternalRoutes(ctx, store, refs)
	if err != nil {
		d.host.Logf("inbox: checking external source configuration: %v", err)
	}
	now, owner := time.Now().UTC(), d.host.Hello(ctx).Owner
	d.Route(changed, routes, err != nil, owner, now)
}

// ExternalGroupingConfigured reports whether the thing's external path has a scoped route. A scoped route owns the only
// automatic interpretation of the source batch; keep the Inbox grouping structural and leave work classification to
// that route.
func (d *Desk) ExternalGroupingConfigured(ctx context.Context, src assistantwire.InboxSource, thing connector.InboxThing) bool {
	store := externalInboxDB(d.host.Store())
	if store == nil {
		return false
	}
	it := ThingItem(src.ID, thing)
	SetPath(it, src.Via, thing)
	if len(it.ExternalPath) == 0 {
		return false
	}
	configured, err := store.ConfiguredExternalRefs(ctx, it.ExternalPath)
	return err == nil && len(configured) > 0
}

// RestoreExternalItem puts one persisted external item back into the desk after the gate found it absent from
// memory. The caller has already read the raw row; a malformed row is returned as an error.
func (d *Desk) RestoreExternalItem(raw []byte) error {
	var row record.InboxItem
	if err := json.Unmarshal(raw, &row); err != nil {
		return err
	}
	d.book.Restored(&row)
	return nil
}
