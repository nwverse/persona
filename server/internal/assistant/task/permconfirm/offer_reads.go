package permconfirm

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Working out the execution offer of one open decision looks up the launch settings and some stored records: whether
// its Agent's conversation was deleted, that Agent's custody, the to-do's latest dispatch, the started plans that name
// it and its own plan. A list words every open decision, so ReadOffers reads all of that first, for all of them, one
// statement for each kind.
//
// Only the ctx ReadOffers answers holds what it read, and only the wording of the decisions gets that ctx. What a list
// read sets off besides (a stage of a pipeline whose time is up) starts Agents, and reads the store itself.

// Offers are the open decisions a list words, as far as they look something up. The zero value has none.
type Offers struct {
	plans  []string
	agents []offerAgent
}

// offerAgent is the Agent that would go on with a to-do. machine is its computer's current id, as custody records name
// it; aliases are every id that computer has had, as deletion records name it.
type offerAgent struct {
	todo, session, machine string
	aliases                []string
}

// AddPlan adds a decision about a to-do from a plan, "" for none: the plan may say where a rule for it would hold.
func (o *Offers) AddPlan(plan string) {
	if plan != "" && !slices.Contains(o.plans, plan) {
		o.plans = append(o.plans, plan)
	}
}

// AddAgent adds a decision that offers execution, with the Agent that would go on (Predecessor); no session is none.
func (o *Offers) AddAgent(todo, session, machine string, aliases []string) {
	if session != "" {
		o.agents = append(o.agents, offerAgent{todo, session, machine, aliases})
	}
}

// offerStore reads each kind of record for several offers at once.
type offerStore interface {
	ConversationDeletions(ctx context.Context, machine string, sessions []string) (map[string]json.RawMessage, error)
	Custodies(ctx context.Context, machines, sessions []string) ([]db.CustodyRow, error)
	LatestModelRoutings(ctx context.Context, todoIDs []string) (map[string]db.ModelRoutingRow, error)
	StartedTaskPlansForTodos(ctx context.Context, todoIDs []string) (map[string][]db.TaskPlanRow, error)
	TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error)
}

type agentKey struct{ machine, session string }

// offerReads is what was read for the offers of one request. A nil row is a record that is known not to be there; a key
// that is missing was not read, or its read failed.
type offerReads struct {
	settings   *models.PreviewReads
	mu         sync.Mutex
	deletions  map[agentKey]json.RawMessage
	custodies  map[agentKey]*db.CustodyRow
	dispatches map[string]*db.ModelRoutingRow
	started    map[string][]db.TaskPlanRow
	plans      map[string]*db.TaskPlanRow
}

func newOfferReads() *offerReads {
	return &offerReads{settings: models.NewPreviewReads(), deletions: map[agentKey]json.RawMessage{}, custodies: map[agentKey]*db.CustodyRow{},
		dispatches: map[string]*db.ModelRoutingRow{}, started: map[string][]db.TaskPlanRow{}, plans: map[string]*db.TaskPlanRow{}}
}

type (
	sharedOffersKey struct{} // a request's reads, which only ReadOffers looks at
	offerReadsKey   struct{} // the reads the lookups below answer from
)

// ShareOffers is ctx for one request that may word its decisions twice, to check the answer it kept and to build a new
// one: ReadOffers then reads each thing once. Nothing else in ctx reads from it.
func ShareOffers(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedOffersKey{}, newOfferReads())
}

// ReadOffers reads what these decisions look up and answers ctx for wording them. A read that fails is left out: each
// offer then makes it, and answers its failure, on its own.
func ReadOffers(ctx context.Context, store any, offers Offers) context.Context {
	r, ok := ctx.Value(sharedOffersKey{}).(*offerReads)
	if !ok {
		r = newOfferReads()
	}
	if st, ok := store.(offerStore); ok {
		r.mu.Lock()
		r.readLocked(ctx, st, offers)
		r.mu.Unlock()
	}
	return context.WithValue(r.settings.In(ctx), offerReadsKey{}, r)
}

