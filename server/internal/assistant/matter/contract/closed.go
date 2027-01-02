package contract

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// InvariantState is an invariant state as contract knows it: ok, violation, escalated or closed.
// The zero InvariantState is no invariant state; only its constructors make one, and Accept raises a defect on it.
type InvariantState struct{ invariantState uint8 }

// InvariantStateOk is the ok invariant state.
func InvariantStateOk() InvariantState { return InvariantState{invariantState: 1} }

// InvariantStateViolation is the violation invariant state.
func InvariantStateViolation() InvariantState { return InvariantState{invariantState: 2} }

// InvariantStateEscalated is the escalated invariant state.
func InvariantStateEscalated() InvariantState { return InvariantState{invariantState: 3} }

// InvariantStateClosed is the closed invariant state.
func InvariantStateClosed() InvariantState { return InvariantState{invariantState: 4} }

// InvariantStateVisitor is told which invariant state it is.
type InvariantStateVisitor interface {
	VisitOk()
	VisitViolation()
	VisitEscalated()
	VisitClosed()
}

// Accept tells v which invariant state it is; the zero InvariantState is a defect.
func (i InvariantState) Accept(v InvariantStateVisitor) {
	switch i.invariantState {
	case 1:
		v.VisitOk()
	case 2:
		v.VisitViolation()
	case 3:
		v.VisitEscalated()
	case 4:
		v.VisitClosed()
	default:
		defect.Raise("contract.InvariantState.Accept", "the zero InvariantState")
	}
}

// Continuation is a continuation as contract knows it: single, active or absent. The zero Continuation is no
// continuation; only its constructors make one, and Accept raises a defect on it.
type Continuation struct{ continuation uint8 }

// ContinuationSingle is the single continuation.
func ContinuationSingle() Continuation { return Continuation{continuation: 1} }

// ContinuationActive is the active continuation.
func ContinuationActive() Continuation { return Continuation{continuation: 2} }

// ContinuationAbsent is the absent continuation.
func ContinuationAbsent() Continuation { return Continuation{continuation: 3} }

// ContinuationVisitor is told which continuation it is.
type ContinuationVisitor interface {
	VisitSingle()
	VisitActive()
	VisitAbsent()
}

// Accept tells v which continuation it is; the zero Continuation is a defect.
func (c Continuation) Accept(v ContinuationVisitor) {
	switch c.continuation {
	case 1:
		v.VisitSingle()
	case 2:
		v.VisitActive()
	case 3:
		v.VisitAbsent()
	default:
		defect.Raise("contract.Continuation.Accept", "the zero Continuation")
	}
}

// Wait is a wait as contract knows it: bounded or owner date. The zero Wait is no wait; only its constructors make one,
// and Accept raises a defect on it.
type Wait struct{ wait uint8 }

// WaitBounded is the bounded wait.
func WaitBounded() Wait { return Wait{wait: 1} }

// WaitOwnerDate is the owner date wait.
func WaitOwnerDate() Wait { return Wait{wait: 2} }

// WaitVisitor is told which wait it is.
type WaitVisitor interface {
	VisitBounded()
	VisitOwnerDate()
}

// Accept tells v which wait it is; the zero Wait is a defect.
func (w Wait) Accept(v WaitVisitor) {
	switch w.wait {
	case 1:
		v.VisitBounded()
	case 2:
		v.VisitOwnerDate()
	default:
		defect.Raise("contract.Wait.Accept", "the zero Wait")
	}
}
