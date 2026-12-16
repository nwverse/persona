package devices

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
	"github.com/nwverse/persona/server/internal/wireids"
)

// buildTaskOutcomes assembles the list answer from the shared usage universe.
// The reconciliation is computed over every deduplicated record before task
// grouping, so the same cut-off counts back to the usage-page total.
func (d *Devices) buildTaskOutcomes(ctx context.Context, q usageTaskQuery, from, to time.Time, loc *time.Location) (devicewire.UsageTaskOutcomes, error) {
	st, ok := d.opts.Store.(usageTaskStore)
	out := devicewire.UsageTaskOutcomes{
		SchemaVersion: 1,
		Window:        taskWindow(q.Days, loc, from, to),
		CutoffAt:      usageattrib.RFC3339(time.Now().UTC()),
		GeneratedAt:   usageattrib.RFC3339(time.Now().UTC()),
		Filters: devicewire.UsageTaskFilters{
			MachineID: wireids.MachineID(firstOrEmpty(q.Machines)), Model: firstOrEmpty(q.Models),
			Agent: firstOrEmpty(q.Agents), ProjectKey: q.ProjectKey,
		},
		Rates: devicewire.UsageTaskRates{WaitReliability: nil},
		Tasks: []devicewire.UsageTask{}, OpenTasks: []devicewire.UsageTask{},
	}
	if !ok {
		// Memory-only manager: the task projection needs durable bindings;
		// return an empty but well-formed answer rather than inventing data.
		out.Reconciliation = emptyReconciliation()
		return out, nil
	}

	records, bindings, results, recon, dedup, err := d.loadAttribution(ctx, q, from, to)
	if err != nil {
		return out, err
	}
	if cutoff := latestRecordTime(records); !cutoff.IsZero() {
		out.CutoffAt = usageattrib.RFC3339(cutoff)
	}
	out.Reconciliation = wireReconciliation(recon, records, dedup)

	factsBundle, err := d.loadTaskFacts(ctx, st, from, to)
	if err != nil {
		return out, err
	}

	// Aggregate attributed results per todo, including the requested/served
	// model pairs and per-field missing counts.
	aggs := map[string]*taskUsageAgg{}
	for _, res := range results {
		if res.Reason != usageattrib.ReasonAttributed {
			continue
		}
		// task_id is a task-projection filter (the list equivalent of detail):
		// usage rows carry no todo id, so the reconciliation stays the full
		// window/filter universe while only this task's aggregation is projected.
		if q.TaskID != "" && string(res.TodoID) != q.TaskID {
			continue
		}
		todoKey := string(res.TodoID)
		a := aggs[todoKey]
		if a == nil {
			a = &taskUsageAgg{models: map[modelKey]*modelAgg{}}
			aggs[todoKey] = a
		}
		r := res.Record
		a.tokens.Add(r.Tokens)
		a.requests += r.Tokens.Requests
		a.attempts++
		if r.ServedModel == "" {
			a.missing.ServedModel++
		}
		if r.ServedEffort == "" {
			a.missing.ServedEffort++
		}
		if r.RequestedModel == "" {
			a.missing.Classification++
		}
		a.missing.Cost += r.Tokens.Requests // no cost is stored for any row
		key := modelKey{
			reportedModel: r.Model, requestedModel: r.RequestedModel, requestedEffort: r.RequestedEffort,
			servedModel: r.ServedModel, servedEffort: r.ServedEffort, evidence: string(r.Evidence),
		}
		m := a.models[key]
		if m == nil {
			m = &modelAgg{key: key}
			a.models[key] = m
		}
		m.requests += r.Tokens.Requests
		m.tokens.Add(r.Tokens)
	}
	// Attempt ordinals present from bindings count distinct attempts per todo.
	attemptSet := map[string]map[int]bool{}
	for _, b := range bindings {
		if attemptSet[string(b.TodoID)] == nil {
			attemptSet[string(b.TodoID)] = map[int]bool{}
		}
		attemptSet[string(b.TodoID)][b.AttemptOrdinal] = true
	}

	// Parent/child tree from todos.part_of. Family tokens are the direct
	// attributed tokens plus every descendant's, computed once per root; the
	// per-task `tokens` stay direct-only so the reconciliation never double
	// counts a record.
	children := map[string][]string{}
	for id, t := range factsBundle.todos {
		if t.PartOf != "" {
			children[t.PartOf] = append(children[t.PartOf], id)
		}
	}
	family := map[string]usageattrib.Tokens{}
	var walkFamily func(id string) usageattrib.Tokens
	walkFamily = func(id string) usageattrib.Tokens {
		if v, ok := family[id]; ok {
			return v
		}
		var total usageattrib.Tokens
		if a := aggs[id]; a != nil {
			total = a.tokens
		}
		for _, child := range children[id] {
			total.Add(walkFamily(child))
		}
		family[id] = total
		return total
	}
	for id := range aggs {
		walkFamily(id)
	}
	// Only roots need the full family walk; fill every known todo's family too
	// for detail views that name a child.
	for id := range factsBundle.todos {
		walkFamily(id)
	}

	taskFacts := make([]usageattrib.TaskFacts, 0, len(aggs))
	taskWires := make([]devicewire.UsageTask, 0, len(aggs))
	for todoID, agg := range aggs {
		if n := len(attemptSet[todoID]); n > 0 {
			agg.attempts = n
		}
		f := buildTaskFacts(todoID, *agg, factsBundle)
		f.FamilyTokens = family[todoID]
		taskFacts = append(taskFacts, f)
		tw := d.taskWireFromFacts(f, agg, factsBundle)
		for _, child := range children[todoID] {
			tw.ChildTodoIDs = append(tw.ChildTodoIDs, wireids.TodoID(child))
		}
		sort.Slice(tw.ChildTodoIDs, func(i, j int) bool { return tw.ChildTodoIDs[i] < tw.ChildTodoIDs[j] })
		taskWires = append(taskWires, tw)
	}

	out.Rates = wireRates(usageattrib.SummarizeRates(taskFacts))
	out.Totals = wireTotals(taskWires)

	// Split delivered vs open by the task's done time; tasks with no attributed
	// record but an open binding are not invented here (they carry no usage).
	sort.Slice(taskWires, func(i, j int) bool {
		return devicewireTokensTotal(taskWires[i].Tokens) > devicewireTokensTotal(taskWires[j].Tokens)
	})
	for _, tw := range taskWires {
		if tw.Status == "open" {
			out.OpenTasks = append(out.OpenTasks, tw)
		} else {
			out.Tasks = append(out.Tasks, tw)
		}
	}
	out.Totals.Tasks = len(out.Tasks) + len(out.OpenTasks)
	out.Totals.Delivered = len(out.Tasks)
	out.Totals.Open = len(out.OpenTasks)
	return out, nil
}

