package extmgr

import (
	"context"
	"regexp"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

var syncChannel = regexp.MustCompile("^[a-z0-9_-]{1,64}$")

// KBSyncIncidents combines durable incidents with the most recent connector.status
// observations. Connector-reported watermarks never trigger notifications.
func (h *Manager) KBSyncIncidents(ctx context.Context) ([]connectorwire.SyncIncident, error) {
	out, err := h.SourceSyncIncidents(ctx)
	if h.connectors == nil {
		return out, err
	}
	for _, c := range h.connectors.All() {
		if !h.connectors.Enabled(c.ID()) || !c.Manifest().Has(connector.CapStatus) {
			continue
		}
		for _, health := range connector.StatusOf(ctx, c).SyncHealth {
			if !syncChannel.MatchString(health.Channel) {
				continue
			}
			if health.Pending != nil && *health.Pending < 0 {
				health.Pending = nil
			}
			if health.Coverage14d != nil && (*health.Coverage14d < 0 || *health.Coverage14d > 1) {
				health.Coverage14d = nil
			}
			out = append(out, connectorwire.SyncIncident{Source: c.ID(), Health: health})
		}
	}
	return out, err
}
