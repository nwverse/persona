//go:build !windows

package readonlyreport

import (
	"context"
	"log"
	"net"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func RefreshSocket[B any](ctx context.Context, owner SocketOwner[B], path string, source DefaultHome, pool *codexdaemon.Registry, logger *log.Logger) {
}
func RestrictSocket(ctx context.Context, c net.Conn, serve func(context.Context, net.Conn)) bool {
	return false
}
func SocketRestricted(net.Conn) (bool, error) { return false, nil }
func SubmitPlatform(ctx context.Context, c net.Conn, req nodeclient.Request, processes func() Processes, workers Workers) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
