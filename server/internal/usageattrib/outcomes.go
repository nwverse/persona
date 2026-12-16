package usageattrib

import "sort"

// OutcomeKind classifies a task's accepted delivery conclusion.
type OutcomeKind string

const (
	// OutcomeFirstPass: the first delivered version passed its first acceptance.
	OutcomeFirstPass OutcomeKind = "first_pass"
	// OutcomeReworked: the first acceptance found a quality defect (rework).
	OutcomeReworked OutcomeKind = "reworked"
	// OutcomeOpen: no first acceptance conclusion yet.
	OutcomeOpen OutcomeKind = "open"
)

// TaskFacts is the evidence an adapter assembled for one todo. The core turns
// these into the rates and per-task projections; it never reads tables.
type TaskFacts struct {
	TodoID      string
	Title       string
	ProjectKey  string
	ProjectName string
	TaskType    string
	Complexity  string
	// Nature is "real", "drill" or "unknown".
	Nature string
	// ParentTodoID is empty for roots.
	ParentTodoID string
	ChildIDs     []string

	DispatchedAt     int64 // unix seconds UTC; 0 unknown
	FirstDeliveredAt int64
	AcceptedAt       int64
	// DurationSeconds is dispatch→acceptance wall time; ActiveSeconds excludes
	// registered waiting intervals supplied by the adapter.
	DurationSeconds int64
	ActiveSeconds   int64

	Attempts     int
	Requests     int
	Tokens       Tokens
	FamilyTokens Tokens

	// Outcome counts, all derived from the durable review ledger by the adapter.
	FirstAcceptanceExists  bool
	FirstPassed            bool
	AcceptanceCount        int
	QualityReworks         int
	Retries                int
	Upgrades               int
	Handoffs               int
	UpgradeResolutionKnown bool
	UpgradeResolved        bool

	// RouteFulfillment: requests with an explicit target route/effort.
	RouteTargeted  int
	RouteFulfilled int
	RouteUnknown   int

	// Missing counts per field for this task's records.
	Missing MissingFields
}

// MissingFields counts records in scope lacking each field. The denominator is
// the field's expected population, supplied per field.
type MissingFields struct {
	ServedModel    int
	ServedEffort   int
	Classification int
	Acceptance     int
	ParentLink     int
	Cache          int
	Cost           int
}

// Rate is a numerator/denominator pair rendered with value null when the
// denominator is zero (contract: zero denominator is "not computable").
type Rate struct {
	Value       *float64 `json:"value"`
	Numerator   int      `json:"numerator"`
	Denominator int      `json:"denominator"`
}

// NewRate builds a rate.
func NewRate(num, den int) Rate {
	r := Rate{Numerator: num, Denominator: den}
	if den > 0 {
		v := float64(num) / float64(den)
		r.Value = &v
	}
	return r
}

// OutcomeRates are the window-level layered rates.
type OutcomeRates struct {
	FirstPassRate         Rate `json:"first_pass_rate"`
	ReworkRate            Rate `json:"rework_rate"`
	UpgradeResolutionRate Rate `json:"upgrade_resolution_rate"`
	RouteFulfillmentRate  Rate `json:"route_fulfillment_rate"`
	RouteUnknownRequests  int  `json:"route_unknown_requests"`
}

// SummarizeRates computes the layered rates from task facts.
//
// First-pass: tasks with a first acceptance conclusion.
// Rework: tasks with ≥1 quality rework over tasks with a completed first
// acceptance. Upgrade resolution: handoffs with a known re-verification result.
func SummarizeRates(tasks []TaskFacts) OutcomeRates {
	var firstConcluded, firstPass, firstAcceptedTotal int
	var reworked int
	var upgradesTotal, upgradesResolved int
	var targeted, fulfilled, unknown int

	for _, t := range tasks {
		if t.FirstAcceptanceExists {
			firstConcluded++
			firstAcceptedTotal++
			if t.FirstPassed {
				firstPass++
			}
			if t.QualityReworks > 0 {
				reworked++
			}
		}
		if t.Handoffs > 0 && t.UpgradeResolutionKnown {
			upgradesTotal += t.Handoffs
			if t.UpgradeResolved {
				upgradesResolved += t.Handoffs
			}
		}
		targeted += t.RouteTargeted
		fulfilled += t.RouteFulfilled
		unknown += t.RouteUnknown
	}

	return OutcomeRates{
		FirstPassRate:         NewRate(firstPass, firstConcluded),
		ReworkRate:            NewRate(reworked, firstAcceptedTotal),
		UpgradeResolutionRate: NewRate(upgradesResolved, upgradesTotal),
		RouteFulfillmentRate:  NewRate(fulfilled, targeted),
		RouteUnknownRequests:  unknown,
	}
}

// MissingRate is one field's missing/expected pair.
type MissingRate struct {
	Field    string   `json:"field"`
	Expected int      `json:"expected"`
	Missing  int      `json:"missing"`
	Rate     *float64 `json:"rate"`
}

// MissingRates aggregates per-field missing counts against the expected
// population for each field. Expected is supplied by the adapter because the
// denominator differs per field (e.g. cost expected on every priced request).
func MissingRates(expected map[string]int, missing MissingFields) []MissingRate {
	vals := map[string]int{
		"served_model":   missing.ServedModel,
		"served_effort":  missing.ServedEffort,
		"classification": missing.Classification,
		"acceptance":     missing.Acceptance,
		"parent_link":    missing.ParentLink,
		"cache":          missing.Cache,
		"cost":           missing.Cost,
	}
	order := []string{"served_model", "served_effort", "classification", "acceptance", "parent_link", "cache", "cost"}
	out := make([]MissingRate, 0, len(order))
	for _, f := range order {
		m := vals[f]
		e := expected[f]
		var r *float64
		if e > 0 {
			v := float64(m) / float64(e)
			r = &v
		}
		out = append(out, MissingRate{Field: f, Expected: e, Missing: m, Rate: r})
	}
	return out
}

// Quantile returns the q-th percentile (q in 0..1) of durations using nearest
// rank. Empty input yields 0. Durations are seconds.
func Quantile(values []int64, q float64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := make([]int64, len(values))
	copy(sorted, values)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[len(sorted)-1]
	}
	rank := int(q*float64(len(sorted)-1) + 0.5)
	if rank >= len(sorted) {
		rank = len(sorted) - 1
	}
	return sorted[rank]
}
