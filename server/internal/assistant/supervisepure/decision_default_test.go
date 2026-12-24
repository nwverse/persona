package supervisepure_test

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
)

// Whatever a review says, a recommendation only the owner may take is never taken for them: a deadline of the review's
// own is kept as a reminder, and none is added. Every other decision without a deadline is taken at the ordinary time
// unless the review says it cannot be undone, and one with a deadline does what the review said.
func TestDecisionDefault(t *testing.T) {
	now := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	after := now.Add(24 * time.Hour)
	rapid.Check(t, func(r *rapid.T) {
		var asked time.Time
		if rapid.Bool().Draw(r, "deadline named") {
			asked = now.Add(time.Duration(rapid.IntRange(1, 720).Draw(r, "hours")) * time.Hour)
		}
		reversible := rapid.SampledFrom([]*bool{nil, new(bool), func() *bool { v := true; return &v }()}).Draw(r, "reversible")
		cardOnly, ownerOnly := rapid.Bool().Draw(r, "card only"), rapid.Bool().Draw(r, "owner only")
		at, taken := supervisepure.DecisionDefault(asked, reversible, cardOnly, ownerOnly, after)
		if (cardOnly || ownerOnly) && taken {
			r.Fatal("taken by default although only the owner may take it")
		}
		want := asked
		switch {
		case cardOnly:
			want = time.Time{}
		case asked.IsZero() && !ownerOnly:
			want = after
		}
		if !at.Equal(want) {
			r.Fatalf("deadline %v, want %v", at, want)
		}
		if saidNo := reversible != nil && !*reversible; !cardOnly && !ownerOnly && taken != (!saidNo && (reversible != nil || asked.IsZero())) {
			r.Fatalf("taken %v for reversible %v, deadline named %v", taken, reversible, !asked.IsZero())
		}
	})
}
