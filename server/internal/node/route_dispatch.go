package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// codeRouteUnavailable is returned when a manager-leased route is no longer live/loaded on this node (#12604).
const codeRouteUnavailable = "route_unavailable"

func withSessionRoute(ctx context.Context, route proto.SessionRouteRef) context.Context {
	return context.WithValue(ctx, sessionexec.RouteKey{}, route)
}

func sessionRouteFrom(ctx context.Context) (proto.SessionRouteRef, bool) {
	route, ok := ctx.Value(sessionexec.RouteKey{}).(proto.SessionRouteRef)
	return route, ok && route.Valid()
}

func routeUnavailable(route proto.SessionRouteRef) error {
	return refusal(codeRouteUnavailable, fmt.Sprintf("leased route %s:%s is unavailable", route.Kind, route.ID), nil)
}

func (n *Node) onRouteFenceEvent(event string, params json.RawMessage) bool {
	if event != nodeproto.EventRouteFence {
		return false
	}
	var p struct {
		SessionID string                  `json:"session_id"`
		Route     *proto.SessionRouteRef  `json:"route"`
		Epoch     proto.SessionRouteEpoch `json:"route_epoch"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" || p.Epoch == "" {
		return true
	}
	var route proto.SessionRouteRef
	if p.Route != nil && p.Route.Valid() {
		route = *p.Route
	}
	n.execution().Routes().Advance(n.resolveAlias(p.SessionID), route, p.Epoch)
	return true
}

type admissionKey struct{}

func admissionFrom(ctx context.Context) sessionexec.Admission {
	a, _ := ctx.Value(admissionKey{}).(sessionexec.Admission)
	return a
}

func parseRouteParamStrict(params json.RawMessage) (proto.SessionRouteRef, bool, bool) {
	return runtimeextras.ParseRouteParamStrict(params)
}

// RuntimeThread returns the Codex thread UUID named by a connected runtime session id, if any.
func (n *Node) RuntimeThread(id string) string {
	if n.runtimes == nil || id == "" {
		return ""
	}
	n.runtimes.mu.Lock()
	conns := make([]*runtimeConn, 0, len(n.runtimes.conns))
	for _, h := range n.runtimes.conns {
		if h.superseded {
			continue
		}
		conns = append(conns, h)
	}
	n.runtimes.mu.Unlock()
	for _, h := range conns {
		h.mu.Lock()
		thread := h.codexThreads[id]
		h.mu.Unlock()
		if thread != "" {
			return thread
		}
	}
	return ""
}

// The pane on a dialog answer is a constraint, never authority to type. A host
// scan can omit a slow pane, so confirm a missing binding once before refusing.
func (n *Node) confirmCodexPane(ctx context.Context, id, pane string, expected proto.SessionRouteRef) bool {
	// Runtime membership can coexist with a local pane. AllowsTerminal
	// already rejects a lease that selects the runtime instead.
	if _, live := n.agent(id); !live {
		h, ref, err := n.paneHost(pane)
		_, known := n.codexPool.Source(id)
		if !known || err != nil || ref.Kind != host.Herdr && ref.Kind != host.HerdrCore || n.refreshHostForPaneStrict(ctx, h, pane) != nil {
			return false
		}
	}
	return !n.codexBlocked(id) && n.codexTerminalControlRoute("session.keys", id) == expected
}

// codexTerminalControlRoute selects the live Codex pane on this session's own row.
// The caller has already checked the lease epoch. An app-server lease can carry chat,
// but only this pane can take its screen's keys or close its terminal.
func (n *Node) codexTerminalControlRoute(method, id string) proto.SessionRouteRef {
	if method != "session.keys" && method != "session.close" && method != nodeproto.MethodSessionClear {
		return proto.SessionRouteRef{}
	}
	a, ok := n.agent(id)
	if !ok || a.Agent != "codex" || a.PaneID == "" || a.AgentStatus == proto.StatusOffline || n.isAssistantSession(id) {
		return proto.SessionRouteRef{}
	}
	h, _, err := n.paneHost(a.PaneID)
	if err != nil || !drivesScreen(h) {
		return proto.SessionRouteRef{}
	}
	if method == "session.close" {
		if _, ok := h.(host.Organizer); !ok {
			return proto.SessionRouteRef{}
		}
	}
	return terminalAgentRoute(a).Ref()
}

// runtimeForRoute finds the specific connected runtime matching a manager-leased runtime route (#12604).
func (n *Node) runtimeForRoute(route proto.SessionRouteRef) (*runtimeConn, string, bool) {
	h, sid, _, ok := n.runtimeForRouteGen(route)
	return h, sid, ok
}

func (n *Node) runtimeForRouteGen(route proto.SessionRouteRef) (*runtimeConn, string, uint64, bool) {
	if n.runtimes == nil || route.Kind != proto.SessionRouteRuntime {
		return nil, "", 0, false
	}
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	var best *runtimeConn
	var bestSID string
	var bestGen uint64
	for _, h := range n.runtimes.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if !h.ready {
			h.mu.Unlock()
			continue
		}
		rtID, gen := h.hello.Runtime, h.profileGen
		for i := range h.sessions {
			s := &h.sessions[i]
			if s.SessionID != "" && runtimeRouteID(rtID, s.SessionID) == route.ID && s.Status != proto.StatusOffline {
				if best == nil || h.serial > best.serial {
					best, bestSID, bestGen = h, s.SessionID, gen
				}
				break
			}
		}
		h.mu.Unlock()
	}
	return best, bestSID, bestGen, best != nil
}

// paneForRoute resolves the exact live terminal pane named by a manager-leased terminal route (#12604).
func (n *Node) paneForRoute(id string, route proto.SessionRouteRef) (string, error) {
	if a, ok := n.agent(id); ok && a.PaneID != "" && a.AgentStatus != proto.StatusOffline && terminalRouteID(a.PaneID) == route.ID {
		return a.PaneID, nil
	}
	for _, a := range n.contestedPanesSnapshot()[id] {
		if a.PaneID != "" && a.AgentStatus != proto.StatusOffline && terminalRouteID(a.PaneID) == route.ID {
			return a.PaneID, nil
		}
	}
	return "", routeUnavailable(route)
}

// terminalRouteAliasSession resolves a companion address a manager leased a terminal route for
// (agy-<conversation>) to the pane-derived row id the route names. An address no live pane shows,
// or a lease for another pane, stays unresolved so paneForRoute refuses it as before.
func (n *Node) terminalRouteAliasSession(id string, route proto.SessionRouteRef) string {
	if _, ok := agyConversationID(id); !ok {
		return id
	}
	rowID, a, _ := n.agyOpenIn(id)
	if rowID == "" || terminalRouteID(a.PaneID) != route.ID || a.AgentStatus == proto.StatusOffline {
		return id
	}
	return rowID
}

// codexServes reports whether an app-server answers for session id: the one the manager's route names, or, without a
// route, that of a Codex which no terminal here runs. A session a connected runtime lists is the runtime's, also when
// its thread is in this machine's own Codex inventory (a Codex CLI process the runtime hosts, #12604).
func (n *Node) codexServes(id string, route proto.SessionRouteRef, hasRoute bool) bool {
	if hasRoute {
		return route.Kind == proto.SessionRouteAppServer
	}
	h, _, _ := n.runtimes.belongs(id)
	return h == nil && n.externalCodex(id)
}

// turnOwner finds the connection that runs session id's turn: an app-server, else the plugin the manager's route names,
// else the plugin that has the session, else the terminal. It is nil when the turn is the assistant's or belongs to a
// session handleMethod has calls of its own for: a work agent's pane, also where it holds a plugin's session (Agy,
// Cursor), a pane without a reader, a stopped omp and a stored Cursor conversation. The binding names the session as the
// owner knows it.
func (n *Node) turnOwner(ctx context.Context, id string, route proto.SessionRouteRef, hasRoute bool, hubAt time.Time) (agentexec.Interrupter, agentexec.Binding, error) {
	const method = "session.interrupt"
	none := agentexec.Binding{}
	assistantTarget := func() (agentexec.Interrupter, agentexec.Binding, error) {
		return n.resolveAssistant(ctx, id, n.assistantInput(hubAt))
	}
	if n.codexServes(id, route, hasRoute) {
		return n.codexPool, agentexec.SessionBinding(id), nil
	}
	paneNamed := hasRoute && route.Kind != proto.SessionRouteRuntime // by the manager: no plugin and no work agent is asked
	if err := n.awaitStateLoaded(ctx); err != nil {
		return nil, none, err
	}
	if n.runtimeAssistant(id) || paneNamed && n.isAssistantSession(id) {
		return assistantTarget()
	}
	if paneNamed {
		return terminalTurn{n}, agentexec.SessionBinding(id), nil
	}
	turn, live, err := runtimeTurn{n: n, leased: hasRoute}, true, error(nil)
	if hasRoute {
		if turn.h, id, turn.gen, live = n.runtimeForRouteGen(route); !live {
			return nil, none, routeUnavailable(route)
		}
		if turn.gen, turn.memRev, err = n.validateDesktopOwner(ctx, method, id, turn.h, turn.gen, true); err != nil {
			return nil, none, err
		}
	}
	if _, _, held := n.agyOpenCall(method, id); held {
		return nil, none, nil
	}
	if !hasRoute {
		if a, live := n.agent(id); live && a.Agent == cursorAgent {
			return nil, none, nil
		}
		if turn.h, turn.gen, turn.memRev, err = n.runtimeForGen(ctx, method, id); err != nil {
			return nil, none, err
		}
		if turn.h == nil {
			a, _ := n.agent(id)
			_, work := n.workAgentPaneOwner(a)
			if _, unread := n.terminalOnly(id); work || unread || n.ompStopped(method, id) || n.cursorStored(method, id) {
				return nil, none, nil
			}
			if n.isAssistantSession(id) {
				return assistantTarget()
			}
			return terminalTurn{n}, agentexec.SessionBinding(id), nil
		}
	}
	return turn, agentexec.SessionBinding(id), nil
}

// runtimeTurn interrupts a session of the plugin connected as h, unless h is no longer what the lookup found.
type runtimeTurn struct {
	n           *Node
	h           *runtimeConn
	gen, memRev uint64
	leased      bool
}

func (o runtimeTurn) Interrupt(ctx context.Context, b agentexec.Binding, req agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	id := string(b.SessionID)
	desktop := isAgyDesktopSessionID(id)
	ctx = runtimeextras.WithRuntimeDispatchCtx(ctx, o.gen, o.leased)
	if desktop {
		ctx = runtimeextras.WithRuntimeDesktopDispatchCtx(ctx, o.gen, o.leased, o.memRev)
	}
	dispatch := runtimeDispatchFrom(ctx)
	gen, err := o.n.runtimes.checkDispatchCtx(o.h, id, desktop, dispatch)
	if err != nil {
		return 0, err
	}
	o.h.mu.Lock()
	can := o.h.hello.Caps.Interrupt
	o.h.mu.Unlock()
	if !can {
		return 0, errRuntimeUnsupported(o.h.label(), "中断")
	}
	return o.n.interruptRuntimeTurn(runtimeextras.PreserveRuntimeDispatchCtx(ctx, dispatch, gen), o.h, id, req.Interactive, req.Source, req.Reason)
}

// terminalTurn interrupts a session in a terminal: one Esc in its pane, unless whoever runs there says that Esc stops
// nothing now. It does not wait for the session's write lock, so a message on its way in never holds Stop back.
type terminalTurn struct{ n *Node }

func (o terminalTurn) Interrupt(ctx context.Context, b agentexec.Binding, req agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	n, id := o.n, string(b.SessionID)
	if _, live := n.agent(id); !live {
		// A claude outside Persona's panes (the desktop app's, another terminal's): through its inbox (claudebg.go).
		if handled, err := n.interruptOutside(ctx, id); err != nil {
			return 0, err
		} else if handled {
			return agentexec.InterruptRequested, nil
		}
	}
	if err := n.switching().Refusal(id); err != nil { // as keys says it, before the turn's state
		return 0, err
	}
	// Resolve once, then judge the agent on that actual route. paneFor may discover a host agent or an outside
	// tmux Claude that the first lookup did not know; both need the same no-Esc-on-idle guard (#10827).
	pane, err := n.paneFor(ctx, id)
	over := n.turnOver(id) // before the key: the Escape itself may end a turn
	background := over && n.backgroundRuns(id)
	if err == nil {
		a, live := n.agent(id)
		if !n.paneOwner(paneSend{n: n, id: id}, a).escStops(ctx, pane, a, live) {
			if !live {
				// There is no host agent for turnOver here: the owner's own word proves the foreground is over. Keep the
				// background-specific result on this route too, instead of reporting plain not_running (#10828).
				background = n.backgroundRuns(id)
			}
			if background {
				// No Escape goes into a finished turn's box (#10827), but a background command still running is not a
				// successful interruption either: keep #10828's explicit outcome and terminal recovery instruction.
				return 0, refusal(proto.CodeTurnOverBackground, i18n.T(i18n.From(ctx), "rpc-errors."+proto.CodeTurnOverBackground), nil)
			}
			return agentexec.InterruptNotRunning, nil
		}
	}
	qPath := n.transcriptPath(id)
	qStat, _ := os.Stat(qPath) // nil without a transcript
	n.listPolicy.Suggestions().Drop(id)
	if err != nil {
		return 0, err
	}
	n.logf("session %s: sending Esc source=session.interrupt at_ms=%d", id, time.Now().UnixMilli())
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return 0, err
	}
	outcome, err := termhost.NewPaneDriver(h, ref).Interrupt(ctx, b, req)
	if err != nil {
		return 0, err
	}
	n.withdraws.rearm(id)
	if qPath != "" {
		n.forgetMeta(qPath)
		n.notifySessionsSoon()
		if qStat != nil {
			transcripttail.GoWatchQueueChanges(&n.firstWait, n.firstPromptParent, qPath, qStat.Size(), qStat.ModTime(), func() {
				n.forgetMeta(qPath)
				n.notifySessionsSoon()
			})
		}
	}
	return outcome, nil
}
