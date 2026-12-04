package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// retryWorkerReports belongs to the node connection, so manager and node restarts both resume the transport spool.
func (n *Node) retryWorkerReports(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-n.stateReady:
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		err := nodeclient.ReplayReports(ctx, func(ctx context.Context, raw any) ([]byte, error) {
			req, ok := raw.(nodeclient.Request)
			if !ok {
				return nil, errors.New("invalid report envelope")
			}
			session := n.cliAgentCaller(req)
			if session == "" || n.assistantOrigin(session) != "" || n.guestOf(session) != nil {
				return nil, errors.New("worker binding is not available")
			}
			callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			res := n.cliCall(callCtx, nil, req)
			return json.Marshal(res)
		})
		if err != nil && ctx.Err() == nil {
			n.logf("worker report replay: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
