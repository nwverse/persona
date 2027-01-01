package supervisionstore

import "github.com/nwverse/persona/server/internal/directionid"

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
