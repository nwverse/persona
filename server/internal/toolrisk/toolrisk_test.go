package toolrisk_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/toolrisk"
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

func TestTheZeroClassIsADefect(t *testing.T) {
	var zero toolrisk.Class
	raises(t, "toolrisk.Class.Accept: the zero Class", func() { zero.Accept(nil) })
}

// classNames is the test's own visitor: it keeps the name of each class it is told.
type classNames struct{ names []string }

func (r *classNames) VisitReadOnly()     { r.names = append(r.names, "read_only") }
func (r *classNames) VisitLocalWrite()   { r.names = append(r.names, "local_write") }
func (r *classNames) VisitOutward()      { r.names = append(r.names, "outward") }
func (r *classNames) VisitMoney()        { r.names = append(r.names, "money") }
func (r *classNames) VisitIrreversible() { r.names = append(r.names, "irreversible") }
func (r *classNames) VisitIdentityOnly() { r.names = append(r.names, "identity_only") }
func (r *classNames) VisitUnknown()      { r.names = append(r.names, "unknown") }

func TestClassAcceptTellsEachClass(t *testing.T) {
	var got classNames
	for _, x := range []toolrisk.Class{toolrisk.ClassReadOnly(), toolrisk.ClassLocalWrite(), toolrisk.ClassOutward(), toolrisk.ClassMoney(), toolrisk.ClassIrreversible(), toolrisk.ClassIdentityOnly(), toolrisk.ClassUnknown()} {
		x.Accept(&got)
	}
	if want := []string{"read_only", "local_write", "outward", "money", "irreversible", "identity_only", "unknown"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

// ranked is every class from least to most risky.
func ranked() []toolrisk.Class {
	return []toolrisk.Class{toolrisk.ClassReadOnly(), toolrisk.ClassLocalWrite(), toolrisk.ClassUnknown(),
		toolrisk.ClassOutward(), toolrisk.ClassMoney(), toolrisk.ClassIrreversible(), toolrisk.ClassIdentityOnly()}
}

// Riskier keeps the higher of every pair, in either order: unknown above the classes that need no owner decision and
// below every class that names one.
func TestRiskierIsTheHigherRank(t *testing.T) {
	all := ranked()
	for i, a := range all {
		for j, b := range all {
			want := a
			if j > i {
				want = b
			}
			if got := a.Riskier(b); got != want {
				var g, w classNames
				got.Accept(&g)
				want.Accept(&w)
				t.Errorf("%d.Riskier(%d) = %v, want %v", i, j, g.names, w.names)
			}
		}
	}
}

func TestRiskierRefusesTheZeroClass(t *testing.T) {
	var zero toolrisk.Class
	raises(t, "toolrisk.Class.Riskier: the zero Class", func() { zero.Riskier(toolrisk.ClassReadOnly()) })
	raises(t, "toolrisk.Class.Riskier: the zero Class", func() { toolrisk.ClassReadOnly().Riskier(zero) })
}
