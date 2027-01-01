package supervisionstore

import (
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

// Fixed maps a wire id to its stable stored id. When the id names no direction (a main/ordinary conversation or an
// origin) it is returned unchanged, so callers that historically accepted those keep byte-identical behaviour.
// Callers read Identities once and share the result; this method does no I/O.
func (i Identities) Fixed(id string) string {
	if d := i.Of(id); d != direction("") {
		if fixed := directionidadapt.Store(d).ID; fixed != "" {
			return fixed
		}
	}
	return id
}

// Shown maps a stored key to the conversation that leads it for display. With no current lead, a key that is unknown
// or still names itself is shown verbatim; a key that resolves to a different direction is hidden (ok=false) so saving
// what the owner sees cannot write the old direction's settings onto another one.
func (i Identities) Shown(key string) (string, bool) {
	if lead, ok := i.Lead(direction(key)); ok && lead != "" {
		return lead, true
	}
	d := i.Of(key)
	if d == direction("") || directionidadapt.Store(d).ID == key {
		return key, true
	}
	return "", false
}
