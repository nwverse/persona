package contract_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/matter/contract"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// raises fails the test unless do raises the defect want ("<op>: <cause>").
func raises(t *testing.T, want string, do func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if d, ok := r.(defect.Defect); !ok || d.Error() != want {
			t.Errorf("raised %v, want the defect %q", r, want)
		}
	}()
	do()
}

func TestTheZeroInvariantStateIsADefect(t *testing.T) {
	var zero contract.InvariantState
	raises(t, "contract.InvariantState.Accept: the zero InvariantState", func() { zero.Accept(nil) })
}

// invariantStateNames is the test's own visitor: it keeps the name of each invariant state it is told.
type invariantStateNames struct{ names []string }

func (r *invariantStateNames) VisitOk()        { r.names = append(r.names, "ok") }
func (r *invariantStateNames) VisitViolation() { r.names = append(r.names, "violation") }
func (r *invariantStateNames) VisitEscalated() { r.names = append(r.names, "escalated") }
func (r *invariantStateNames) VisitClosed()    { r.names = append(r.names, "closed") }

func TestInvariantStateAcceptTellsEachInvariantState(t *testing.T) {
	var got invariantStateNames
	for _, x := range []contract.InvariantState{contract.InvariantStateOk(), contract.InvariantStateViolation(), contract.InvariantStateEscalated(), contract.InvariantStateClosed()} {
		x.Accept(&got)
	}
	if want := []string{"ok", "violation", "escalated", "closed"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroContinuationIsADefect(t *testing.T) {
	var zero contract.Continuation
	raises(t, "contract.Continuation.Accept: the zero Continuation", func() { zero.Accept(nil) })
}

// continuationNames is the test's own visitor: it keeps the name of each continuation it is told.
type continuationNames struct{ names []string }

func (r *continuationNames) VisitSingle() { r.names = append(r.names, "single") }
func (r *continuationNames) VisitActive() { r.names = append(r.names, "active") }
func (r *continuationNames) VisitAbsent() { r.names = append(r.names, "absent") }

func TestContinuationAcceptTellsEachContinuation(t *testing.T) {
	var got continuationNames
	for _, x := range []contract.Continuation{contract.ContinuationSingle(), contract.ContinuationActive(), contract.ContinuationAbsent()} {
		x.Accept(&got)
	}
	if want := []string{"single", "active", "absent"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroWaitIsADefect(t *testing.T) {
	var zero contract.Wait
	raises(t, "contract.Wait.Accept: the zero Wait", func() { zero.Accept(nil) })
}

// waitNames is the test's own visitor: it keeps the name of each wait it is told.
type waitNames struct{ names []string }

func (r *waitNames) VisitBounded()   { r.names = append(r.names, "bounded") }
func (r *waitNames) VisitOwnerDate() { r.names = append(r.names, "owner_date") }

func TestWaitAcceptTellsEachWait(t *testing.T) {
	var got waitNames
	for _, x := range []contract.Wait{contract.WaitBounded(), contract.WaitOwnerDate()} {
		x.Accept(&got)
	}
	if want := []string{"bounded", "owner_date"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestMatterTransitions(t *testing.T) {
	ok := contract.InvariantStateOk()
	if ok.AfterAcceptance(contract.ContinuationSingle()) != contract.InvariantStateClosed() || ok.CanAccept(contract.ContinuationAbsent()) || !contract.InvariantStateClosed().CanAccept(contract.ContinuationAbsent()) || contract.InvariantStateViolation().AfterAcceptance(contract.ContinuationActive()) != ok {
		t.Fatal("invalid acceptance transition")
	}
}