func (r *offerReads) readLocked(ctx context.Context, st offerStore, offers Offers) {
	sessions, custodies := map[string][]string{}, agentsMissing{}
	var dispatches, started, plans []string
	for _, plan := range offers.plans {
		if _, read := r.plans[plan]; !read {
			plans = append(plans, plan)
		}
	}
	for _, a := range offers.agents {
		for _, alias := range a.aliases {
			if _, read := r.deletions[agentKey{alias, a.session}]; !read {
				sessions[alias] = append(sessions[alias], a.session)
			}
		}
		if _, read := r.custodies[agentKey{a.machine, a.session}]; !read {
			custodies.add(a.machine, a.session)
		}
		if _, read := r.dispatches[a.todo]; !read {
			dispatches = append(dispatches, a.todo)
		}
		if _, read := r.started[a.todo]; !read {
			started = append(started, a.todo)
		}
	}
	for machine, ids := range sessions {
		if rows, err := st.ConversationDeletions(ctx, machine, ids); err == nil {
			for _, id := range ids {
				r.deletions[agentKey{machine, id}] = rows[id]
			}
		}
	}
	if len(custodies.sessions) > 0 {
		if rows, err := st.Custodies(ctx, custodies.machines, custodies.sessions); err == nil {
			for i, session := range custodies.sessions {
				r.custodies[agentKey{custodies.machines[i], session}] = nil
			}
			for i := range rows {
				r.custodies[agentKey{rows[i].ChildMachine, rows[i].ChildSession}] = &rows[i]
			}
		}
	}
	if len(dispatches) > 0 {
		short, cancel := context.WithTimeout(ctx, dispatchReadTimeout)
		if rows, err := st.LatestModelRoutings(short, dispatches); err == nil {
			for _, id := range dispatches {
				r.dispatches[id] = nil
				if row, found := rows[id]; found {
					r.dispatches[id] = &row
				}
			}
		}
		cancel()
	}
	if len(started) > 0 {
		if rows, err := st.StartedTaskPlansForTodos(ctx, started); err == nil {
			for _, id := range started {
				r.started[id] = rows[id]
			}
		}
	}
	if len(plans) > 0 {
		if rows, err := st.TaskPlansByID(ctx, plans); err == nil {
			for _, id := range plans {
				r.plans[id] = nil
			}
			for i := range rows {
				r.plans[rows[i].ID] = &rows[i]
			}
		}
	}
}

// agentsMissing are Agents' sessions and their computers, in the two lists a statement takes.
type agentsMissing struct{ machines, sessions []string }

func (a *agentsMissing) add(machine, session string) {
	a.machines, a.sessions = append(a.machines, machine), append(a.sessions, session)
}

// offerRead is what ReadOffers read under key, for the ctx it answered; false in every other ctx.
func offerRead[K comparable, V any](ctx context.Context, of func(*offerReads) map[K]V, key K) (row V, read bool) {
	if r, ok := ctx.Value(offerReadsKey{}).(*offerReads); ok {
		r.mu.Lock()
		defer r.mu.Unlock()
		row, read = of(r)[key]
	}
	return row, read
}

// WantsOffer says the options of an open decision carry an execution offer, which is worked out anew for each read.
func WantsOffer(options []assistantwire.TodoDecisionOption) bool {
	return slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool { return o.ExecutionPermission != nil })
}

// Predecessor is the Agent of agents that goes on with their to-do: the one linked last of those at work, else of all.
// state says whether an Agent is at work and when it was linked.
func Predecessor[A any](agents []A, state func(A) (active bool, linked time.Time)) (picked A, found bool) {
	var working bool
	var since time.Time
	for _, a := range agents {
		active, linked := state(a)
		if !found || active && !working || active == working && linked.After(since) {
			picked, found, working, since = a, true, active, linked
		}
	}
	return picked, found
}

