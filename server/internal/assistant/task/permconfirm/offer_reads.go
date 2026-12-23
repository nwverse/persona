package permconfirm

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Working out the execution offer of one open decision looks up four stored records: whether its Agent's conversation
// was deleted, that Agent's custody, the task's latest dispatch and the started plans that name it. A list words every
// open decision, so ReadOffers reads them for all of its decisions first, one statement for each kind, into the ctx's
// round of reads (roundread). DeletedConversation, StoredLaunch, LatestDispatch and StartedPlans answer from that round,
// and read the store themselves for a record it does not hold and in any ctx without a round (a dispatch, an answer).

// dispatchReadTimeout bounds a read of the latest dispatches: without them an offer only loses the candidate it keeps.
const dispatchReadTimeout = 500 * time.Millisecond

// OfferRound is ctx for a read that shows decisions and changes nothing: their offers share what they read, the
// settings (models.WithPreviewReads) and the records of ReadOffers. A ctx that has a round already keeps it, so checking
// a kept list and building it again in one request read each once.
func OfferRound(ctx context.Context) context.Context {
	return models.WithPreviewReads(roundread.With(ctx))
}

// OfferOf is what the offer of one decision is about: its to-do, and the Agent that would go on with it.
type OfferOf struct {
	Todo, Session string
	Machine       string   // the Agent's computer by its current id, as custody records name it
	Aliases       []string // every id that computer has had, as deletion records name it
}

// offerStore reads each kind of record for several offers at once.
type offerStore interface {
	ConversationDeletions(ctx context.Context, machine string, sessions []string) (map[string]json.RawMessage, error)
	Custodies(ctx context.Context, machines, sessions []string) ([]db.CustodyRow, error)
	LatestModelRoutings(ctx context.Context, todoIDs []string) (map[string]db.ModelRoutingRow, error)
	StartedTaskPlansForTodos(ctx context.Context, todoIDs []string) (map[string][]db.TaskPlanRow, error)
}

// WantsOffer says the options of an open decision carry an execution offer, which is worked out anew for each read.
func WantsOffer(options []assistantwire.TodoDecisionOption) bool {
	return slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool { return o.ExecutionPermission != nil })
}

// deletion is one conversation's deletion record; found is false when it has none.
type deletion struct {
	raw   json.RawMessage
	found bool
}

func deletionRead(machine, session string) string {
	return "offer-deletion:" + machine + "\x00" + session
}
func custodyRead(machine, session string) string {
	return "offer-custody:" + machine + "\x00" + session
}
func dispatchRead(todo string) string { return "offer-dispatch:" + todo }
func plansRead(todo string) string    { return "offer-plans:" + todo }

// ReadOffers reads what the offers of these decisions look up into ctx's round, leaving out what it already holds. A
// read that fails puts nothing there: each offer then reads, and answers a failure, as it does alone.
func ReadOffers(ctx context.Context, store any, offers []OfferOf) {
	st, ok := store.(offerStore)
	if !ok || len(offers) == 0 {
		return
	}
	var machines, sessions, dispatches, plans []string
	deletions := map[string][]string{}
	for _, o := range offers {
		for _, alias := range o.Aliases {
			if !roundread.Has(ctx, deletionRead(alias, o.Session)) {
				deletions[alias] = append(deletions[alias], o.Session)
			}
		}
		if !roundread.Has(ctx, custodyRead(o.Machine, o.Session)) {
			machines, sessions = append(machines, o.Machine), append(sessions, o.Session)
		}
		if !roundread.Has(ctx, dispatchRead(o.Todo)) {
			dispatches = append(dispatches, o.Todo)
		}
		if !roundread.Has(ctx, plansRead(o.Todo)) {
			plans = append(plans, o.Todo)
		}
	}
	for machine, ids := range deletions {
		if rows, err := st.ConversationDeletions(ctx, machine, ids); err == nil {
			for _, id := range ids {
				raw, found := rows[id]
				roundread.Keep(ctx, deletionRead(machine, id), deletion{raw, found})
			}
		}
	}
	if len(sessions) > 0 {
		if rows, err := st.Custodies(ctx, machines, sessions); err == nil {
			for i := range rows {
				roundread.Keep(ctx, custodyRead(rows[i].ChildMachine, rows[i].ChildSession), &rows[i])
			}
			for i := range sessions { // the ones that have none
				roundread.Keep[*db.CustodyRow](ctx, custodyRead(machines[i], sessions[i]), nil)
			}
		}
	}
	if len(dispatches) > 0 {
		short, cancel := context.WithTimeout(ctx, dispatchReadTimeout)
		defer cancel()
		if rows, err := st.LatestModelRoutings(short, dispatches); err == nil {
			for _, id := range dispatches {
				var row *db.ModelRoutingRow
				if r, found := rows[id]; found {
					row = &r
				}
				roundread.Keep(ctx, dispatchRead(id), row)
			}
		}
	}
	if len(plans) > 0 {
		if rows, err := st.StartedTaskPlansForTodos(ctx, plans); err == nil {
			for _, id := range plans {
				roundread.Keep(ctx, plansRead(id), rows[id])
			}
		}
	}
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
		d, err := roundread.Do(ctx, deletionRead(alias, session), func() (deletion, error) {
			raw, found, err := st.ConversationDeletion(ctx, alias, session)
			return deletion{raw, found}, err
		})
		if err != nil {
			return row, false, err
		}
		if d.found {
			err := json.Unmarshal(d.raw, &row)
			return row, err == nil, err
		}
	}
	return row, false, nil
}

// StoredLaunch is what the custody record of an Agent's session says it was started with; false when it says nothing.
func StoredLaunch(ctx context.Context, st interface {
	Custody(ctx context.Context, machine, session string) (*db.CustodyRow, error)
}, machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	row, err := roundread.Do(ctx, custodyRead(machine, session), func() (*db.CustodyRow, error) { return st.Custody(ctx, machine, session) })
	var out assistantwire.ResolvedLaunchWire
	if err != nil || row == nil || len(row.ResolvedLaunch) == 0 || json.Unmarshal(row.ResolvedLaunch, &out) != nil || out.Runtime == "" {
		return assistantwire.ResolvedLaunchWire{}, false
	}
	if out.Todo == "" {
		out.Todo = row.TodoID
	}
	return out, true
}

// LatestDispatch is what the latest dispatch of a to-do ran on; nil when there was none.
func LatestDispatch(ctx context.Context, st models.ModelRoutingLatest, todo string) (*models.TaskDispatch, error) {
	row, err := roundread.Do(ctx, dispatchRead(todo), func() (*db.ModelRoutingRow, error) {
		short, cancel := context.WithTimeout(ctx, dispatchReadTimeout)
		defer cancel()
		return st.LatestModelRouting(short, todo)
	})
	if err != nil || row == nil {
		return nil, err
	}
	var detail models.ModelRoutingDetail
	_ = json.Unmarshal(row.Detail, &detail)
	return &models.TaskDispatch{Tier: row.Tier, Candidate: row.Candidate, Of: row.Of, Launcher: row.Launcher, Model: row.Model, Reason: row.Reason, Args: detail.Args}, nil
}

// StartedPlans are the started plans with a task for a to-do.
func StartedPlans(ctx context.Context, st interface {
	StartedTaskPlansForTodo(ctx context.Context, todoID string) ([]db.TaskPlanRow, error)
}, todo string) ([]db.TaskPlanRow, error) {
	return roundread.Do(ctx, plansRead(todo), func() ([]db.TaskPlanRow, error) { return st.StartedTaskPlansForTodo(ctx, todo) })
}
