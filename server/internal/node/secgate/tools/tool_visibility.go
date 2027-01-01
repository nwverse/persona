package tools

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookreceipt"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	mcpDiscoverFlightTimeout = 45 * time.Second
	mcpPrewarmTimeout        = 10 * time.Second
	mcpPrewarmMaxFlights     = 16
)

type mcpFlightKey = assistantwire.FlightKey[localext.Key]
type mcpDiscoverFlight = assistantwire.DiscoverFlight

// State is per node. Each approval object owns its own lock and transitions.
// Only the catalog can access the visibility cache, including its in-flight calls.
type State struct {
	cache      assistantwire.VisibilityCache[localext.Key, localext.Snapshots]
	authorizer hooks.Authorizer
	questions  hooks.Questions
	receipts   hookreceipt.Queue
}

func (s *State) Authorizer() *hooks.Authorizer { return &s.authorizer }
func (s *State) Questions() *hooks.Questions   { return &s.questions }
func (s *State) Receipts() *hookreceipt.Queue  { return &s.receipts }

// CatalogSessions supplies trusted launch metadata. These reads can take session
// locks, so they always precede acquisition of the cache lock.
type CatalogSessions interface {
	Origin(string) string
	CanonicalSession(string) string
}

type CatalogGuests interface {
	MCPSessionID(string) string
	Lookup(string, string, bool) (bool, bool, string, []string, string)
}

type Catalog struct {
	state                 *State
	peer                  *rpc.Peer
	managerToolVisibility *atomic.Bool
	sessions              CatalogSessions
	guests                CatalogGuests
	flags                 nodeassistant.SessionFlags
	records               *record.Store
	processes             *nodeassistant.Owner
}

func (s *State) Catalog(peer *rpc.Peer, manager *atomic.Bool, sessions CatalogSessions, guests CatalogGuests, flags nodeassistant.SessionFlags, records *record.Store, processes *nodeassistant.Owner) Catalog {
	return Catalog{s, peer, manager, sessions, guests, flags, records, processes}
}

func (s *State) SnapshotCount() int {
	c := &s.cache
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return c.Snapshots.Len()
}

func (s *State) Evict(session string) { localext.EvictSession(&s.cache, session) }

func (s *State) Invalidate() {
	c := &s.cache
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.Epoch++
	localext.ClearLocked(c)
}

// Launch starts with a fresh snapshot, including retries and cold compactions.
func (n Catalog) Launch(ctx context.Context, id, cwd, set string, guest, claudePrewarm bool) string {
	session := n.guests.MCPSessionID(id)
	return localext.ProbePrepareAndWarm(ctx, &n.state.cache, n.Discover, session, id, cwd, set, guest, func() {
		if claudePrewarm && !guest {
			n.Prewarm(id, true, localext.ClaudePrewarmQuery(id, cwd, set))
		}
	})
}

// visibilityStateLocked also notices transport resumes, when the same Node and runtimes remain in use.
func (n Catalog) visibilityStateLocked() (epoch uint64, transport uint64, live bool) {
	c := &n.state.cache
	if n.peer == nil {
		return c.Epoch, c.Transport, false
	}
	transport, live = n.peer.TransportEpoch()
	if !live || transport != c.Transport {
		c.Epoch++
		c.Transport = transport
		localext.ClearLocked(c)
	}
	return c.Epoch, c.Transport, live
}

func (n Catalog) Normalize(params assistantwire.MCPToolsQuery) assistantwire.MCPToolsQuery {
	if params.ToolSet == "" && params.SessionID != "" && n.sessions.Origin(params.SessionID.String()) == "aside" {
		params.ToolSet = "aside"
	}
	params.ModelSourceKnown, params.ModelSourceRoutine = false, ""
	if routine, known := n.assistantRoutineAttestation(params.SessionID.String()); known {
		params.ModelSourceKnown, params.ModelSourceRoutine = true, routine
	}
	n.flags.RouterMCPAttestation(params.SessionID.String()).ApplyQuery(&params)
	return params
}

