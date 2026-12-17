// Package machinename resolves the computer names a person or Agent types to the stable device id the hub uses.
// An id wins, then the display name and the ssh alias (case-insensitive). Keeping this small rule outside the
// assistant root lets every entrypoint accept the same names without growing the root package.
//
//persona:layer library
package machinename

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Find returns the machine identified by id, name or ssh alias. An empty query matches nothing.
func Find(devices []assistantwire.Device, query string) (assistantwire.Device, bool) {
	query = strings.TrimSpace(query)
	if query == "" {
		return assistantwire.Device{}, false
	}
	for _, d := range devices {
		if d.ID == query {
			return d, true
		}
	}
	for _, d := range devices {
		if d.Name != "" && strings.EqualFold(d.Name, query) || d.SSHHost != "" && strings.EqualFold(d.SSHHost, query) {
			return d, true
		}
	}
	return assistantwire.Device{}, false
}

// Candidates describes the listed machines as "name (id)", or just the id when there is no separate name. The
// conversation switch uses it in an unknown-machine error so the caller can correct the request without another
// lookup.
func Candidates(devices []assistantwire.Device) []string {
	out := make([]string, 0, len(devices))
	for _, d := range devices {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			continue
		}
		name := strings.TrimSpace(d.Name)
		if name == "" || strings.EqualFold(name, id) {
			out = append(out, id)
			continue
		}
		out = append(out, name+" ("+id+")")
	}
	return out
}
