package db

import (
	"encoding/json"
	"time"
)

// WorkspaceSnapshotRow is one cached machine workspace discovery row from workspace_snapshots.
type WorkspaceSnapshotRow struct {
	MachineID string
	Data      json.RawMessage
	UpdatedAt time.Time
}