// assistantRoutineAttestation reads only node-owned start/process metadata. Discovery fields arriving from a runtime
// are deliberately overwritten above, so a model cannot turn a routine id into page authority.
func (n Catalog) assistantRoutineAttestation(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	if n.records != nil {
		if st, ok := n.records.Get(id); ok && st.ModelSource().Role == "routine" && st.ModelSource().Routine != "" {
			return st.ModelSource().Routine, true
		}
	}
	idn, ok := n.processes.Local(id)
	if !ok {
		return "", false
	}
	if idn.ModelRoutine != "" {
		return idn.ModelRoutine, true
	}
	return "", false
}

// recordLocked publishes a decision only for a named session with a successful reply.
func (n Catalog) recordLocked(session string, res assistantwire.MCPToolsReply) {
	if session == "" || res.Error != "" {
		return
	}
	c := &n.state.cache
	if c.Decisions == nil {
		c.Decisions = make(map[string]assistantwire.ToolVisibilityDecision)
	}
	c.Decisions[session] = localext.DiscoveryVisibility(res)
}

// A manager that negotiated visibility must include the decision in a fresh reply.
func (n Catalog) missingVisibility(params assistantwire.MCPToolsQuery, res assistantwire.MCPToolsReply) bool {
	return n.managerToolVisibility.Load() && (params.SessionID != "" || params.VisibilityOnly) && res.Error == "" && res.ToolVisibility == nil
}

func (n Catalog) runMCPDiscoverFlight(ctx context.Context, peer *rpc.Peer, params assistantwire.MCPToolsQuery, key localext.Key, fkey mcpFlightKey, flight *mcpDiscoverFlight) {
	flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpDiscoverFlightTimeout)
	defer cancel()
	var res assistantwire.MCPToolsReply
	err := peer.Call(flightCtx, assistantwire.NodeMCPTools, params, &res)

	c := &n.state.cache
	c.Mu.Lock()
	retired := c.Flights[fkey] != flight
	if !retired {
		delete(c.Flights, fkey)
	}
	if err == nil {
		current, curTransport, curLive := n.visibilityStateLocked()
		if !curLive || fkey.Epoch != current || fkey.Transport != curTransport {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else if retired {
			// The revision-aware watcher won the race. Give earlier callers the accepted directory when
			// it covers their client variant, or let them retry without restoring the obsolete snapshot.
			var ok bool
			if res, ok = c.Snapshots.Get(key, curTransport, current, localext.NowTime(c)); !ok {
				err = i18n.Err("assistant-tool_visibility.unavailable")
			}
		} else if n.missingVisibility(params, res) {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else {
			n.recordLocked(params.SessionID.String(), res)
			if localext.Cacheable(res) {
				c.Snapshots.Put(key, curTransport, current, res, localext.NowTime(c))
			}
		}
	}
	flight.Res = res
	flight.Err = err
	close(flight.Done)
	c.Mu.Unlock()
}

// Prewarm starts a bounded, non-blocking tool-snapshot discovery for session so a cold cache miss
// overlaps with runtime process startup instead of counting against a runtime's MCP preload deadline.
func (n Catalog) Prewarm(session string, assistant bool, override ...assistantwire.MCPToolsQuery) {
	if session == "" {
		return
	}
	if assistant {
		session = n.sessions.CanonicalSession(session)
	}
	if isGuest, _, _, _, _ := n.guests.Lookup(session, "", false); session == "" || isGuest {
		return
	}
	params := n.Normalize(localext.PrewarmQuery(session, assistant, override...))
	key, cacheable := localext.CacheKey(params)
	if !cacheable {
		return
	}
	c := &n.state.cache
	c.Mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.Mu.Unlock()
		return
	}
	if _, ok := c.Snapshots.Get(key, transport, epoch, localext.NowTime(c)); ok {
		c.Mu.Unlock()
		return
	}
	fkey := mcpFlightKey{Transport: transport, Epoch: epoch, Key: key}
	if c.Flights[fkey] != nil || len(c.Flights) >= mcpPrewarmMaxFlights {
		c.Mu.Unlock()
		return
	}
	c.Mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpPrewarmTimeout)
		defer cancel()
		_, _ = n.Discover(ctx, params)
	}()
}

