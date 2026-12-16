package usageattrib

import (
	"sort"

	"github.com/nwverse/persona/server/internal/usageattribwire"
)

// Deduplicate collapses the source universe to one fact per stable identity.
//
// Rules (contract §2 / §7 case 6):
//   - An explicit MirrorOf record is dropped when its canonical key is present;
//     mirrors never add tokens (Magpie verification only).
//   - Otherwise records sharing the same non-empty DedupKey are one fact. The
//     observation with the largest non-zero totals wins (same semantics as the
//     linked-session reconciliation in #31483), with the richest evidence
//     breaking ties. This keeps fork/batch order independent.
//   - Records without a DedupKey are never collapsed: the caller guarantees a
//     stable key or passes distinct facts.
func Deduplicate(records []Record) ([]Record, DedupStats) {
	stats := DedupStats{Input: len(records), RemovedBySource: map[string]int{}}
	if len(records) == 0 {
		return nil, stats
	}

	byKey := make(map[string]int, len(records))
	kept := make([]Record, 0, len(records))

	drop := func(r Record) {
		stats.Removed++
		stats.RemovedBySource[r.Source]++
	}

	// First pass: index canonical keys that have a non-mirror observation.
	canonical := make(map[string]bool)
	for _, r := range records {
		if r.MirrorOf != "" {
			canonical[r.MirrorOf] = true
		} else if r.DedupKey != "" {
			canonical[r.DedupKey] = true
		}
	}

	for _, r := range records {
		if r.MirrorOf != "" {
			// A mirror is removed only if its canonical fact is present; an
			// orphan mirror still counts as a source fact (it is the only
			// evidence) but is flagged by the caller through its source.
			if canonical[r.MirrorOf] {
				drop(r)
				continue
			}
			// Orphan mirror: treat its own key as canonical identity.
			key := r.DedupKey
			if key == "" {
				key = "mirror:" + r.Source + ":" + string(r.RequestID)
			}
			merge(key, r, &kept, byKey)
			continue
		}
		if r.DedupKey == "" {
			kept = append(kept, r)
			continue
		}
		merge(r.DedupKey, r, &kept, byKey)
	}

	stats.Removed = stats.Input - len(kept)
	return kept, stats
}

// merge folds r into the slot for key, keeping the strongest observation.
func merge(key string, r Record, kept *[]Record, index map[string]int) {
	if i, ok := index[key]; ok {
		cur := (*kept)[i]
		if stronger(r, cur) {
			(*kept)[i] = r
		}
		return
	}
	index[key] = len(*kept)
	*kept = append(*kept, r)
}

// stronger reports whether candidate r should replace current c. Largest
// observed totals win; evidence richness and non-empty identities break ties.
func stronger(r, c Record) bool {
	rt, ct := r.Tokens.Total(), c.Tokens.Total()
	if rt != ct {
		return rt > ct
	}
	if r.Tokens.Requests != c.Tokens.Requests {
		return r.Tokens.Requests > c.Tokens.Requests
	}
	return evidenceRank(r.Evidence) > evidenceRank(c.Evidence)
}

func evidenceRank(e Evidence) int {
	switch e {
	case EvidenceHeader:
		return 3
	case EvidenceUsageEvent:
		return 2
	case EvidenceNone:
		return 1
	default:
		return 0
	}
}

// Attribute assigns every deduplicated record to at most one todo.
//
// Matching: a record can bind only when machine and session are known and the
// start instant lies in a binding interval for that (machine, session). When
// several distinct todos match it is multi_binding and the record is never
// split. Summary-only records are unattributed regardless of interval overlap.
// A session/time match without request-level association evidence is
// missing_evidence (the interval proves the task window, not this request).
// bindingIndex narrows the candidate bindings for a record without an O(R*B)
// scan. Session shards look up by (machine,session); machine-time fallbacks by
// machine. Bindings stay in input order for deterministic tie handling.
type bindingIndex struct {
	bySession map[string][]Binding
	byMachine map[string][]Binding
}

func newBindingIndex(bindings []Binding) bindingIndex {
	idx := bindingIndex{bySession: map[string][]Binding{}, byMachine: map[string][]Binding{}}
	for _, b := range bindings {
		mk := string(b.MachineID)
		idx.byMachine[mk] = append(idx.byMachine[mk], b)
		if b.SessionID != "" {
			k := mk + "\x00" + string(b.SessionID)
			idx.bySession[k] = append(idx.bySession[k], b)
		}
	}
	return idx
}

func (idx bindingIndex) forRecord(r Record) (sessionHits, machineHits []Binding) {
	mk := string(r.MachineID)
	machineHits = idx.byMachine[mk]
	if r.SessionID != "" {
		sessionHits = idx.bySession[mk+"\x00"+string(r.SessionID)]
	}
	return sessionHits, machineHits
}

func Attribute(records []Record, bindings []Binding) []Result {
	idx := newBindingIndex(bindings)
	out := make([]Result, 0, len(records))
	for _, r := range records {
		out = append(out, attributeOne(r, idx))
	}
	return out
}

