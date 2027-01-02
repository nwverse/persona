package node

import (
	"cmp"
	"context"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/resident/update"
	"github.com/nwverse/persona/server/internal/nodeupdate"
)

// SetUpdater binds the connection's update owner to the resident's update manager, before the node serves. A stdio node
// keeps the one node.New bound, which has none.
func (n *Node) SetUpdater(manager *nodeupdate.Manager) {
	n.updater = update.NewService(n, manager, nodeupdate.NewAppBundle(runtime.GOOS, cmp.Or(n.exe, n.bin)), n.logf)
	n.updater.SetGraceSetter(n.reload)
}

// MachineUID is the identity the idle proof must match.
func (n *Node) MachineUID() string { return n.uid }

// VerifySwitchIdle is the native-source evidence check run after the display merge.
func (n *Node) VerifySwitchIdle(ctx context.Context) bool { return n.verifySwitchIdle(ctx) }

// AnnouncesHotUpdate reports whether this node hands its sessions over at update exit.
func (n *Node) AnnouncesHotUpdate() bool { return n.announcesHotUpdate() }

// RecordCommit binds the committed update to the runner inventory at commit time.
func (n *Node) RecordCommit(id, target string) error {
	return recordHotCommit(n.dir, id, target, n.Version)
}

// Confirmable reports whether every runner counted by the update is accounted for.
func (n *Node) Confirmable(version string) error { return runnerHandoverConfirmable(version) }

// Confirmed drops the transaction once node.update.confirm succeeds.
func (n *Node) Confirmed(version string) { runnerHandoverConfirmed(version) }
