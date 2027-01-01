//go:build !linux && !darwin && !windows

package node

import (
	"net"

	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
)

// ccPluginPeerPID: not known here, so the plugin is handed nothing.
func ccPluginPeerPID(net.Conn) (int, error) { return 0, localrpc.ErrNoPeer }

func hookParentPID() func(int) (int, error) { return parentPID }
