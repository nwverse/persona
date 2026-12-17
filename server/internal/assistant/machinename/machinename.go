// Package machinename resolves the computer names a person or Agent types to the stable device id the hub uses.
// An id wins, then display names, then ssh aliases (case-insensitive). Ambiguous names are refused rather than
// resolved to the first row in inventory. Keeping this small rule outside the assistant root lets every entrypoint
// accept the same names without growing the root package.
//
//persona:layer library
package machinename

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	// ErrUnknown names a query no machine row matches.
	ErrUnknown = errors.New("unknown machine")
	// ErrAmbiguous names a query that matches more than one machine at the same precedence level.
	ErrAmbiguous = errors.New("ambiguous machine name")
)

// Resolve returns the single machine identified by id, display name or ssh alias. Ids are exact; names and aliases
// ignore case. Every display name precedes every ssh alias, so an alias cannot win over another machine's name.
// On ErrAmbiguous, matches holds the competing rows; on ErrUnknown it is nil.
func Resolve(devices []assistantwire.Device, query string) (match assistantwire.Device, matches []assistantwire.Device, err error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return assistantwire.Device{}, nil, ErrUnknown
	}
	passes := []func(assistantwire.Device) bool{
		func(d assistantwire.Device) bool { return d.ID == query },
		func(d assistantwire.Device) bool { return d.Name != "" && strings.EqualFold(d.Name, query) },
		func(d assistantwire.Device) bool { return d.SSHHost != "" && strings.EqualFold(d.SSHHost, query) },
	}
	for _, same := range passes {
		var found []assistantwire.Device
		for _, d := range devices {
			if same(d) {
				found = append(found, d)
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], nil, nil
		default:
			return assistantwire.Device{}, found, ErrAmbiguous
		}
	}
	return assistantwire.Device{}, nil, ErrUnknown
}

// Find is Resolve's boolean form for callers that only need the row. An ambiguous name matches nothing; callers
// that can explain the problem use Resolve directly.
func Find(devices []assistantwire.Device, query string) (assistantwire.Device, bool) {
	d, _, err := Resolve(devices, query)
	return d, err == nil
}

// Candidates describes the listed machines as "name (id)", or just the id when there is no separate name. The
// conversation switch uses it in unknown and ambiguous-machine errors so the caller can correct the request without
// another lookup.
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
