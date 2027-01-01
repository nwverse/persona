package directionidadapt

import (
	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Record is a stored direction id. Empty text is no direction.
type Record struct {
	ID string `json:"direction_id,omitempty"`
}

// Restore is the direction r names.
func Restore(r Record) directionid.ID { return directionid.ParseID(r.ID) }

// Store is x as stored.
func Store(x directionid.ID) Record { return Record{ID: x.Wire()} }

// Key is x as modules are given it.
func Key(x directionid.ID) modapi.WorkspaceDirectionKey {
	return modapi.WorkspaceDirectionKey(x.Wire())
}

// Log is x for a log line, and only for one.
func Log(x directionid.ID) string { return x.Wire() }
