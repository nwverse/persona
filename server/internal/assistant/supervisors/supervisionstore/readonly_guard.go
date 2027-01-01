package supervisionstore

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// LaunchRecords are the stored custody rows, each with the launch its Agent was started with.
type LaunchRecords interface {
	Custody(ctx context.Context, machine, session string) (*db.CustodyRow, error)
	PutCustody(ctx context.Context, r db.CustodyRow) error
}

// KeepReadonlyGuard is a compatibility no-op: hard read-only dispatch enforcement is retired.
func KeepReadonlyGuard(_ context.Context, _ LaunchRecords, _, _ string, _ assistantwire.ResolvedLaunchWire, _ func(string, ...any)) {
}