// DeletedConversation is the deletion record of a conversation of the computer with these ids, read as a T; false when
// it was not deleted.
func DeletedConversation[T any](ctx context.Context, st interface {
	ConversationDeletion(ctx context.Context, machine, session string) (json.RawMessage, bool, error)
}, aliases []string, session string) (row T, found bool, err error) {
	for _, alias := range aliases {
		raw, read := offerRead(ctx, func(r *offerReads) map[agentKey]json.RawMessage { return r.deletions }, agentKey{alias, session})
		deleted := raw != nil
		if !read {
			if raw, deleted, err = st.ConversationDeletion(ctx, alias, session); err != nil {
				return row, false, err
			}
		}
		if deleted {
			err = json.Unmarshal(raw, &row)
			return row, err == nil, err
		}
	}
	return row, false, nil
}

// StoredLaunch is what the custody record of an Agent's session says it was started with; false when it says nothing.
func StoredLaunch(ctx context.Context, st interface {
	Custody(ctx context.Context, machine, session string) (*db.CustodyRow, error)
}, machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	row, read := offerRead(ctx, func(r *offerReads) map[agentKey]*db.CustodyRow { return r.custodies }, agentKey{machine, session})
	var err error
	if !read {
		row, err = st.Custody(ctx, machine, session)
	}
	var out assistantwire.ResolvedLaunchWire
	if err != nil || row == nil || len(row.ResolvedLaunch) == 0 || json.Unmarshal(row.ResolvedLaunch, &out) != nil || out.Runtime == "" {
		return assistantwire.ResolvedLaunchWire{}, false
	}
	if out.Todo == "" {
		out.Todo = row.TodoID
	}
	return out, true
}

// dispatchReadTimeout bounds a read of the latest dispatches: without them an offer only loses the candidate it keeps.
const dispatchReadTimeout = 500 * time.Millisecond

// LatestDispatch is what the latest dispatch of a to-do ran on; nil when there was none.
func LatestDispatch(ctx context.Context, st models.ModelRoutingLatest, todo string) (*models.TaskDispatch, error) {
	row, read := offerRead(ctx, func(r *offerReads) map[string]*db.ModelRoutingRow { return r.dispatches }, todo)
	if !read {
		short, cancel := context.WithTimeout(ctx, dispatchReadTimeout)
		defer cancel()
		var err error
		if row, err = st.LatestModelRouting(short, todo); err != nil {
			return nil, err
		}
	}
	if row == nil {
		return nil, nil
	}
	var detail models.ModelRoutingDetail
	_ = json.Unmarshal(row.Detail, &detail)
	return &models.TaskDispatch{Tier: row.Tier, Candidate: row.Candidate, Of: row.Of, Launcher: row.Launcher, Model: row.Model, Reason: row.Reason, Args: detail.Args}, nil
}

// StartedPlans are the started plans with a task for a to-do.
func StartedPlans(ctx context.Context, st interface {
	StartedTaskPlansForTodo(ctx context.Context, todoID string) ([]db.TaskPlanRow, error)
}, todo string) ([]db.TaskPlanRow, error) {
	if rows, read := offerRead(ctx, func(r *offerReads) map[string][]db.TaskPlanRow { return r.started }, todo); read {
		return rows, nil
	}
	return st.StartedTaskPlansForTodo(ctx, todo)
}

// StoredPlan is the plan with this id; db.ErrTaskPlanNotFound when there is none.
func StoredPlan(ctx context.Context, st interface {
	TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error)
}, id string) (*db.TaskPlanRow, error) {
	row, read := offerRead(ctx, func(r *offerReads) map[string]*db.TaskPlanRow { return r.plans }, id)
	if !read {
		return st.TaskPlan(ctx, id)
	}
	if row == nil {
		return nil, db.ErrTaskPlanNotFound
	}
	return row, nil
}