func taskWindow(days int, loc *time.Location, from, to time.Time) devicewire.UsageTaskWindow {
	zone := "UTC"
	if loc != nil {
		zone = loc.String()
	}
	return devicewire.UsageTaskWindow{Days: days, Zone: zone, From: usageattrib.RFC3339(from), To: usageattrib.RFC3339(to)}
}

func firstOrEmpty(in []string) string {
	if len(in) == 0 {
		return ""
	}
	return in[0]
}

func emptyReconciliation() devicewire.UsageTaskReconciliation {
	return devicewire.UsageTaskReconciliation{
		Reconciled:          true,
		ByTokenType:         []devicewire.UsageTokenPartition{},
		UnattributedReasons: []devicewire.UsageReasonPartition{},
	}
}

func wireReconciliation(r usageattrib.Reconciliation, records []usageattrib.Record, dedup usageattrib.DedupStats) devicewire.UsageTaskReconciliation {
	out := devicewire.UsageTaskReconciliation{
		Reconciled:          r.Reconciled,
		ByTokenType:         make([]devicewire.UsageTokenPartition, 0, len(r.ByType)),
		UnattributedReasons: make([]devicewire.UsageReasonPartition, 0, len(r.Reasons)),
		DuplicatesRemoved:   dedup.Removed,
	}
	for _, p := range r.ByType {
		out.ByTokenType = append(out.ByTokenType, devicewire.UsageTokenPartition{
			TokenType: p.TokenType, SourceTotal: p.SourceTotal, Attributed: p.Attributed,
			Unattributed: p.Unattributed, Diff: p.Diff,
		})
	}
	for _, p := range r.Reasons {
		out.UnattributedReasons = append(out.UnattributedReasons, devicewire.UsageReasonPartition{
			Reason: string(p.Reason), Requests: p.Requests, Tokens: tokToWire(p.Tokens),
		})
	}
	return out
}

func wireRates(r usageattrib.OutcomeRates) devicewire.UsageTaskRates {
	return devicewire.UsageTaskRates{
		FirstPassRate:         wireRate(r.FirstPassRate),
		ReworkRate:            wireRate(r.ReworkRate),
		UpgradeResolutionRate: wireRate(r.UpgradeResolutionRate),
		RouteFulfillmentRate:  wireRate(r.RouteFulfillmentRate),
		CacheHitRate:          wireRate(r.CacheHitRate),
		DurationP50Seconds:    r.DurationP50,
		DurationP95Seconds:    r.DurationP95,
		DurationSampleCount:   r.DurationCount,
		RouteUnknownRequests:  r.RouteUnknownRequests,
		WaitReliability:       nil,
	}
}

func wireRate(r usageattrib.Rate) devicewire.UsageRate {
	return devicewire.UsageRate{Value: r.Value, Numerator: r.Numerator, Denominator: r.Denominator}
}

func wireTotals(tasks []devicewire.UsageTask) devicewire.UsageTaskOutcomeTotals {
	var at devicewire.UsageTokens
	delivered, open := 0, 0
	for _, t := range tasks {
		at.Input += t.Tokens.Input
		at.CacheWrite += t.Tokens.CacheWrite
		at.CacheRead += t.Tokens.CacheRead
		at.Output += t.Tokens.Output
		at.Requests += t.Tokens.Requests
		if t.Status == "open" {
			open++
		} else {
			delivered++
		}
	}
	return devicewire.UsageTaskOutcomeTotals{
		Tasks: len(tasks), Delivered: delivered, Open: open, AttributedTokens: at,
	}
}

func devicewireTokensTotal(t devicewire.UsageTokens) int64 {
	return t.Input + t.CacheWrite + t.CacheRead + t.Output
}
