package privacy

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// TrackKnown says whether the source space is registered in the track registry. The zero TrackKnown is invalid; only
// its constructors make one, and every method raises a defect on it.
type TrackKnown struct{ trackKnown uint8 }

// TrackRegistered is a space known to the track registry (including the main space).
func TrackRegistered() TrackKnown { return TrackKnown{trackKnown: 1} }

// TrackUnknown is a space absent from the track registry; it always requires owner confirmation.
func TrackUnknown() TrackKnown { return TrackKnown{trackKnown: 2} }

// TrackKnownVisitor is told whether the source space is registered.
type TrackKnownVisitor interface {
	VisitRegistered()
	VisitUnknown()
}

// Accept tells v whether x is registered; the zero TrackKnown is a defect.
func (x TrackKnown) Accept(v TrackKnownVisitor) {
	switch x.trackKnown {
	case 1:
		v.VisitRegistered()
	case 2:
		v.VisitUnknown()
	default:
		defect.Raise("privacy.TrackKnown.Accept", "the zero TrackKnown")
	}
}

func (x TrackKnown) known(where string) {
	var zero TrackKnown
	if x == zero {
		defect.Raise(where, "the zero TrackKnown")
	}
}

// ConfirmRule says whether a set of categories and rules requires outbound confirmation. The zero ConfirmRule is
// invalid; only its constructors make one, and every method raises a defect on it.
type ConfirmRule struct{ confirmRule uint8 }

// ConfirmNone says the categories do not require outbound confirmation.
func ConfirmNone() ConfirmRule { return ConfirmRule{confirmRule: 1} }

// ConfirmRequired says the categories require outbound confirmation.
func ConfirmRequired() ConfirmRule { return ConfirmRule{confirmRule: 2} }

// ConfirmRuleVisitor is told whether outbound confirmation is required.
type ConfirmRuleVisitor interface {
	VisitConfirmNone()
	VisitConfirmRequired()
}

// Accept tells v whether x requires confirmation; the zero ConfirmRule is a defect.
func (x ConfirmRule) Accept(v ConfirmRuleVisitor) {
	switch x.confirmRule {
	case 1:
		v.VisitConfirmNone()
	case 2:
		v.VisitConfirmRequired()
	default:
		defect.Raise("privacy.ConfirmRule.Accept", "the zero ConfirmRule")
	}
}

func (x ConfirmRule) known(where string) {
	var zero ConfirmRule
	if x == zero {
		defect.Raise(where, "the zero ConfirmRule")
	}
}

// TagState says whether text tagging completed or timed out. The zero TagState is invalid; only its constructors make
// one, and every method raises a defect on it.
type TagState struct{ tagState uint8 }

// TagTagged says the text was classified (or needed no model call).
func TagTagged() TagState { return TagState{tagState: 1} }

// TagTimedOut says tagging timed out or failed, so only the source space's default categories apply.
func TagTimedOut() TagState { return TagState{tagState: 2} }

// TagStateVisitor is told whether tagging completed or timed out.
type TagStateVisitor interface {
	VisitTagged()
	VisitTimedOut()
}

// Accept tells v the tagging state; the zero TagState is a defect.
func (x TagState) Accept(v TagStateVisitor) {
	switch x.tagState {
	case 1:
		v.VisitTagged()
	case 2:
		v.VisitTimedOut()
	default:
		defect.Raise("privacy.TagState.Accept", "the zero TagState")
	}
}

func (x TagState) known(where string) {
	var zero TagState
	if x == zero {
		defect.Raise(where, "the zero TagState")
	}
}

// Boundary says whether the destination stays inside the caller's custody privacy boundary. The zero Boundary is
// invalid; only its constructors make one, and every method raises a defect on it.
type Boundary struct{ boundary uint8 }

// BoundaryInside is a destination that is the caller's own custody descendant inside a non-isolated workspace.
func BoundaryInside() Boundary { return Boundary{boundary: 1} }

// BoundaryOutside is any destination outside the caller's custody boundary (another conversation, space, unowned
// agent, or external channel).
func BoundaryOutside() Boundary { return Boundary{boundary: 2} }

// BoundaryVisitor is told whether the destination is inside or outside the boundary.
type BoundaryVisitor interface {
	VisitInside()
	VisitOutside()
}

// Accept tells v the boundary; the zero Boundary is a defect.
func (x Boundary) Accept(v BoundaryVisitor) {
	switch x.boundary {
	case 1:
		v.VisitInside()
	case 2:
		v.VisitOutside()
	default:
		defect.Raise("privacy.Boundary.Accept", "the zero Boundary")
	}
}

func (x Boundary) known(where string) {
	var zero Boundary
	if x == zero {
		defect.Raise(where, "the zero Boundary")
	}
}

// Verdict is the outcome of deciding an outbound hand-off: allowed directly, or requiring the owner's confirmation.
// The zero Verdict is invalid; Decide never returns one, and every method raises a defect on it.
type Verdict struct{ verdict uint8 }

// VerdictAllow allows the hand-off without asking the owner.
func VerdictAllow() Verdict { return Verdict{verdict: 1} }

// VerdictConfirmOwner requires an explicit owner confirmation card (OwnerProposal).
func VerdictConfirmOwner() Verdict { return Verdict{verdict: 2} }

// VerdictVisitor is told the outbound decision.
type VerdictVisitor interface {
	VisitAllow()
	VisitConfirmOwner()
}

// Accept tells v the verdict; the zero Verdict is a defect.
func (x Verdict) Accept(v VerdictVisitor) {
	switch x.verdict {
	case 1:
		v.VisitAllow()
	case 2:
		v.VisitConfirmOwner()
	default:
		defect.Raise("privacy.Verdict.Accept", "the zero Verdict")
	}
}

// Allows says whether the hand-off proceeds without an owner confirmation card.
func (x Verdict) Allows() bool {
	x.known("privacy.Verdict.Allows")
	return x == VerdictAllow()
}

// RequiresOwnerConfirmation says whether the hand-off needs an owner confirmation card.
func (x Verdict) RequiresOwnerConfirmation() bool {
	x.known("privacy.Verdict.RequiresOwnerConfirmation")
	return x == VerdictConfirmOwner()
}

func (x Verdict) known(where string) {
	var zero Verdict
	if x == zero {
		defect.Raise(where, "the zero Verdict")
	}
}
