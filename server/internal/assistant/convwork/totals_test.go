package convwork_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/convwork"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// totalsView reads the four counts through the core's visitor.
type totalsView struct{ running, needsYou, failed, doneRecent int }

func (v *totalsView) VisitRunning(c convwork.Count)    { v.running = c.Wire() }
func (v *totalsView) VisitNeedsYou(c convwork.Count)   { v.needsYou = c.Wire() }
func (v *totalsView) VisitFailed(c convwork.Count)     { v.failed = c.Wire() }
func (v *totalsView) VisitDoneRecent(c convwork.Count) { v.doneRecent = c.Wire() }

func counts(t *testing.T, totals convwork.Totals) totalsView {
	t.Helper()
	var v totalsView
	totals.Accept(&v)
	return v
}

func TestAddKeepsEachBucket(t *testing.T) {
	var totals convwork.Totals
	for _, b := range []convwork.Bucket{
		convwork.BucketRunning(), convwork.BucketRunning(), convwork.BucketNeedsYou(),
		convwork.BucketFailed(), convwork.BucketDoneRecent(),
	} {
		totals = totals.Add(b)
	}
	got := counts(t, totals)
	if got != (totalsView{running: 2, needsYou: 1, failed: 1, doneRecent: 1}) {
		t.Fatalf("counts = %+v", got)
	}
}

func TestZeroTotalsAreEmpty(t *testing.T) {
	got := counts(t, convwork.Totals{})
	if got != (totalsView{}) {
		t.Fatalf("zero totals = %+v", got)
	}
}

func TestZeroBucketIsARuleViolation(t *testing.T) {
	defer func() {
		r := recover()
		d, ok := r.(defect.Defect)
		if !ok || d.Error() != "convwork.Totals.Add: the zero Bucket" {
			t.Fatalf("raised %v, want the zero-bucket defect", r)
		}
	}()
	var totals convwork.Totals
	totals = totals.Add(convwork.Bucket{})
}
