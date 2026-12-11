package convwork_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/convwork"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

func TestAddKeepsEachBucket(t *testing.T) {
	var got convwork.Totals
	for _, b := range []convwork.Bucket{
		convwork.BucketRunning(), convwork.BucketRunning(), convwork.BucketNeedsYou(),
		convwork.BucketFailed(), convwork.BucketDoneRecent(),
	} {
		got = got.Add(b)
	}
	var want convwork.Totals
	for range 2 {
		want = want.Add(convwork.BucketRunning())
	}
	want = want.Add(convwork.BucketNeedsYou()).Add(convwork.BucketFailed()).Add(convwork.BucketDoneRecent())
	if got != want {
		t.Fatalf("totals = %+v, want the four added buckets", got)
	}
}

func TestZeroTotalsAreEmpty(t *testing.T) {
	var zero convwork.Totals
	var empty convwork.Totals
	if zero != empty {
		t.Fatalf("zero totals = %+v", zero)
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
	var zero convwork.Bucket
	totals = totals.Add(zero)
}
