package closeoutgate

// ParkFacts is the live state deciding whether a park may keep unresolved
// findings instead of being refused. Fields stay unexported so the new
// package adds no exported-field record; NewParkFacts builds it.
type ParkFacts struct {
	enabled               bool
	hasUnresolved         bool
	externalWaitCoversOne bool
}

// NewParkFacts builds the park fact set.
func NewParkFacts(enabled, hasUnresolved, externalWaitCoversOne bool) ParkFacts {
	return ParkFacts{enabled: enabled, hasUnresolved: hasUnresolved, externalWaitCoversOne: externalWaitCoversOne}
}

// AllowParkWithFindings reports whether parking should be permitted while
// findings stay open. The historical #15578 rule refused every park with
// unresolved findings; with the gate on, a supervisor may park on a genuine
// wait and the findings remain recorded for the next wake/closeout. A verified
// external wait covering a finding already passed the old rule and is allowed
// regardless of the switch.
func AllowParkWithFindings(in ParkFacts) bool {
	if in.externalWaitCoversOne {
		return true
	}
	return in.enabled && in.hasUnresolved
}

// EvidenceBindingKind says how a done_evidence disposition is bound.
type EvidenceBindingKind = string

const (
	// BindingDoneWhen: the exact next action fits in and is added to done_when.
	BindingDoneWhen EvidenceBindingKind = "done_when"
	// BindingFindingScoped: done_when is at capacity; the evidence attached to
	// the finding id is the exact structured binding for the over-capacity case.
	BindingFindingScoped EvidenceBindingKind = "finding_scoped"
)

// EvidenceBinding decides the binding channel for a done_evidence disposition
// given the current done_when size and whether the exact next action is already
// a criterion.
func EvidenceBinding(doneWhenCount int, nextAlreadyScoped bool) EvidenceBindingKind {
	if nextAlreadyScoped || CapacityAvailable(doneWhenCount) {
		return BindingDoneWhen
	}
	return BindingFindingScoped
}
