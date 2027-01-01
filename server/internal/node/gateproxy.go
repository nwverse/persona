package node

import (
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/noderunner"
)

func (n *Node) commandLink() larkgate.Link {
	return n.commands.Bind(n, n, n, n.logical == nil, n.logger)
}

func (n *Node) PublishCommandPolicy(snap execpolicy.Snapshot, changed bool) {
	policy, generation, _ := snap.Boundary()
	n.recordWriteBoundary(policy, snap.Sequence())
	if changed {
		go n.refreshRuntimeWriteProfiles(policy, generation)
	}
}

// runnerGateSocket serves the gate proxy over the runner's private local socket. The path goes through noderunner's
// AF_UNIX length resolution, so an over-long data directory maps to the same deterministic short root the runner and
// cleanup use.
func (n *Node) runnerGateSocket(id string) (string, func(), error) {
	socket, err := noderunner.GatePath(n.dir, id)
	if err != nil {
		return "", nil, err
	}
	closeGate, err := n.commandLink().Proxy().ListenUnix(socket)
	if err != nil {
		return "", nil, err
	}
	return socket, closeGate, nil
}
