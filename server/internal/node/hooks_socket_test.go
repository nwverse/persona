package node

import (
	"context"
	"net"

	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Protocol tests can run the handler without a filesystem listener.
func (n *Node) serveSock(ctx context.Context, c net.Conn) {
	n.serveHookConn(ctx, c, nil)
}

func (n *Node) listenOnce(ctx context.Context) (net.Listener, error) {
	path := nodeclient.SocketPath()
	owner := newSocketOwner(AttachSocketPath()+".run", nil, path)
	if err := owner.check(ctx, path, true, socketLockWait); err != nil {
		return nil, err
	}
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		owner.close(nil)
		return nil, err
	}
	context.AfterFunc(ctx, func() { owner.close(nil) })
	readonlyreport.RefreshSocket(ctx, owner, path, codexHookSource{n}, n.codexPool, n.logger)
	go owner.serve(ctx, path, n.logf, nil, func(c net.Conn, binding *socketBinding) {
		go n.serveHookConn(ctx, c, binding)
	})
	return owner.Binding(path), nil
}
