package sessionlist

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Routes collects candidates from the three existing route owners on demand.
type Routes struct {
	panes     *panes.PaneBook
	owners    *Ownership
	codexPool *codexdaemon.Registry
	runtimes  *runtimeowner.Directory
}

func NewRoutes(p *panes.PaneBook, owners *Ownership, pool *codexdaemon.Registry, runtimes *runtimeowner.Directory) Routes {
	return Routes{p, owners, pool, runtimes}
}

// sessionRoutesCheck is the Doctor check name for sessions with more than one Persona-side route (#12604).
const sessionRoutesCheck = "session-routes"

// doctorSessionRoutes is one multi-route session reported by the computer's Doctor (#12604).
type doctorSessionRoutes struct {
	SessionID string               `json:"session_id"`
	Routes    []proto.SessionRoute `json:"routes"`
}

type codexHomeThread struct {
	home   string
	thread string
}

// sessionRouteIndex is an in-memory snapshot of all Persona-side route candidates on this node (#12604):
// connected runtimes (resident/runtimeowner), connected Codex app-server instances (codex_remote.go),
// and terminal hosts (ownership.go).
type sessionRouteIndex struct {
	bySession             map[string][]proto.SessionRoute
	runtimeThread         map[string]string
	runtimeByThread       map[string][]proto.SessionRoute
	runtimeLiveByThread   map[string]bool
	appServerByHomeThread map[codexHomeThread][]proto.SessionRoute
	appServerByThread     map[string][]proto.SessionRoute
	sessionHomeThread     map[string]codexHomeThread
	homeThreadSession     map[codexHomeThread]string
	terminalByThread      map[string][]proto.SessionRoute
}

func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

func TerminalAgentRoute(a host.Agent) proto.SessionRoute {
	return proto.SessionRoute{
		Kind:       proto.SessionRouteTerminal,
		ID:         sessionexec.TerminalRouteID(a.PaneID),
		Live:       a.AgentStatus != proto.StatusOffline,
		LastActive: utcOrZero(a.LastTextAt),
	}
}

func remoteThreadLastActive(t codexdaemon.Thread) time.Time {
	if !t.LastDelta().IsZero() {
		return t.LastDelta().UTC()
	}
	return utcOrZero(t.Created())
}

