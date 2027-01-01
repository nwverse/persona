package codexdaemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ownerQueueControls are a thread's queue controls under its connected app-server owner: Edit and Delete withdraw a
// queued submission for a top-level thread (#25130); Send now is enabled only when idle after an interrupted turn,
// where Codex pauses auto-drain until thread/queue/start resumes it (#34268).
func QueueControls(c *Remote, t Thread) (edit, sendNow *bool) {
	e, s := OwnerQueueControls(
		c.wire != nil, t.parent == "", t.interrupted, t.turn == "",
		t.status == proto.StatusWorking, t.status == proto.StatusBlocked)
	return proto.Bool(e), proto.Bool(s)
}

func (n *Registry) Owner(id string) (*Remote, Thread, error) {
	if n.Blocked(id) {
		return nil, Thread{}, errors.New("会话 ID 与另一来源重复，不能判断操作目标")
	}
	src, known := n.Source(id)
	if !known {
		return nil, Thread{}, ErrNoOwner
	}
	return n.SourceOwner(src)
}

func (n *Registry) SourceOwner(src Source) (*Remote, Thread, error) {
	n.mu.Lock()
	var remotes []*Remote
	for _, c := range n.remotes {
		remotes = append(remotes, c)
	}
	n.mu.Unlock()
	var owner *Remote
	var thread Thread
	var facts []RemoteOwnerFact
	var qualifying []*Remote
	for _, c := range remotes {
		if c.spec.Home != src.home {
			continue
		}
		c.mu.Lock()
		t, ok := c.threads[src.thread]
		ready := c.ready
		provisional := t.provisional
		// c.wire is published under c.mu in run(); snapshot it under the same lock so the fact cannot race startup.
		hasWire := c.wire != nil
		c.mu.Unlock()
		facts = append(facts, NewRemoteOwnerFact(c.spec.ID, src.home, ok, ready, ready && hasWire, provisional, false))
		if ready && ok && !provisional {
			qualifying = append(qualifying, c)
			if owner == nil {
				owner, thread = c, t
			}
		}
	}
	// The ambiguity/none decision is the codexdaemon owner-lookup rule (W9-A5a).
	selection, _ := SelectThreadOwner(src.home, src.thread, facts)
	switch selection {
	case OwnerAmbiguous:
		return nil, Thread{}, ErrMultipleOwners
	case OwnerNone:
		return nil, Thread{}, ErrNoOwner
	}
	if len(qualifying) != 1 {
		return nil, Thread{}, ErrNoOwner
	}
	return owner, thread, nil
}

// codexSharedRemoteIn is the shared app-server of home.
func (n *Registry) SharedRemote(home string, pass func(string) string) *Remote {
	if n == nil || home == "" {
		return nil
	}
	home = canonicalIn(home, n.home, pass)
	if home == "" {
		return nil
	}
	controlEndpoint := codexhome.ControlEndpoint(home)
	n.mu.Lock()
	var candidates []*Remote
	for _, c := range n.remotes {
		if c.spec.Home == home {
			candidates = append(candidates, c)
		}
	}
	n.mu.Unlock()
	facts := make([]RemoteOwnerFact, 0, len(candidates))
	byID := map[string]*Remote{}
	for _, c := range candidates {
		c.mu.Lock()
		ok := c.ready && c.wire != nil
		c.mu.Unlock()
		id := c.spec.ID
		byID[id] = c
		facts = append(facts, NewRemoteOwnerFact(id, home, false, ok, ok, false, c.spec.Endpoint == controlEndpoint))
	}
	selection, id := SelectSharedRemote(home, facts)
	if selection == OwnerOne {
		return byID[id]
	}
	return nil
}

// codexRemoteConnecting: an app-server of home is configured but not connected yet.
func (n *Registry) Connecting(home string) bool {
	n.mu.Lock()
	var remotes []*Remote
	for _, c := range n.remotes {
		remotes = append(remotes, c)
	}
	n.mu.Unlock()
	for _, c := range remotes {
		c.mu.Lock()
		connecting := c.spec.Home == home && !c.ready
		c.mu.Unlock()
		if connecting {
			return true
		}
	}
	return false
}

func ownerRefusal(err error, fallback string) error {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re
	}
	return codexdesktop.Refusal("codex_read_only", cmp.Or(err.Error(), fallback))
}

func remoteRouteID(c *Remote) proto.SessionRouteID {
	if c == nil {
		return ""
	}
	if c.spec.ID != "" {
		return proto.SessionRouteID(c.spec.ID)
	}
	return proto.SessionRouteID(c.spec.Endpoint)
}

// codexOwnerCtx returns the app-server owning session id, honoring a manager-leased app_server route in ctx (#12604).
// Without an explicit app_server route in ctx, it keeps codexOwner's existing local rules unchanged.
func (n *Registry) OwnerCtx(ctx context.Context, id string) (*Remote, Thread, error) {
	route, ok := sessionexec.RouteFrom(ctx)
	if !ok || route.Kind != proto.SessionRouteAppServer {
		return n.Owner(id)
	}
	return n.codexOwnerByRoute(id, route)
}

