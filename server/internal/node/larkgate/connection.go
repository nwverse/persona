package larkgate

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/node/actionbatchgate"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Connection owns the gate state that expires when a node connection ends.
// The first transport observation establishes the baseline. A later loss or
// replacement invalidates the policy and its approved batches together.
type Connection struct {
	mu         sync.Mutex
	epoch      uint64
	live, seen bool
	batches    actionbatchgate.Book
	cli        CLI
	local      Gates
	shared     *Gates
	policy     execpolicy.PolicyStore
	routes     Always
}

// Share joins the resident proxy before the connection starts serving.
// A standalone connection uses its own first-use proxy.
func (g *Connection) Share(shared *Gates)             { g.shared = shared }
func (g *Connection) Policy() *execpolicy.PolicyStore { return &g.policy }
func (g *Connection) Routes() *Always                 { return &g.routes }
func (g *Connection) Proxies() *Gates {
	if g.shared != nil {
		return g.shared
	}
	return &g.local
}

func (g *Connection) Lookup(shell LoginShell) CLILookup { return g.cli.Through(shell) }

func (g *Connection) Invalidate() {
	g.policy.Invalidate()
	g.batches.Reset()
}

func (g *Connection) Observe(peer *rpc.Peer) {
	var epoch uint64
	var live bool
	if peer != nil {
		epoch, live = peer.TransportEpoch()
	}
	g.ObserveTransport(epoch, live)
}

func (g *Connection) ObserveTransport(epoch uint64, live bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen && (g.epoch != epoch || g.live != live) {
		g.Invalidate()
	}
	g.epoch, g.live, g.seen = epoch, live, true
}

// BatchSessions supplies the session facts at inspection, arming and consumption.
type BatchSessions interface {
	CommandRole(session string) (assistant, detachable bool)
	BatchAccess(session string) (origin, mode string, guest bool)
	BatchIdentity(checkPolicy bool) (machine string, valid bool)
}

// Batches binds the connection's book to its policy and live peer.
type Batches struct {
	connection *Connection
	store      *execpolicy.PolicyStore
	peer       *rpc.Peer
	sessions   BatchSessions
	checks     sessionChecks
}

func (n Batches) origin(session string) (string, uint64, bool) {
	if n.peer == nil || session == "" {
		return "", 0, false
	}
	assistant, _ := n.sessions.CommandRole(session)
	if !assistant || n.connection.Proxies().Existing().SpaceSession(session) || n.checks.RemoteSession(session) {
		return "", 0, false
	}
	origin, mode, guest := n.sessions.BatchAccess(session)
	epoch, live := n.peer.TransportEpoch()
	machine, valid := n.sessions.BatchIdentity(live && !guest && origin != "inbox" && mode != proto.ModePlan)
	return machine, epoch, valid
}

func (n Batches) Prepare(ctx context.Context, snapshot execpolicy.Snapshot, b proto.ActionBatch, approve bool) ([]proto.ActionContext, error) {
	cfg, known := snapshot.Config(), snapshot.Verified()
	machine, epoch, local := n.origin(string(b.SessionID))
	if !known || !local || machine != string(b.MachineID) || len(b.Items) > actionbatch.MaxItems {
		return nil, actionbatchgate.ErrUnavailable
	}
	gates := make([]proto.CommandGate, len(b.Items))
	calls := make([]LarkCall, len(b.Items))
	for i, a := range b.Items {
		index := slices.IndexFunc(cfg.Gates, func(g proto.CommandGate) bool { return g.Command == a.Command })
		if index < 0 {
			return nil, actionbatchgate.ErrUnavailable
		}
		g := cfg.Gates[index]
		c := LarkCall{Gate: index, Method: a.Method, Path: a.Path, Query: a.Query, Account: NormalizeAgentAccount(a.Account), Body: a.Body, BodyLiteral: true}
		if _, ok := GateAgentToken(g); !ok || !IsLarkGateTitle(g.Title) || !LarkCallUserMessageSend(c) || LarkDecision(cfg, c) != "confirm" || LarkCallHasVoiceHardBlocks(cfg, c) {
			return nil, actionbatchgate.ErrUnavailable
		}
		gates[i], calls[i] = g, c
	}
	if ctx.Err() != nil || n.connection.batches.Prepare(b, machine, epoch, snapshot.Generation(), gates, approve) != nil {
		return nil, actionbatchgate.ErrUnavailable
	}
	if approve {
		return nil, nil
	}
	meta := make([]proto.ActionContext, len(calls))
	for i, c := range calls {
		bounded, cancel := context.WithTimeout(ctx, LarkCardContextTimeout)
		m := LarkContextFromGate(bounded, n.peer, cfg, c)
		cancel()
		meta[i] = proto.ActionContext{Chat: StripUnsafeDisplay(m.Chat), Sender: StripUnsafeDisplay(m.ReplySender), Excerpt: StripUnsafeDisplay(m.ReplyText)}
	}
	return meta, nil
}

func (n Batches) Match(ctx context.Context, generation uint64, session string, g proto.CommandGate, c LarkCall, consume bool) (proto.LarkLetThrough, bool) {
	a, ok := BatchAction(g, c, consume)
	if !ok {
		return proto.LarkLetThrough{}, false
	}
	machine, epoch, local := n.origin(session)
	if !local || n.store.Snapshot().Generation() != generation {
		return proto.LarkLetThrough{}, false
	}
	if consume {
		return n.connection.batches.Consume(machine, session, epoch, generation, a)
	}
	return n.connection.batches.Arm(machine, session, epoch, generation, a, func(card string) bool {
		check, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var received bool
		return n.peer.Call(check, nodeproto.DeliveryConfirmed, card, &received) == nil && received && n.store.Snapshot().Generation() == generation
	})
}

// MetadataPeer supplies a nil interface when the connection has no peer. Local
// metadata reads still work, while relayed reads need a live peer.
func (n Link) MetadataPeer() RelayPeer {
	peer := n.Peer()
	if peer == nil {
		return nil
	}
	return peer
}
