package agy_test

import (
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"pgregory.net/rapid"
)

func makeTestStep(seq int, errText string) agytranscript.AgyStep {
	var s agytranscript.AgyStep
	s.SetSeq(seq).SetError(errText)
	return s
}

func TestScreenErrorBookKeepsSteps(t *testing.T) {
	typedAt := time.Date(2026, 12, 19, 10, 0, 1, 500_000_000, time.UTC)
	// ScreenErrorBook keeps bounded per-key steps and bumps monotonic version.
	var book agy.ScreenErrorBook
	if !book.Due("k1", 1, 32) {
		t.Fatal("fresh key should be Due")
	}
	step := agy.ScreenErrorStep("conv-1", 2, "quota reached", typedAt)
	if !book.Record("k1", 1, false, true, step, 3, 8, 256) {
		t.Fatal("Record first error step returned false")
	}
	if book.Due("k1", 1, 32) {
		t.Fatal("already recorded key should not be Due")
	}
	gotSteps, ver := book.Steps("k1")
	if len(gotSteps) != 1 || ver != 1 || gotSteps[0].Error() != "quota reached" {
		t.Fatalf("Steps = (%+v, %d), want 1 error step at version 1", gotSteps, ver)
	}
}

func TestScreenErrorBookBounds(t *testing.T) {
	var book agy.ScreenErrorBook
	step := agy.ScreenErrorStep("conv-1", 1, "err", time.Now())

	// Negative maxConvs and non-positive maxKept must not panic or bump version.
	if added := book.Record("k1", 1, false, true, step, 3, 0, -5); added {
		t.Fatal("Record with maxKept=0 reported added=true")
	}
	if steps, ver := book.Steps("k1"); len(steps) != 0 || ver != 0 {
		t.Fatalf("Steps after maxKept=0 = (%d, %d), want (0, 0)", len(steps), ver)
	}
	if added := book.Record("k1", 1, false, true, step, 3, -2, -5); added {
		t.Fatal("Record with maxKept=-2 reported added=true")
	}

}

func TestScreenErrorBookDueGapAndOverflow(t *testing.T) {
	var book agy.ScreenErrorBook
	// Record an error step at math.MaxInt for inputSeq 0.
	if !book.Record("k", 0, false, true, makeTestStep(math.MaxInt, "e"), 3, 8, 8) {
		t.Fatal("Record returned false")
	}
	// With negative inputSeq, signed subtraction (math.MaxInt - (-10)) overflows negative and used to satisfy <= gap.
	if !book.Due("k", -10, 32) {
		t.Fatal("Due returned false on signed subtraction overflow")
	}
	// Non-positive gap should never suppress a due read for a new inputSeq.
	if !book.Due("k", math.MaxInt-1, 0) {
		t.Fatal("Due returned false with gap=0")
	}
	if !book.Due("k", math.MaxInt-1, -5) {
		t.Fatal("Due returned false with gap=-5")
	}
	// In-range positive gap suppresses due read.
	if book.Due("k", math.MaxInt-5, 10) {
		t.Fatal("Due returned true within gap")
	}
}

func TestRapidScreenErrorBookCapAndVersionOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var book agy.ScreenErrorBook
		maxConvs := rapid.IntRange(-2, 4).Draw(rt, "maxConvs")
		maxKept := rapid.IntRange(-2, 4).Draw(rt, "maxKept")
		steps := rapid.IntRange(1, 25).Draw(rt, "ops")
		for i := range steps {
			key := rapid.SampledFrom([]string{"c1", "c2", "c3", "c4", "c5"}).Draw(rt, "key")
			seq := rapid.IntRange(1, 10).Draw(rt, "seq")
			st := agy.ScreenErrorStep(key, seq, "err", time.Unix(int64(i+1), 0))
			added := book.Record(key, seq, false, true, st, 2, maxKept, maxConvs)
			gotSteps, ver := book.Steps(key)
			if maxKept <= 0 {
				if added || len(gotSteps) != 0 || ver != 0 {
					rt.Fatalf("maxKept=%d added=%v len=%d ver=%d", maxKept, added, len(gotSteps), ver)
				}
			} else if len(gotSteps) > maxKept {
				rt.Fatalf("len(steps)=%d exceeds maxKept=%d", len(gotSteps), maxKept)
			}
		}
	})
}