func attributeOne(r Record, idx bindingIndex) Result {
	res := Result{Record: r}
	sessionBindings, machineBindings := idx.forRecord(r)

	if r.SummaryOnly {
		res.Reason = ReasonSummaryOnly
		return res
	}

	if r.MachineID == "" {
		res.Reason = ReasonNoBinding
		return res
	}

	// Explicit source verdict: the record is known to sit in a task window but
	// its correlation receipt is absent (native AGY). Never attribute, even if a
	// unique machine/time interval exists.
	if r.MissingEvidence {
		res.Reason = ReasonMissingEvidence
		return res
	}

	// Level 1: session + interval match when a session identity exists. Minute
	// shards additionally require the binding to cover the whole minute
	// [Start, Start+60s) (batch 11), so a link that begins/ends mid-minute does
	// not claim the whole shard.
	if r.SessionID != "" {
		var sessionMatches []Binding
		for _, b := range sessionBindings {
			if r.WholeMinute {
				if b.CoversMinute(r.Start) {
					sessionMatches = append(sessionMatches, b)
				}
				continue
			}
			if b.Contains(r.Start) {
				sessionMatches = append(sessionMatches, b)
			}
		}
		if len(sessionMatches) > 0 {
			return decideMatches(r, sessionMatches, MatchSession)
		}
		// A session shard whose minute is not wholly covered stays ambiguous or
		// unbound rather than falling through to machine-time guessing.
		if r.WholeMinute {
			var machineMatches []Binding
			for _, b := range machineBindings {
				if b.CoversMinute(r.Start) {
					machineMatches = append(machineMatches, b)
				}
			}
			if len(machineMatches) == 0 {
				res.Reason = ReasonNoBinding
				return res
			}
			todos := distinctTodos(machineMatches)
			if len(todos) > 1 {
				res.Reason = ReasonMultiBinding
				res.Candidates = todos
				return res
			}
			res.Reason = ReasonMissingEvidence
			res.Candidates = todos
			return res
		}
	}

	// No session identity: an aggregated machine/time bucket (the stored
	// machine_usage rows carry no session column) can never be deterministically
	// attributed to one task — even when exactly one binding happens to cover
	// the instant, another concurrent session or an unbound session could own
	// the tokens. Such records stay unattributed:
	//   - no machine/time binding at all -> no_binding
	//   - several distinct todos overlap  -> multi_binding (ambiguous)
	//   - exactly one candidate but no correlation receipt -> missing_evidence
	// The candidate is kept for coverage reporting but is never counted as
	// attributed. Real attribution requires session/request identity from the
	// metering source (the collection-point work tracked with this slice).
	var machineMatches []Binding
	for _, b := range machineBindings {
		if b.Contains(r.Start) {
			machineMatches = append(machineMatches, b)
		}
	}
	if len(machineMatches) == 0 {
		res.Reason = ReasonNoBinding
		return res
	}
	todos := distinctTodos(machineMatches)
	if len(todos) > 1 {
		res.Reason = ReasonMultiBinding
		res.Candidates = todos
		return res
	}
	res.Reason = ReasonMissingEvidence
	res.Candidates = todos
	res.MatchLevel = MatchMachineTime
	return res
}

// decideMatches applies the unique-vs-multi rule and stamps the match level on
// an attributed result.
func decideMatches(r Record, matches []Binding, level MatchLevel) Result {
	res := Result{Record: r}
	todos := distinctTodos(matches)
	if len(todos) > 1 {
		res.Reason = ReasonMultiBinding
		res.Candidates = todos
		return res
	}
	b := matches[0]
	res.Reason = ReasonAttributed
	res.TodoID = b.TodoID
	res.Attempt = b.AttemptOrdinal
	res.MatchLevel = level
	if level == MatchSession && r.RequestID != "" {
		res.MatchLevel = MatchRequest
	}
	return res
}

func distinctTodos(bs []Binding) []usageattribwire.TodoID {
	seen := make(map[usageattribwire.TodoID]bool)
	var out []usageattribwire.TodoID
	for _, b := range bs {
		if b.TodoID == "" || seen[b.TodoID] {
			continue
		}
		seen[b.TodoID] = true
		out = append(out, b.TodoID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Reconcile builds the partition from attribution results. Every result is
// counted exactly once: attributed records in Attributed, the rest in the
// reason buckets. The source total is the sum of all deduplicated records.
func Reconcile(results []Result) Reconciliation {
	var src, attr Tokens
	reasonOrder := []Reason{ReasonNoBinding, ReasonMultiBinding, ReasonSummaryOnly, ReasonMissingEvidence}
	reasons := map[Reason]*ReasonPartition{}
	for _, rsn := range reasonOrder {
		reasons[rsn] = &ReasonPartition{Reason: rsn}
	}

	for _, res := range results {
		src.Add(res.Record.Tokens)
		if res.Reason == ReasonAttributed {
			attr.Add(res.Record.Tokens)
			continue
		}
		p := reasons[res.Reason]
		if p == nil {
			// Defensive: an unknown reason must not silently vanish.
			p = &ReasonPartition{Reason: res.Reason}
			reasons[res.Reason] = p
			reasonOrder = append(reasonOrder, res.Reason)
		}
		p.Requests++
		p.Tokens.Add(res.Record.Tokens)
	}

	unattr := Tokens{}
	var parts []ReasonPartition
	for _, rsn := range reasonOrder {
		p := reasons[rsn]
		if p == nil {
			continue
		}
		unattr.Add(p.Tokens)
		parts = append(parts, *p)
	}

	types := []struct {
		name string
		get  func(Tokens) int64
	}{
		{"in", func(t Tokens) int64 { return t.In }},
		{"cache_read", func(t Tokens) int64 { return t.CacheRead }},
		{"cache_write", func(t Tokens) int64 { return t.CacheWrite }},
		{"out", func(t Tokens) int64 { return t.Out }},
	}
	out := Reconciliation{Reasons: parts}
	ok := true
	for _, ty := range types {
		st, at, ut := ty.get(src), ty.get(attr), ty.get(unattr)
		diff := st - at - ut
		if diff != 0 {
			ok = false
		}
		out.ByType = append(out.ByType, TypePartition{
			TokenType: ty.name, SourceTotal: st, Attributed: at, Unattributed: ut, Diff: diff,
		})
	}
	out.Reconciled = ok
	return out
}
