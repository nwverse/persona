package node

import (
	"context"
	"errors"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexApprovalOwner also routes connector confirmations through the current
// connection. Reconnecting an approval never retries the tool being approved.
type codexApprovalOwner struct{}

func (c *codexConn) askResumable(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return nodeassistant.AskResumable(
		ctx, ix, c.n.keeper() != nil,
		c.p.ownerOr(c.n).askOnce,
		func(err error) bool { return errors.Is(err, errNodeGone) },
		c.p.exited,
	)
}