// CollectSessionRoutes snapshots all Persona-side route candidates without holding more than one lock at a time.
func (n Routes) CollectSessionRoutes(agents map[string]host.Agent) *sessionRouteIndex {
	idx := &sessionRouteIndex{}

	// 1. Codex public ID ↔ (home, thread) map and connected ready app-server instances (codex_remote.go).
	if n.codexPool != nil {
		sources, remotes := n.codexPool.RouteSources()
		if len(sources) > 0 {
			idx.sessionHomeThread = make(map[string]codexHomeThread, len(sources))
			idx.homeThreadSession = make(map[codexHomeThread]string, len(sources))
			for id, src := range sources {
				ht := codexHomeThread{home: src.Home(), thread: src.Thread()}
				idx.sessionHomeThread[id] = ht
				if prev, ok := idx.homeThreadSession[ht]; !ok || id < prev {
					idx.homeThreadSession[ht] = id
				}
			}
		}
		for _, c := range remotes {
			threads := c.LoadedThreads()
			id := c.Spec().ID
			if id == "" {
				id = c.Spec().Endpoint
			}
			home := c.Spec().Home
			for threadID, t := range threads {
				if t.Provisional() {
					continue
				}
				r := proto.SessionRoute{
					Kind:       proto.SessionRouteAppServer,
					ID:         proto.SessionRouteID(id),
					Live:       t.Status() != proto.StatusOffline,
					Loaded:     true,
					Joined:     t.Joined(),
					LastActive: remoteThreadLastActive(t),
				}
				ht := codexHomeThread{home: home, thread: threadID}
				if idx.appServerByHomeThread == nil {
					idx.appServerByHomeThread = map[codexHomeThread][]proto.SessionRoute{}
					idx.appServerByThread = map[string][]proto.SessionRoute{}
				}
				idx.appServerByHomeThread[ht] = append(idx.appServerByHomeThread[ht], r)
				idx.appServerByThread[threadID] = append(idx.appServerByThread[threadID], r)
			}

		}
	}

	// 2. Connected runtimes and any Codex threads their rows name (resident/runtimeowner). Every
	// session list collects these, so a row that only its runtime can reach is not indexed (#18617): with one
	// connection, no Codex thread on it and no app-server thread, a row's session is reached by that connection and by
	// the terminal routes below at most, and RoutesFor returns nil for a single route whether it is indexed or not.
	contested := n.owners.ContestedPanes()
	if n.runtimes != nil {
		otherRoutes := len(agents) != 0 || len(contested) != 0 || len(idx.appServerByThread) != 0
		connCount, rows := n.runtimes.ReachedSnapshot(otherRoutes)
		for _, row := range rows {
			alone := connCount == 1 && !row.HasThreads() && len(idx.appServerByThread) == 0
			if alone && !terminalRoutes(agents, contested, row.SessionID()) {
				continue
			}
			r := proto.SessionRoute{
				Kind:       proto.SessionRouteRuntime,
				ID:         runtimeowner.RouteID(row.Runtime(), row.SessionID()),
				Live:       row.Live(),
				LastActive: utcOrZero(row.UpdatedAt()),
			}
			idx.addSession(row.SessionID(), r)
			if thread := row.Thread(); thread != "" {
				if idx.runtimeThread == nil {
					idx.runtimeThread = map[string]string{}
					idx.runtimeByThread = map[string][]proto.SessionRoute{}
					idx.runtimeLiveByThread = map[string]bool{}
				}
				idx.runtimeThread[row.SessionID()] = thread
				idx.runtimeByThread[thread] = append(idx.runtimeByThread[thread], r)
				if r.Live {
					idx.runtimeLiveByThread[thread] = true
				}
			}
		}
	}

	// 3. Terminal hosts: contested cross-host panes (ownership.go) plus each live terminal agent pane.
	for id, cands := range contested {
		for _, a := range cands {
			if a.PaneID == "" || a.AgentStatus == proto.StatusOffline {
				continue
			}
			r := TerminalAgentRoute(a)
			idx.addSession(id, r)
			if ht, ok := idx.sessionHomeThread[id]; ok && ht.thread != "" {
				if idx.terminalByThread == nil {
					idx.terminalByThread = map[string][]proto.SessionRoute{}
				}
				idx.terminalByThread[ht.thread] = append(idx.terminalByThread[ht.thread], r)
			}
		}
	}
	for id, a := range agents {
		if a.PaneID == "" || a.AgentStatus == proto.StatusOffline {
			continue
		}
		r := TerminalAgentRoute(a)
		idx.addSession(id, r)
		if ht, ok := idx.sessionHomeThread[id]; ok && ht.thread != "" {
			if idx.terminalByThread == nil {
				idx.terminalByThread = map[string][]proto.SessionRoute{}
			}
			idx.terminalByThread[ht.thread] = append(idx.terminalByThread[ht.thread], r)
		}
	}

	return idx
}

// terminalRoutes: a live terminal pane (a contested candidate or an agent) is a route to session id, as step 3 of
// CollectSessionRoutes indexes them.
func terminalRoutes(agents map[string]host.Agent, contested map[string][]host.Agent, id string) bool {
	live := func(a host.Agent) bool { return a.PaneID != "" && a.AgentStatus != proto.StatusOffline }
	if a, ok := agents[id]; ok && live(a) {
		return true
	}
	return slices.ContainsFunc(contested[id], live)
}

// addSession indexes r as a route to session id.
func (idx *sessionRouteIndex) addSession(id string, r proto.SessionRoute) {
	if idx.bySession == nil {
		idx.bySession = map[string][]proto.SessionRoute{}
	}
	idx.bySession[id] = append(idx.bySession[id], r)
}

