package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/computerport"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// How secrets' requests reach their owner (secgate/secrets). It zeroes the params it is handed, so they go to it
// themselves, never a decoded copy.
func init() {
	nodeRPC(proto.MethodSecretStage, func(n *Node, _ context.Context, params json.RawMessage) (any, error) {
		return secrets.Process().Answer(params, n.processes.Resident() != nil)
	})
	nodeRPC(proto.MethodSecretRun, func(n *Node, ctx context.Context, params json.RawMessage) (any, error) {
		return secrets.Run(ctx, n.home, params)
	})
	computerport.ProvideFillTaker(secrets.Process().TakeFill)
}

// secretEnvFor answers node.sock's secret.env with this machine's launch key, which the request has to show.
func (n *Node) secretEnvFor(req sockRequest) map[string]any {
	key, err := ensureLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		return map[string]any{"error": "the node cannot read its launch key: " + err.Error()}
	}
	return secrets.Process().Env(req.Ticket, req.LaunchKey, key, n.logf)
}

// secretLauncher is what this computer knows of the launcher a start hands secrets to.
func (n *Node) secretLauncher(name string) secrets.Launcher {
	if l, managed := n.managed.Launcher(name); managed {
		return secrets.Managed(name, l.AgentType())
	}
	source, script, listed := mprobe.DefaultDiscovery.SecretLaunch(name)
	return secrets.Local(name, source, script, listed)
}
