package devices

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
)

// taskEventKinds are the durable event kinds the outcome rates read. They are
// the same vocabulary the availability and handoff packages use; this package
// only reads them, it does not emit.
var taskEventKinds = []string{
	"task_reviewed", "rework_escalated", "todo_reopened",
	"handoff_taken", "handoff_dropped",
}

// loadAttributionInputs reads the usage universe and the todo↔session binding
// intervals from the existing stores. It returns the deduplicated records,
// the binding intervals, the raw attribution results, the reconciliation and
// the cross-source deduplication stats.
func (d *Devices) loadAttribution(ctx context.Context, q usageTaskQuery, from, to time.Time) (
	[]usageattrib.Record, []usageattrib.Binding, []usageattrib.Result, usageattrib.Reconciliation, usageattrib.DedupStats, error) {

	st := d.opts.Store.(usageTaskStore)
	rows, err := st.UsageBucketsRange(ctx, from, to, q.Machines, q.Models, q.Agents, nil)
	if err != nil {
		return nil, nil, nil, usageattrib.Reconciliation{}, usageattrib.DedupStats{}, err
	}
	dirMap, err := d.dirMap(ctx)
	if err != nil {
		return nil, nil, nil, usageattrib.Reconciliation{}, usageattrib.DedupStats{}, err
	}
	records := make([]usageattrib.Record, 0, len(rows))
	for _, r := range rows {
		if q.ProjectKey != "" {
			key, _, _ := dirMap.projectOf(r.MachineID, r.Dir)
			if key != q.ProjectKey {
				continue
			}
		}
		records = append(records, bucketToRecord(r))
	}
	records, dedup := usageattrib.Deduplicate(records)

	agents, err := st.ListAllTodoAgents(ctx)
	if err != nil {
		return nil, nil, nil, usageattrib.Reconciliation{}, dedup, err
	}
	bindings := bindingsFromAgents(agents, from, to)

	results := usageattrib.Attribute(records, bindings)
	recon := usageattrib.Reconcile(results)
	return records, bindings, results, recon, dedup, nil
}

// bucketToRecord maps one machine_usage row to an attribution record. The
// stored rows are aggregated buckets (no session/request identity), so the
// association is machine-time unless the row carries one (it never does today).
// The model is the Agent-reported id, the same key the usage page shows.
func bucketToRecord(r db.UsageBucketRow) usageattrib.Record {
	rec := usageattrib.Record{
		Source:      "usage_bucket",
		DedupKey:    "", // aggregated rows are already unique at their PK; never collapse across steps
		MachineID:   r.MachineID,
		Start:       r.Ts,
		Model:       r.Model,
		Agent:       r.Agent,
		Dir:         r.Dir,
		Association: usageattrib.AssocMachineTime,
		Tokens: usageattrib.Tokens{
			In: r.Input, CacheWrite: r.CacheWrite, CacheRead: r.CacheRead, Out: r.Output, Requests: r.Requests,
		},
	}
	// The bucket's model is the Agent-reported model the usage was recorded
	// against. It is evidence-level "usage_event" (not a response header), and
	// the requested target/effort stay unknown until the dispatch slice writes
	// same-request routing evidence.
	if r.Model != "" {
		rec.ServedModel = r.Model
		rec.Evidence = usageattrib.EvidenceUsageEvent
	}
	return rec
}

// bindingsFromAgents turns todo_agents rows into half-open binding intervals,
// clipping them to the query window. A row with no release/dismiss time is
// open-ended. Same (todo, machine, session) rows are ordered by linked_at and
// numbered as attempts in link order.
func bindingsFromAgents(rows []db.TodoAgentRow, from, to time.Time) []usageattrib.Binding {
	type key struct{ todo, machine, session string }
	ordinal := map[key]int{}
	// Order links deterministically before numbering.
	sorted := make([]db.TodoAgentRow, len(rows))
	copy(sorted, rows)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].LinkedAt.Equal(sorted[j].LinkedAt) {
			return sorted[i].TodoID < sorted[j].TodoID
		}
		return sorted[i].LinkedAt.Before(sorted[j].LinkedAt)
	})
	out := make([]usageattrib.Binding, 0, len(sorted))
	for _, a := range sorted {
		k := key{a.TodoID, a.MachineID, a.SessionID}
		ordinal[k]++
		start := a.LinkedAt
		end := time.Time{}
		if a.ReleasedAt != nil {
			end = *a.ReleasedAt
		}
		if a.DismissedAt != nil && (end.IsZero() || a.DismissedAt.Before(end)) {
			end = *a.DismissedAt
		}
		// Clip to the window: a binding entirely outside is dropped.
		if !end.IsZero() && !end.After(from) {
			continue
		}
		if start.After(to) {
			continue
		}
		cs := start
		if cs.Before(from) {
			cs = from
		}
		ce := end
		if ce.IsZero() || ce.After(to) {
			ce = to
		}
		out = append(out, usageattrib.Binding{
			TodoID: a.TodoID, AttemptOrdinal: ordinal[k], MachineID: a.MachineID, SessionID: a.SessionID,
			Start: cs, End: ce,
		})
	}
	return out
}

// tokToWire converts the core token counters to the wire shape (same JSON names).
func tokToWire(t usageattrib.Tokens) devicewire.UsageTokens {
	return devicewire.UsageTokens{
		Input: t.In, CacheWrite: t.CacheWrite, CacheRead: t.CacheRead, Output: t.Out, Requests: t.Requests,
	}
}

// latestRecordTime returns the newest bucket start in the universe; zero when
// there are no records. The answer's cutoff is this observed fact time, not
// the wall clock, so repeated reads over an unchanged window compare equal.
func latestRecordTime(records []usageattrib.Record) time.Time {
	var latest time.Time
	for _, r := range records {
		if r.Start.After(latest) {
			latest = r.Start
		}
	}
	return latest
}
