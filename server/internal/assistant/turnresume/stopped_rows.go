package turnresume

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/turnerr"
)

// SettleStoppedRows settles, each on its own, the system turns of rows that a list showed stopped without a turn end
// (fleetinventory.Observation.StopsPastTurnEnd).
func (c *Component) SettleStoppedRows(ctx context.Context, machine string, rows []proto.Session) {
	for _, row := range rows {
		go c.settleStoppedRow(ctx, machine, row)
	}
}

// StopNotTurnEnd takes rows that their node listed stopped on a new connection while their transcripts show no turn
// end. The stop ends no turn, but a system turn that a restart cut off there is continued.
func (c *Component) StopNotTurnEnd(ctx context.Context, machine string, rows ...proto.Session) {
	if len(rows) == 0 {
		return
	}
	c.host.Logf("agent %s/%s listed stopped as its node connected again, with no turn end in its transcript: not taken as one", machine, shortID(rows[0].SessionID))
	for _, row := range rows {
		c.settleStoppedRow(ctx, machine, row)
	}
}

func (c *Component) settleStoppedRow(ctx context.Context, machine string, row proto.Session) {
	if row.IsDeleted() || row.Starting || !c.host.IsAssistantRow(row) {
		return
	}
	row.TurnError, row.TurnErrorKind = turnerr.LatestTurnError(row)
	c.SettleSameProcessSystemTurn(ctx, machine, row)
}
