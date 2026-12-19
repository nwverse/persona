package autopull

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// IDs projects direction identifiers for aggregate sweep records.
func IDs[T any](items []T, id func(T) string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, id(item))
	}
	return out
}

// MachineSessions lists every reachable machine and records read success
// separately. A failed listing leaves the machine unknown; callers deny
// headroom for it instead of treating the error as an idle fleet.
func MachineSessions(ctx context.Context, devices []assistantwire.Device, canonical func(string) string,
	list func(context.Context, string) ([]proto.Session, error)) (map[string]map[string]proto.Session, map[string]bool) {
	byMachine := map[string]map[string]proto.Session{}
	readOK := map[string]bool{}
	for _, d := range devices {
		if !d.Reachable || d.ID == "" {
			continue
		}
		canon := canonical(d.ID)
		sessions, err := list(ctx, d.ID)
		if err != nil {
			continue
		}
		readOK[canon] = true
		machine := make(map[string]proto.Session, len(sessions))
		for _, session := range sessions {
			if session.SessionID != "" {
				machine[session.SessionID] = session
			}
		}
		byMachine[canon] = machine
	}
	return byMachine, readOK
}
