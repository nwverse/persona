// Package usageattrib is the storage-free task attribution, reconciliation
// and outcome-rate core for the read-only task-usage API (#33440).
//
// It deliberately depends on neither db nor proto: callers (the devices
// manager adapter) load the existing usage source and todo bindings and hand
// this package plain records. The rules here are the single implementation of
// the attribution contract in
// ~/.persona/scratch/todo_28911e0e0191fcd4/usage-contract.md §2.
//
//persona:layer library
package usageattrib

import "time"

// Tokens are the five usage counts, using the same wire names as
// proto.UsageBucket / devicewire.UsageTokens: In is non-cache input,
// CacheWrite/CacheRead the cache kinds, Out is output, Requests the reply
// count. Every aggregate must stay additive and non-negative.
type Tokens struct {
	In         int64 `json:"in"`
	CacheWrite int64 `json:"cache_write"`
	CacheRead  int64 `json:"cache_read"`
	Out        int64 `json:"out"`
	Requests   int   `json:"req"`
}

// Add adds other to t and returns t for chaining.
func (t *Tokens) Add(o Tokens) {
	t.In += o.In
	t.CacheWrite += o.CacheWrite
	t.CacheRead += o.CacheRead
	t.Out += o.Out
	t.Requests += o.Requests
}

// Total counts the four token kinds (requests excluded), matching the usage
// page's projectTotal.
func (t Tokens) Total() int64 { return t.In + t.CacheWrite + t.CacheRead + t.Out }

// Association states how strongly a source record can be tied to a concrete
// session/request. The adapter decides this from what the source actually
// carries; the core never invents an identity.
type Association int

const (
	// AssocNone: machine/time bucket with no session or request identity and
	// the source gives no association evidence (e.g. native AGY without the
	// correlation header).
	AssocNone Association = iota
	// AssocMachineTime: machine + time only (an aggregated minute bucket).
	AssocMachineTime
	// AssocSession: machine + session identity.
	AssocSession
	// AssocRequest: machine + session + stable request identity.
	AssocRequest
)

// Evidence says how the served model/effort was proven.
type Evidence string

const (
	// EvidenceHeader: a model response/source header proved the served model.
	EvidenceHeader Evidence = "header"
	// EvidenceUsageEvent: the usage record itself names the served model.
	EvidenceUsageEvent Evidence = "usage_event"
	// EvidenceNone: no same-request served evidence; served fields stay nil.
	EvidenceNone Evidence = "none"
)

// Record is one deduplicated fact in the source universe. It is the input to
// attribution; internal identity fields (DedupKey) never leave the package
// through the public wire types.
type Record struct {
	// Source is the safe source name exposed to clients (e.g. "transcript",
	// "relay_log", "native_agy", "magpie_mirror").
	Source string
	// DedupKey is the source's stable record identity used for cross-source
	// deduplication. It is internal and never serialized to the API.
	DedupKey string
	// MirrorOf, when non-empty, names the canonical DedupKey this record is a
	// mirror of (Magpie verification source). Mirrors are removed, not counted.
	MirrorOf string

	MachineID string
	SessionID string
	RequestID string

	// Model is the model the source recorded (the Agent-named id, possibly a
	// gateway rewrite); Agent is the runtime kind ("claude", "agy", …); Dir is
	// the session start directory used for project attribution.
	Model string
	Agent string
	Dir   string

	// Start is the record/request start instant used for interval matching.
	// For rolled-up buckets it is the row's ts (the bucket start).
	Start time.Time
	// End is optional; zero means unknown. Matching uses Start only.
	End time.Time

	Tokens Tokens

	// ServedModel/ServedEffort are the actually served values proven by the
	// same request; empty means unknown. Requested* are the dispatched target.
	RequestedModel  string
	RequestedEffort string
	ServedModel     string
	ServedEffort    string
	Evidence        Evidence

	// Association is the strength of the task/session correlation the source
	// can prove. It drives the match level and missing-rate reporting; the
	// actual match uses the identity fields present.
	Association Association

	// MissingEvidence marks a source record that is known to fall inside a
	// task's window but cannot be tied to a specific task because its
	// correlation receipt is absent (e.g. native Antigravity without the
	// association header). Such records stay unattributed/missing_evidence even
	// when machine+time overlaps exactly one binding.
	MissingEvidence bool

	// SummaryOnly marks sources that only carry totals that cannot be split
	// to a request/session (direction not_split style). Such records go to
	// unattributed/summary_only even when a binding interval overlaps.
	SummaryOnly bool
}

// MatchLevel says how strongly an attributed record is tied to its task.
type MatchLevel string

const (
	// MatchRequest: stable request identity matched.
	MatchRequest MatchLevel = "request"
	// MatchSession: machine + session + interval matched.
	MatchSession MatchLevel = "session"
	// MatchMachineTime: an aggregated machine/time bucket with no session
	// identity; the machine's interval had exactly one binding. Weaker and
	// counted in the session/request missing rates.
	MatchMachineTime MatchLevel = "machine_time"
)

// Binding is one task↔session binding interval. Intervals are half-open
// [Start, End); a zero End means still open.
type Binding struct {
	TodoID         string
	AttemptOrdinal int
	MachineID      string
	SessionID      string
	Start          time.Time
	End            time.Time
}

// Contains reports whether instant t falls in [Start, End).
func (b Binding) Contains(t time.Time) bool {
	if t.Before(b.Start) {
		return false
	}
	if !b.End.IsZero() && !t.Before(b.End) {
		return false
	}
	return true
}

// Reason classifies an attribution outcome.
type Reason string

const (
	// ReasonAttributed: exactly one binding owns the record.
	ReasonAttributed Reason = "attributed"
	// ReasonNoBinding: no binding matched machine/session/time.
	ReasonNoBinding Reason = "no_binding"
	// ReasonMultiBinding: more than one distinct todo binding matched.
	ReasonMultiBinding Reason = "multi_binding"
	// ReasonSummaryOnly: source is unsplittable summary totals.
	ReasonSummaryOnly Reason = "summary_only"
	// ReasonMissingEvidence: a binding interval matched but association
	// evidence is insufficient to pin the record to the task (e.g. native AGY
	// without a correlation receipt). Kept unattributed.
	ReasonMissingEvidence Reason = "missing_evidence"
)

// Result is one record's attribution decision.
type Result struct {
	Record  Record
	Reason  Reason
	TodoID  string
	Attempt int
	// MatchLevel says how strong an attributed match is; empty for
	// unattributed results.
	MatchLevel MatchLevel
	// Candidates lists every distinct todo that matched when Reason is
	// multi_binding. Empty otherwise.
	Candidates []string
}