func mergeSessionRoutes(in []proto.SessionRoute) []proto.SessionRoute {
	if len(in) <= 1 {
		return in
	}
	type routeKey struct {
		kind proto.SessionRouteKind
		id   proto.SessionRouteID
	}
	pos := make(map[routeKey]int, len(in))
	out := make([]proto.SessionRoute, 0, len(in))
	for _, r := range in {
		k := routeKey{r.Kind, r.ID}
		if i, ok := pos[k]; ok {
			prev := &out[i]
			prev.Live = prev.Live || r.Live
			prev.Loaded = prev.Loaded || r.Loaded
			prev.Joined = prev.Joined || r.Joined
			if r.LastActive.After(prev.LastActive) {
				prev.LastActive = r.LastActive
			}
			continue
		}
		pos[k] = len(out)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b proto.SessionRoute) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// RoutesFor returns all deduplicated, deterministically sorted Persona-side routes for a session row,
// or nil when zero or one route exists (single-route rows carry no routes field).
func (idx *sessionRouteIndex) RoutesFor(sessionID, sourceThreadID string) []proto.SessionRoute {
	var parts [4][]proto.SessionRoute
	parts[0] = idx.bySession[sessionID]
	if thread := idx.runtimeThread[sessionID]; thread != "" {
		parts[1], parts[2], parts[3] = idx.runtimeByThread[thread], idx.appServerByThread[thread], idx.terminalByThread[thread]
	} else if ht, ok := idx.sessionHomeThread[sessionID]; ok {
		parts[1], parts[2] = idx.appServerByHomeThread[ht], idx.runtimeByThread[ht.thread]
	} else if sourceThreadID != "" {
		parts[1], parts[2] = idx.appServerByThread[sourceThreadID], idx.runtimeByThread[sourceThreadID]
	}
	// One candidate or none is a single-route row: nothing to allocate for it (#18617).
	count := 0
	for _, p := range parts {
		count += len(p)
	}
	if count <= 1 {
		return nil
	}
	raw := make([]proto.SessionRoute, 0, count)
	for _, p := range parts {
		raw = append(raw, p...)
	}

	merged := mergeSessionRoutes(raw)
	if len(merged) <= 1 {
		return nil
	}
	return merged
}

// AttachSessionRoutes stamps candidate routes on rows reachable through more than one Persona-side route.
// Single-route rows are untouched so their wire encoding stays byte-identical.
func (n Routes) AttachSessionRoutes(rows []proto.Session, agents map[string]host.Agent) {
	if len(rows) == 0 {
		return
	}
	idx := n.CollectSessionRoutes(agents)
	for i := range rows {
		if routes := idx.RoutesFor(rows[i].SessionID, rows[i].SourceThreadID); len(routes) > 1 {
			rows[i].SetRoutes(routes)
		}
	}
}

// DoctorSessionRoutesList returns all sessions on this node that currently have more than one Persona-side route,
// sorted by session ID. Runs purely in memory with no disk I/O or subprocesses.
func (n Routes) DoctorSessionRoutesList() []doctorSessionRoutes {
	v := n.panes.View()
	agents := make(map[string]host.Agent, v.AgentCount())
	for id, a := range v.Agents() {
		agents[id] = a
	}

	idx := n.CollectSessionRoutes(agents)
	seen := map[string]bool{}
	var out []doctorSessionRoutes
	consider := func(sid string) {
		if sid == "" || seen[sid] {
			return
		}
		seen[sid] = true
		if routes := idx.RoutesFor(sid, ""); len(routes) > 1 {
			out = append(out, doctorSessionRoutes{SessionID: sid, Routes: routes})
		}
	}
	for sid := range idx.bySession {
		consider(sid)
	}
	for ht := range idx.appServerByHomeThread {
		// When a live runtime session owns this Codex thread, the thread's own row is suppressed in favor of
		// that runtime session (codexSessionsIn), which was already considered via bySession above.
		if idx.runtimeLiveByThread[ht.thread] {
			continue
		}
		sid := idx.homeThreadSession[ht]
		if sid == "" && ht.home != "" && ht.thread != "" {
			sid = n.codexPool.PublicID(ht.home, ht.thread)
			if sid != "" {
				if idx.sessionHomeThread == nil {
					idx.sessionHomeThread = map[string]codexHomeThread{}
				}
				if _, exists := idx.sessionHomeThread[sid]; !exists {
					idx.sessionHomeThread[sid] = ht
				}
			}
		}
		consider(sid)
	}
	slices.SortFunc(out, func(a, b doctorSessionRoutes) int {
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	return out
}

func (n Routes) SessionRoutesCheckIn(_ context.Context, lang i18n.Lang) (doctor.Check, bool) {
	return formatSessionRoutesCheck(n.DoctorSessionRoutesList(), lang)
}

// SessionRoutesFromNode asks the resident node over node.sock for its multi-route sessions (`personad node doctor`).
// If no node is listening or the node predates session_routes_v1, returns an error so the check is omitted cleanly.
func SessionRoutesFromNode(sock string) func(context.Context) ([]doctorSessionRoutes, error) {
	return func(ctx context.Context) ([]doctorSessionRoutes, error) {
		if sock == "" {
			return nil, os.ErrNotExist
		}
		if _, err := os.Stat(sock); err != nil {
			return nil, err
		}
		dctx, cancel := context.WithTimeout(ctx, doctor.DoctorDialTimeout)
		defer cancel()
		line, err := nodeclient.DialAt(dctx, sock, nodeclient.Request{Kind: "session_routes"})
		if err != nil {
			return nil, err
		}
		var resp struct {
			Sessions []doctorSessionRoutes `json:"sessions"`
			Error    string                `json:"error"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return nil, err
		}
		if resp.Error != "" {
			return nil, fmt.Errorf("node session_routes: %s", resp.Error)
		}
		return resp.Sessions, nil
	}
}

func SessionRoutesCheckFromNode(sock string) func(context.Context, i18n.Lang) (doctor.Check, bool) {
	ask := SessionRoutesFromNode(sock)
	return func(ctx context.Context, lang i18n.Lang) (doctor.Check, bool) {
		sessions, err := ask(ctx)
		if err != nil {
			return doctor.Check{}, false
		}
		return formatSessionRoutesCheck(sessions, lang)
	}
}

func formatSessionRouteSummary(r proto.SessionRoute) string {
	var flags []string
	if r.Live {
		flags = append(flags, "live")
	} else {
		flags = append(flags, "offline")
	}
	if r.Loaded {
		flags = append(flags, "loaded")
	}
	if r.Joined {
		flags = append(flags, "joined")
	}
	return fmt.Sprintf("%s:%s (%s)", r.Kind, r.ID, strings.Join(flags, ", "))
}

func formatDoctorSessionRouteItem(entry doctorSessionRoutes) string {
	parts := make([]string, len(entry.Routes))
	for i, r := range entry.Routes {
		parts[i] = formatSessionRouteSummary(r)
	}
	return fmt.Sprintf("%s: %s", entry.SessionID, strings.Join(parts, ", "))
}

// formatSessionRoutesCheck reports sessions reachable through more than one Persona-side route (#12604).
// Omitted when every session has at most one route (Principle 2: progressive disclosure).
func formatSessionRoutesCheck(sessions []doctorSessionRoutes, lang i18n.Lang) (doctor.Check, bool) {
	if len(sessions) == 0 {
		return doctor.Check{}, false
	}
	items := make([]string, len(sessions))
	for i, entry := range sessions {
		items[i] = formatDoctorSessionRouteItem(entry)
	}
	return doctor.Check{
		Name:   sessionRoutesCheck,
		Status: doctor.DoctorOK,
		Detail: i18n.T(lang, "node-doctor.session_routes_found", i18n.Args{
			"count": len(sessions),
			"first": doctor.Shorten(items[0], 120),
		}),
		Items: items,
	}, true
}
