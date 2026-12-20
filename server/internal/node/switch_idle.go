package node

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// switchAdmission orders a planned handover against new work. A read does
// not inhibit work. Only after every node has answered does the Hub redeem
// each single-use proof, briefly deferring new turns on that connection.
type switchAdmission struct {
	mu                    sync.Mutex
	probe                 sync.Mutex
	generation            uint64
	active                int
	proof                 string
	validUntil, heldUntil time.Time
}

func startsWork(method string) bool {
	switch method {
	case "assistant.send", "assistant.warm", "assistant.segment.prepare", "assistant.segment.turn",
		assistantwire.DeviceChannelStart, assistantwire.DeviceAssistantAnswerAgain, assistantwire.DeviceSessionSendOnce,
		"session.send", proto.MethodSessionSendUnseen, "session.queue.send_now", "session.a2a.send", "session.fork",
		"session.keys", "session.answer", "session.resolve", "session.compact", "session.rewind":
		return true
	}
	return devicewire.IsSessionStart(method)
}

func (a *switchAdmission) enter() (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Now().Before(a.heldUntil) {
		return nil, &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}
	}
	a.proof = ""
	a.generation++
	a.active++
	return func() { a.mu.Lock(); a.active--; a.mu.Unlock() }, nil
}

func (a *switchAdmission) inspect(ctx context.Context, check func(context.Context) bool) string {
	if !a.probe.TryLock() {
		return ""
	}
	defer a.probe.Unlock()
	a.mu.Lock()
	gen := a.generation
	a.proof = ""
	ok := a.active == 0 && !time.Now().Before(a.heldUntil)
	a.mu.Unlock()
	if !ok || ctx.Err() != nil || !check(ctx) {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || gen != a.generation || a.active != 0 || time.Now().Before(a.heldUntil) {
		return ""
	}
	a.proof = newUUID()
	a.validUntil = time.Now().Add(4 * time.Second)
	return a.proof
}

// confirm seals admission before the second native read. Work started
// outside Persona can bypass enter, so the first reading alone never suffices.
func (a *switchAdmission) confirm(ctx context.Context, proof string, check func(context.Context) bool) bool {
	if !a.probe.TryLock() {
		return false
	}
	defer a.probe.Unlock()
	a.mu.Lock()
	now := time.Now()
	if ctx.Err() != nil || proof == "" || a.proof != proof || !now.Before(a.validUntil) || now.Before(a.heldUntil) || a.active != 0 {
		a.mu.Unlock()
		return false
	}
	a.proof = ""
	// Longer than Edge's five-second decision budget. Expiry is local, so
	// neither a lost caller nor a failed peer can leave admission disabled.
	a.heldUntil = now.Add(6 * time.Second)
	a.mu.Unlock()
	quiet := check(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	if !quiet || ctx.Err() != nil || !time.Now().Before(a.heldUntil) {
		a.heldUntil = time.Time{}
		return false
	}
	return true
}

func (n *Node) checkSwitchIdle(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Machine string `json:"machine_uid"`
		Confirm string `json:"confirm"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Machine == "" || p.Machine != n.uid {
		return nil, errors.New("idle check: node identity unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if p.Confirm != "" {
		ok := n.switching.confirm(ctx, p.Confirm, n.verifySwitchIdle)
		return map[string]bool{"held": ok}, nil
	}
	return map[string]string{"proof": n.switching.inspect(ctx, n.verifySwitchIdle)}, nil
}

func (n *Node) switchSourcesQuiet() bool {
	if n.codices == nil || n.runtimes == nil || n.state == nil || n.state.isLoading() || n.sessionScope != nil ||
		n.listIncomplete.Load() || !n.canPublishSessionList() || AssistantsBusy() {
		return false
	}
	select {
	case <-n.stateReady:
	default:
		return false
	}
	n.starts.mu.Lock()
	for _, r := range n.starts.m {
		if r.ended.IsZero() {
			n.starts.mu.Unlock()
			return false
		}
	}
	n.starts.mu.Unlock()
	n.mu.Lock()
	quiet := len(n.codexStarting) == 0
	n.mu.Unlock()
	return quiet && n.runtimes.switchQuiet()
}

func (b *runtimeRegistry) switchQuiet() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, turn := range b.agyWork {
		if turn.inFlight != 0 || turn.active {
			return false
		}
	}
	for _, c := range b.conns {
		c.mu.Lock()
		peer := c.peer
		ok := c.ready && c.sessionsListed && !c.superseded && peer != nil && !slices.ContainsFunc(c.sessions, proto.BlocksPlannedSwitch)
		c.mu.Unlock()
		if !ok || c.quarantined() || peer.Pending() != 0 {
			return false
		}
		select {
		case <-peer.Done():
			return false
		default:
		}
	}
	return true
}

// verifySwitchIdle checks native sources separately from the visible list.
// Neither a filtered display nor a grace-period Codex snapshot can attest idle.
func (n *Node) verifySwitchIdle(ctx context.Context) bool {
	if !n.switchSourcesQuiet() {
		return false
	}
	gen := n.outsideListGen.Load()
	if err := n.refreshHostInventory(ctx, true); err != nil && !errors.Is(err, errNoHost) {
		return false
	}
	pass := newCodexListPass()
	rows := n.sessionListIn(ctx, false, pass)
	if ctx.Err() != nil || n.sessionListIncomplete(pass, false) || len(pass.refreshingHomes) > 0 || len(pass.unavailable) > 0 ||
		slices.ContainsFunc(rows, proto.BlocksPlannedSwitch) {
		return false
	}
	r := n.codices
	r.mu.Lock()
	servers := maps.Clone(r.remotes)
	cfg := cloneCodexConfig(r.config)
	r.mu.Unlock()
	if len(servers) != len(cfg.Servers) {
		return false
	}
	for _, spec := range cfg.Servers {
		c := servers[spec.ID]
		if c == nil || c.spec != spec || ctx.Err() != nil {
			return false
		}
		facts, err := c.observeUpdateThreads(ctx)
		if err != nil {
			return false
		}
		for _, t := range facts.Threads {
			if t.Status != proto.StatusIdle || t.PendingInteractions != 0 || t.BackgroundTerminals != 0 {
				return false
			}
		}
	}
	for _, home := range n.codexRolloutHomes("") {
		if ctx.Err() != nil || n.codexHomeStalled(home) {
			return false
		}
		if !n.codexHomeKnownAbsent(home) && n.codexHomeHasActiveTurn(home) {
			return false
		}
	}
	b := n.runtimes
	b.mu.Lock()
	conns := maps.Clone(b.conns)
	b.mu.Unlock()
	for _, c := range conns {
		var reply struct {
			Idle bool `json:"idle"`
		}
		c.mu.Lock()
		peer, ready := c.peer, c.ready && c.sessionsListed
		c.mu.Unlock()
		if !ready || peer == nil || ctx.Err() != nil || peer.Call(ctx, "runtime.check_idle", struct{}{}, &reply) != nil || !reply.Idle {
			return false
		}
		c.mu.Lock()
		unchanged := peer == c.peer
		c.mu.Unlock()
		if !unchanged {
			return false
		}
	}
	b.mu.Lock()
	same := maps.Equal(conns, b.conns)
	b.mu.Unlock()
	r.mu.Lock()
	same = same && maps.Equal(servers, r.remotes) && slices.Equal(cfg.Homes, r.config.Homes) && slices.Equal(cfg.Servers, r.config.Servers)
	r.mu.Unlock()
	return same && ctx.Err() == nil && n.outsideListGen.Load() == gen && !n.sessionListIncomplete(pass, false) && n.switchSourcesQuiet()
}