func (n *Registry) codexOwnerByRoute(id string, route proto.SessionRouteRef) (*Remote, Thread, error) {
	if n.Blocked(id) {
		return nil, Thread{}, errors.New("会话 ID 与另一来源重复，不能判断操作目标")
	}
	if n == nil {
		return nil, Thread{}, routeUnavailable(route)
	}
	src, known := n.Source(id)
	threadID := src.thread
	home := src.home
	if !known {
		threadID = n.people.RuntimeThread(id)
		if threadID == "" {
			return nil, Thread{}, routeUnavailable(route)
		}
	}

	n.mu.Lock()
	var remotes []*Remote
	for _, c := range n.remotes {
		remotes = append(remotes, c)
	}
	n.mu.Unlock()

	for _, c := range remotes {
		if remoteRouteID(c) != route.ID {
			continue
		}
		if home != "" && c.spec.Home != home {
			continue
		}
		c.mu.Lock()
		t, has := c.threads[threadID]
		ready := c.ready
		c.mu.Unlock()
		if ready && has && !t.provisional {
			return c, t, nil
		}
	}
	return nil, Thread{}, routeUnavailable(route)
}

// codexSessionIDForRoute maps a session ID (which may be a runtime session ID sharing a Codex thread) to the
// Codex public session ID on the leased app-server route, falling back to id if already a Codex ID or unavailable.
func (n *Registry) SessionIDForRoute(id string, route proto.SessionRouteRef) string {
	if _, known := n.Source(id); known {
		return id
	}
	c, t, err := n.codexOwnerByRoute(id, route)
	if err != nil {
		return id
	}
	if t.publicID != "" {
		return t.publicID
	}
	if pub := n.Register(c.spec.Home, t.id, t.path); pub != "" {
		return pub
	}
	return id
}

// codexLoadedSummary aggregates status and core metadata across ready app-server instances holding id's thread
// when multiple instances claim it, so a manager with session_route_leases_v1 gets accurate row metadata while
// older managers still see ReadOnlyReason = ErrMultipleOwners.
func (n *Registry) LoadedSummary(id string) (Thread, bool) {
	if n == nil {
		return Thread{}, false
	}
	src, known := n.Source(id)
	if !known {
		return Thread{}, false
	}
	n.mu.Lock()
	var remotes []*Remote
	for _, c := range n.remotes {
		if c.spec.Home == src.home {
			remotes = append(remotes, c)
		}
	}
	n.mu.Unlock()

	var best Thread
	found := false
	statusRank := func(st string) int {
		switch st {
		case proto.StatusWorking:
			return 3
		case proto.StatusBlocked:
			return 2
		case proto.StatusDone, proto.StatusIdle:
			return 1
		default:
			return 0
		}
	}
	for _, c := range remotes {
		c.mu.Lock()
		t, ok := c.threads[src.thread]
		ready := c.ready
		c.mu.Unlock()
		if !ready || !ok || t.provisional {
			continue
		}
		if !found {
			best, found = t, true
			continue
		}
		if statusRank(t.status) > statusRank(best.status) {
			best.status = t.status
		}
		if (t.status == proto.StatusWorking || t.status == proto.StatusBlocked) && t.externalTurn {
			best.externalTurn = true
		}
		if best.title == "" {
			best.title = t.title
		}
		if best.cwd == "" {
			best.cwd = t.cwd
		}
		if best.model == "" {
			best.model = t.model
		}
		if best.parent == "" {
			best.parent = t.parent
		}
	}
	return best, found
}

func (o *Registry) Interrupt(ctx context.Context, b agentexec.Binding, req agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	id := string(b.SessionID)
	defer o.exec.Writes().Take(id)()
	c, t, err := o.OwnerCtx(ctx, id)
	if errors.Is(err, ErrNoOwner) {
		if src, ok := o.Source(id); ok && o.desktop.Chat(src) {
			return o.app.ChatTurn(src.Desktop()).Interrupt(ctx, b, req)
		}
	}
	if err != nil {
		return 0, ownerRefusal(err, "仅查看")
	}
	if t.parent != "" {
		return 0, ErrNoTurn // its parent's to stop
	}
	return c.turns.Interrupt(ctx, agentexec.SessionBinding(t.id), req)
}

type Identity interface {
	OtherProduct(string) bool
	RuntimeThread(string) string
	Participants(string) (assistant, guest bool)
}

const codeRouteUnavailable = "route_unavailable"

func routeUnavailable(route proto.SessionRouteRef) error {
	return codexdesktop.Refusal(codeRouteUnavailable, fmt.Sprintf("leased route %s:%s is unavailable", route.Kind, route.ID))
}
func (n *Registry) goalOwner(ctx context.Context, id string) (GoalWire, string, error) {
	c, t, err := n.OwnerCtx(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return c, t.id, nil
}

type Desktop interface {
	Chat(Source) bool
}

func (s Source) Desktop() codexdesktop.Source {
	return codexdesktop.NewSource(s.home, s.thread, s.path)
}

// Joined reports whether the current owner sends approvals and questions
// for this thread. A second read from the terminal would ask twice.
func (n *Registry) Joined(id string) bool {
	_, thread, err := n.Owner(id)
	return err == nil && thread.joined
}
