package kbtools

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"time"
)

type syncReader interface {
	SourceSyncIncidents(context.Context) ([]connectorwire.SyncIncident, error)
}

func NewWithSync(h Host, backend any) *Component {
	c := New(h)
	c.syncSource, _ = backend.(syncReader)
	return c
}

func (c *Component) warnings(ctx context.Context) []map[string]any {
	out := []map[string]any{}
	if c.syncSource == nil || c.host.OutwardReader(ctx) || meetingtools.IsRoomScope(ctx) {
		return out
	}
	incidents, err := c.syncSource.SourceSyncIncidents(ctx)
	if err != nil {
		out = append(out, map[string]any{"source": "sync", "health": "unknown", "lag_minutes": nil, "pending": nil})
	}
	for _, i := range incidents {
		h := i.Health
		if h.State == connectorwire.SyncHealthy || h.State == connectorwire.SyncDisabled {
			continue
		}
		var lag any
		if !h.LastSuccessAt.IsZero() {
			lag = max(0, int(time.Since(h.LastSuccessAt)/time.Minute))
		}
		out = append(out, map[string]any{"source": i.Source, "health": h.State, "lag_minutes": lag, "pending": nil})
	}
	return out
}
