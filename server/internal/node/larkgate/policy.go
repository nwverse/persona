package larkgate

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sessionChecks supplies the live execution context of a proxy address.
type sessionChecks interface {
	RemoteSession(string) bool
	TaintConfirms(string) bool
	ApproveLarkCLI(http.ResponseWriter, *http.Request, string, bool, bool)
}

// PolicyUpdates publishes a refreshed boundary on the same live connection.
type PolicyUpdates interface {
	Peer() *rpc.Peer
	PublishCommandPolicy(execpolicy.Snapshot, bool)
}

// Link is the proxy endpoint for a single logical connection. Its identity
// remains comparable across requests so a reconnect cannot steal a lease.
type Link struct {
	sessionChecks
	conn       *Connection
	updates    PolicyUpdates
	batch      BatchSessions
	standalone bool
	logger     *log.Logger
}

func (g *Connection) Bind(runtime sessionChecks, updates PolicyUpdates, batch BatchSessions, standalone bool, logger *log.Logger) Link {
	return Link{runtime, g, updates, batch, standalone, logger}
}

func (n Link) Policy() *execpolicy.PolicyStore { return n.conn.Policy() }
func (n Link) ObserveTransport()               { n.conn.Observe(n.Peer()) }
func (n Link) Batches() Batches {
	return Batches{n.conn, n.Policy(), n.Peer(), n.batch, n.sessionChecks}
}
func (n Link) SpendBatch(ctx context.Context, generation uint64, session string, g proto.CommandGate, c LarkCall) (proto.LarkLetThrough, bool) {
	return n.Batches().Match(ctx, generation, session, g, c, true)
}

func (n Link) Proxy() *Proxy {
	p := n.conn.Proxies().Use()
	if n.standalone && p.Serving() != n {
		p.Serve(n)
	}
	return p
}

// Config asks the hub for the assistant's Lark config (gate rules, lark-cli, plugins' command gates), at
// most once a minute (it may change). An ordinary refresh outage keeps the last good config; an explicit invalidation or
// transport replacement instead leaves deny-only metadata until Refresh commits a fresh response.
func (n Link) Config(ctx context.Context) proto.AssistantLark { return n.Snapshot(ctx).Config() }

// HasCommandGates reports whether the active hub config defines any command gate or command-gate rule.
func (n Link) HasCommandGates(ctx context.Context) bool {
	cfg := n.Config(ctx)
	return len(cfg.Gates) > 0 || len(cfg.Policy.Rules) > 0
}
func (n Link) Known(ctx context.Context) (proto.AssistantLark, bool) {
	snap := n.Snapshot(ctx)
	return snap.Config(), snap.Verified()
}
func (n Link) Snapshot(ctx context.Context) execpolicy.Snapshot { return n.Refresh(ctx, time.Minute) }
func (n Link) Refresh(ctx context.Context, maxAge time.Duration) execpolicy.Snapshot {
	n.ObserveTransport()
	if snap := n.conn.policy.Snapshot(); (maxAge > 0 && snap.Fresh(maxAge)) || n.Peer() == nil {
		return snap
	}
	return execpolicy.Refresh(ctx, &n.conn.policy, 10*time.Second, maxAge,
		func() (*rpc.Peer, uint64, bool, bool) {
			peer := n.Peer()
			if peer == nil {
				return nil, 0, false, false
			}
			n.ObserveTransport()
			epoch, live := peer.TransportEpoch()
			return peer, epoch, live, true
		},
		func(callCtx context.Context, peer *rpc.Peer) (proto.AssistantLark, error) {
			var cfg proto.AssistantLark
			if err := peer.Call(callCtx, "assistant.lark", struct{}{}, &cfg); err != nil {
				return proto.AssistantLark{}, err
			}
			RelayGates(&cfg)
			return cfg, nil
		},
		func() { n.ObserveTransport() },
		n.updates.PublishCommandPolicy,
		func(err error) { n.Logf("assistant: Feishu gate config from hub: %v", err) },
	)
}

// GatePolicy reads the configuration for a request at a gate's address: when the config has no such gate, or its
// address is not in its environment yet (a gate added or re-configured on the hub after the process started), the hub is
// asked again at most every GateRefreshInterval instead of waiting out the usual minute (#13540).
func (n Link) GatePolicy(ctx context.Context, command string) execpolicy.Snapshot {
	snapshot := n.Snapshot(ctx)
	if !GateAddressMissing(snapshot.Config().Gates, command) || n.Peer() == nil {
		return snapshot
	}
	// Both the last success and the last attempt throttle it, so an outage does not call the hub on every gate request.
	if !n.conn.policy.BeginRefresh(time.Now(), GateRefreshInterval) {
		return snapshot
	}
	return n.Refresh(ctx, 0)
}

func (n Link) Connection() *Connection { return n.conn }
func (n Link) Peer() *rpc.Peer         { return n.updates.Peer() }
func (n Link) Logf(format string, args ...any) {
	if n.logger != nil {
		n.logger.Printf(format, args...)
	}
}
