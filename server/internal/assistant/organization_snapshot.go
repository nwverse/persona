package assistant

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	organizationSnapshotRoute = assistantwire.OrganizationSnapshotPath
	orgAvailable              = "available"
	orgUnknown                = "unknown"
	orgOffline                = "offline"
	orgStale                  = "stale"
	orgNotApplicable          = "not_applicable"
)

type orgAvailability = assistantwire.OrgAvailability
type orgField[T any] = assistantwire.OrgField[T]
type orgLink = assistantwire.OrgLink
type orgReviewSummary = assistantwire.OrgReviewSummary
type orgConcurrency = assistantwire.OrgConcurrency
type orgNode = assistantwire.OrgNode
type orgOpenTodo = assistantwire.OrgOpenTodo
type orgMachine = assistantwire.OrgMachine
type orgModelObservation = assistantwire.OrgModelObservation
type orgModelDay = assistantwire.OrgModelDay
type orgP0Item = assistantwire.OrgP0Item
type orgP0Snapshot = assistantwire.OrgP0Snapshot
type orgSnapshot = assistantwire.OrgSnapshot

func orgObserved(status, reason, source string, at *time.Time) orgAvailability {
	return orgAvailability{Status: status, Reason: reason, Source: source, ObservedAt: at}
}

func orgValue[T any](value T, source string, at *time.Time) orgField[T] {
	return orgField[T]{Value: &value, Status: orgAvailable, Source: source, ObservedAt: at}
}

func orgNoValue[T any](status, reason, source string) orgField[T] {
	return orgField[T]{Status: status, Reason: reason, Source: source}
}

func orgTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	at = at.UTC()
	return &at
}

func orgString(value string) *string { return &value }

type orgSubagent struct {
	parent [2]string
	info   proto.Subagent
}

type orgWork struct {
	key           [2]string
	node          *orgNode
	scope         string
	scopeStatus   orgAvailability
	scopeConflict bool
	candidates    map[[2]string]map[string]bool
	todoIDs       []string
	session       *proto.Session
	subagent      *proto.Subagent
}

type organizationBuild struct {
	s               *Service
	ctx             context.Context
	now             time.Time
	cfg             Settings
	tb              *treeBuild
	names           map[string]string
	titles          map[string]shownTitle
	briefs          briefLinks
	sessions        map[[2]string]proto.Session
	subagents       map[[2]string]orgSubagent
	subagentParents map[[2]string]map[[2]string]bool
	lists           map[string][]proto.Session
	listErrors      map[string]error
	attempted       map[string]bool
	devices         map[string]Device
	deviceListErr   error
	machineFresh    map[string]orgAvailability
	machineClaims   map[string]int
	directionClaims map[string]int
	admission       AdmissionSettings
	acceptLoaded    bool
	interactions    []proto.Interaction
	interactionErr  error
	nodeOrder       []*orgNode
	nodeByID        map[string]*orgNode
	work            map[[2]string]*orgWork
	modelByNode     map[string][]orgModelObservation
	modelRead       map[string]orgAvailability
	presetByTodo    map[string]string
	supersededBy    map[string]string
	web             string
}

func (s *Service) organizationSnapshotRoutes() {
	s.handle("GET "+organizationSnapshotRoute, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-organization.full_access_required"))
			return
		}
		out, err := s.organizationSnapshot(r.Context(), time.Now())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, out)
	})
}

// organizationSnapshot assembles one read-only view. Inventory loading is the
// smaller read path, not ensureTodosLoaded: the latter runs migrations, token
// synchronization, and report scheduling, none of which belongs to this GET.
func (s *Service) organizationSnapshot(ctx context.Context, now time.Time) (orgSnapshot, error) {
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return orgSnapshot{}, errTodosUnavailable
	}
	now = now.UTC()
	tb, cfg, names := s.directionTreeParts(ctx, now)
	titles, _ := s.conversationTitles()
	b := &organizationBuild{
		s: s, ctx: ctx, now: now, cfg: cfg, tb: tb, names: names, titles: titles,
		briefs: s.briefLinksNow(), sessions: map[[2]string]proto.Session{},
		subagents: map[[2]string]orgSubagent{}, subagentParents: map[[2]string]map[[2]string]bool{},
		lists: map[string][]proto.Session{}, listErrors: map[string]error{}, attempted: map[string]bool{},
		devices: map[string]Device{}, machineFresh: map[string]orgAvailability{},
		machineClaims: map[string]int{}, directionClaims: map[string]int{},
		nodeByID: map[string]*orgNode{}, work: map[[2]string]*orgWork{},
		modelByNode: map[string][]orgModelObservation{}, modelRead: map[string]orgAvailability{},
		presetByTodo: map[string]string{}, supersededBy: map[string]string{}, web: s.webBase(ctx),
	}
	s.accept.mu.Lock()
	b.acceptLoaded = s.accept.loaded
	s.accept.mu.Unlock()
	for key, session := range tb.sessions {
		key[0] = s.canonical(key[0])
		b.sessions[key] = session
	}
	for machine, list := range tb.lists {
		canonical := s.canonical(machine)
		b.lists[canonical] = list
		b.attempted[canonical] = true
	}
	for _, todo := range tb.todos {
		for _, agent := range todo.Agents {
			if !agent.active() {
				continue
			}
			machine := s.canonical(agent.MachineID)
			if b.attempted[machine] {
				continue
			}
			b.attempted[machine] = true
			if !tb.listed[agent.MachineID] {
				b.listErrors[machine] = errors.New("session list unavailable")
			}
		}
	}
	b.indexSubagents()
	b.makeSupervisorNodes()
	b.makeWorkNodes()
	b.readMachineSources()
	b.attachWorkNodes()
	b.breakParentCycles()
	b.readModelSources()
	b.finishWorkNodes()
	b.finishSupervisorNodes()
	out := orgSnapshot{
		GeneratedAt: now,
		Day:         now.In(s.location(ctx)).Format(time.DateOnly),
		TimeZone:    s.location(ctx).String(),
		OpenTodos:   b.openTodos(),
		Machines:    b.machines(),
		ModelsToday: b.modelsToday(),
		P0Paths:     b.p0Paths(),
	}
	out.Nodes = make([]orgNode, 0, len(b.nodeOrder))
	for _, node := range b.nodeOrder {
		out.Nodes = append(out.Nodes, *node)
	}
	return out, nil
}
