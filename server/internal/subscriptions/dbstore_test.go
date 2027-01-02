package subscriptions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/subscriptions/substore"
)

func TestDBOfAndNewDBStoreOf(t *testing.T) {
	if got, ok := DBOf(nil); ok || got != nil {
		t.Fatalf("DBOf(nil) = (%v, %v), want (nil, false)", got, ok)
	}
	var nilSub *substore.Store
	if got, ok := DBOf(nilSub); ok || got != nil {
		t.Fatalf("DBOf((*substore.Store)(nil)) = (%v, %v), want (nil, false)", got, ok)
	}
	var nilDB *db.DB
	if got, ok := DBOf(nilDB); ok || got != nil {
		t.Fatalf("DBOf((*db.DB)(nil)) = (%v, %v), want (nil, false)", got, ok)
	}
	if got, ok := DBOf("unrelated"); ok || got != nil {
		t.Fatalf("DBOf(string) = (%v, %v), want (nil, false)", got, ok)
	}

	raw := &db.DB{}
	if got, ok := DBOf(raw); !ok || got == nil {
		t.Fatalf("DBOf(&db.DB{}) = (%v, %v), want non-nil, true", got, ok)
	}
	s := substore.NewFromDB(raw)
	if got, ok := DBOf(s); !ok || got != s {
		t.Fatalf("DBOf(*substore.Store) = (%v, %v), want %p, true", got, ok, s)
	}

	// NewDBStoreOf on an unadaptable value fails closed with db.ErrNilExecutor rather than panicking.
	if _, err := NewDBStoreOf(nil).ListSubscriptions(context.Background()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("NewDBStoreOf(nil).ListSubscriptions err = %v, want db.ErrNilExecutor", err)
	}
	// NewDBStoreOf on a raw *db.DB adapts through *substore.Store so QueueSyncNotices reaches UpdateSubscriptionWithPushes
	// instead of silently skipping the type assertion.
	svc := New(Options{Store: NewDBStoreOf(raw)})
	err := svc.QueueSyncNotices(context.Background(), "sub_1", time.Now().UTC(),
		func(Subscription) (connectorwire.SyncIncident, bool) { return connectorwire.SyncIncident{}, false },
		func(connectorwire.SyncNotice) assistantwire.Notification { return assistantwire.Notification{} },
	)
	if !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("QueueSyncNotices on detached *db.DB err = %v, want db.ErrNilExecutor", err)
	}
}