func (n Catalog) Discover(ctx context.Context, params assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
	params = n.Normalize(params)
	session := params.SessionID.String()
	key, cacheable := localext.CacheKey(params)

	c := &n.state.cache
	c.Mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.Mu.Unlock()
		return assistantwire.MCPToolsReply{}, errors.New("Persona hub is not connected")
	}
	peer := n.peer
	if cacheable {
		if hit, ok := c.Snapshots.Get(key, transport, epoch, localext.NowTime(c)); ok {
			n.recordLocked(session, hit)
			c.Mu.Unlock()
			return hit, nil
		}
		fkey := mcpFlightKey{Transport: transport, Epoch: epoch, Key: key}
		flight := c.Flights[fkey]
		if flight == nil {
			if err := ctx.Err(); err != nil {
				c.Mu.Unlock()
				return assistantwire.MCPToolsReply{}, err
			}
			flight = &mcpDiscoverFlight{Done: make(chan struct{})}
			if c.Flights == nil {
				c.Flights = make(map[mcpFlightKey]*mcpDiscoverFlight)
			}
			c.Flights[fkey] = flight
			go n.runMCPDiscoverFlight(ctx, peer, params, key, fkey, flight)
		}
		c.Mu.Unlock()
		select {
		case <-ctx.Done():
			return assistantwire.MCPToolsReply{}, ctx.Err()
		case <-flight.Done:
			if flight.Err != nil {
				return assistantwire.MCPToolsReply{}, flight.Err
			}
			return localext.Clone(flight.Res), nil
		}
	}
	c.Mu.Unlock()

	var res assistantwire.MCPToolsReply
	if err := peer.Call(ctx, assistantwire.NodeMCPTools, params, &res); err != nil {
		return res, err
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	current, curTransport, curLive := n.visibilityStateLocked()
	if !curLive || epoch != current || transport != curTransport {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	if n.missingVisibility(params, res) {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	n.recordLocked(session, res)
	if params.Revision != "" && session != "" && !res.Unchanged {
		c.Snapshots.Evict(session)
		if params.WithSOTASurface && params.SOTAClient != nil {
			for key := range c.Flights {
				if key.Key.CompactFor(session) {
					delete(c.Flights, key)
				}
			}
		}
		params.Revision = ""
		if watchKey, ok := localext.CacheKey(params); ok && localext.Cacheable(res) {
			c.Snapshots.Put(watchKey, curTransport, current, res, localext.NowTime(c))
		}
	}
	return res, nil
}

func (n Catalog) Visible(ctx context.Context, session, name string) bool {
	return n.VisibleThrough(ctx, session, name, name)
}

func (n Catalog) VisibleThrough(ctx context.Context, session, name, authority string) bool {
	c := &n.state.cache
	c.Mu.Lock()
	_, _, live := n.visibilityStateLocked()
	decision := c.Decisions[session]
	c.Mu.Unlock()
	if !live {
		return false
	}
	if decision.Mode == assistantwire.ToolVisibilityOpen {
		return true
	}
	// Recheck missing, restricted and fail-closed decisions. An empty session never borrows any cached decision.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := n.Discover(ctx, assistantwire.MCPToolsQuery{
		SessionID: wireids.SessionID(session), VisibilityOnly: true,
	})
	return err == nil && res.Error == "" && localext.DiscoveryVisibility(res).AllowsAdapter(name, authority)
}

func Denied() proto.ToolResult {
	return proto.TextResult(i18n.Err("assistant-tool_visibility.refused").Error(), true)
}
