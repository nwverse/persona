package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	machineops "github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/proto"
)

// Machine health (#20496, docs/server/machines.md "Health problems"): the cache and
// refresh engine live in machineops (health.go); this shell keeps the Node field alias
// and the coded start refusal.

type machineHealth = machineops.HealthMonitor

// startHealthRefusal is the refusal of an Agent start in cwd that a critical problem would break; nil when none would.
func (n *Node) startHealthRefusal(ctx context.Context, cwd string) error {
	blocking := n.health.StartBlocking(ctx, cwd, time.Now(), n.home, n.dir, n.logf)
	if blocking == nil {
		return nil
	}
	return refusal(proto.MachineUnhealthy, apierr.MachineProblemText(i18n.From(ctx), *blocking), apierr.MachineProblemData(*blocking))
}
