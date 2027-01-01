package supervisionstore

import (
	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

// StoredID resolves a direction key as stored: an id the registry knows as a direction is kept exactly, even when
// its original conversation has since taken over another direction, because asking Of again would move it to that
// conversation's current direction. A legacy conversation spelling (older bindings and tasks) resolves through Of.
// It returns the zero id when the registry knows no such direction.
func (i Identities) StoredID(raw string) directionid.ID {
	d := direction(raw)
	if _, known := i.lead[d]; known {
		return d
	}
	return i.Of(raw)
}

// DirectionKeys is the string-keyed read view components use for client-facing ids.
type DirectionKeys interface {
	Of(id string) string
	Lead(id string) (string, bool)
}

type directionKeys struct{ ids Identities }

func (k directionKeys) Of(id string) string { return directionidadapt.Store(k.ids.Of(id)).ID }
func (k directionKeys) Lead(id string) (string, bool) {
	return k.ids.Lead(direction(id))
}

// NewDirectionKeys adapts the typed identities to the string-keyed component seam.
func NewDirectionKeys(ids Identities) DirectionKeys { return directionKeys{ids: ids} }
