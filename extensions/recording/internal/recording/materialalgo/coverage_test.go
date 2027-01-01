package materialalgo

import (
	"slices"
	"testing"
)

func TestMendCoveragePrecedence(t *testing.T) {
	confirmedReasons := []string{GapPaused, GapStopped, GapInterrupted, GapLost, GapErased, "untranscribed"}

	for _, reason := range confirmedReasons {
		t.Run("pending_vs_"+reason, func(t *testing.T) {
			cases := []struct {
				name string
				in   []Gap
				want []Gap
			}{
				{
					name: "pending_wraps_confirmed",
					in: []Gap{
						{From: 100, To: 500, Reason: GapPending},
						{From: 200, To: 300, Reason: reason},
					},
					want: []Gap{
						{From: 100, To: 200, Reason: GapPending},
						{From: 200, To: 300, Reason: reason},
						{From: 300, To: 500, Reason: GapPending},
					},
				},
				{
					name: "pending_wraps_confirmed_reverse_input",
					in: []Gap{
						{From: 200, To: 300, Reason: reason},
						{From: 100, To: 500, Reason: GapPending},
					},
					want: []Gap{
						{From: 100, To: 200, Reason: GapPending},
						{From: 200, To: 300, Reason: reason},
						{From: 300, To: 500, Reason: GapPending},
					},
				},
				{
					name: "pending_overlaps_head_of_confirmed",
					in: []Gap{
						{From: 100, To: 300, Reason: GapPending},
						{From: 200, To: 400, Reason: reason},
					},
					want: []Gap{
						{From: 100, To: 200, Reason: GapPending},
						{From: 200, To: 400, Reason: reason},
					},
				},
				{
					name: "pending_overlaps_head_of_confirmed_reverse_input",
					in: []Gap{
						{From: 200, To: 400, Reason: reason},
						{From: 100, To: 300, Reason: GapPending},
					},
					want: []Gap{
						{From: 100, To: 200, Reason: GapPending},
						{From: 200, To: 400, Reason: reason},
					},
				},
				{
					name: "pending_overlaps_tail_of_confirmed",
					in: []Gap{
						{From: 200, To: 400, Reason: GapPending},
						{From: 100, To: 300, Reason: reason},
					},
					want: []Gap{
						{From: 100, To: 300, Reason: reason},
						{From: 300, To: 400, Reason: GapPending},
					},
				},
				{
					name: "confirmed_wraps_pending",
					in: []Gap{
						{From: 100, To: 400, Reason: reason},
						{From: 200, To: 300, Reason: GapPending},
					},
					want: []Gap{
						{From: 100, To: 400, Reason: reason},
					},
				},
				{
					name: "exact_same_span_pending_first",
					in: []Gap{
						{From: 200, To: 300, Reason: GapPending},
						{From: 200, To: 300, Reason: reason},
					},
					want: []Gap{
						{From: 200, To: 300, Reason: reason},
					},
				},
				{
					name: "exact_same_span_confirmed_first",
					in: []Gap{
						{From: 200, To: 300, Reason: reason},
						{From: 200, To: 300, Reason: GapPending},
					},
					want: []Gap{
						{From: 200, To: 300, Reason: reason},
					},
				},
				{
					name: "same_start_pending_longer",
					in: []Gap{
						{From: 200, To: 500, Reason: GapPending},
						{From: 200, To: 300, Reason: reason},
					},
					want: []Gap{
						{From: 200, To: 300, Reason: reason},
						{From: 300, To: 500, Reason: GapPending},
					},
				},
				{
					name: "same_end_pending_earlier",
					in: []Gap{
						{From: 100, To: 400, Reason: GapPending},
						{From: 300, To: 400, Reason: reason},
					},
					want: []Gap{
						{From: 100, To: 300, Reason: GapPending},
						{From: 300, To: 400, Reason: reason},
					},
				},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					got, err := MendCoverage(&Coverage{To: 1000, Gaps: tc.in})
					if err != nil {
						t.Fatalf("MendCoverage: %v", err)
					}
					if !slices.Equal(got.Gaps, tc.want) {
						t.Fatalf("gaps = %+v\nwant %+v", got.Gaps, tc.want)
					}
				})
			}
		})
	}

	t.Run("erased_wins_over_other_confirmed_and_pending", func(t *testing.T) {
		for _, other := range []string{GapPaused, GapStopped, GapInterrupted, GapLost} {
			t.Run(other, func(t *testing.T) {
				got, err := MendCoverage(&Coverage{To: 1000, Gaps: []Gap{
					{From: 0, To: 500, Reason: GapPending},
					{From: 100, To: 400, Reason: other},
					{From: 200, To: 300, Reason: GapErased},
				}})
				if err != nil {
					t.Fatalf("MendCoverage: %v", err)
				}
				want := []Gap{
					{From: 0, To: 100, Reason: GapPending},
					{From: 100, To: 200, Reason: other},
					{From: 200, To: 300, Reason: GapErased},
					{From: 300, To: 400, Reason: other},
					{From: 400, To: 500, Reason: GapPending},
				}
				if !slices.Equal(got.Gaps, want) {
					t.Fatalf("gaps = %+v\nwant %+v", got.Gaps, want)
				}
			})
		}
	})

	t.Run("multiple_confirmed_gaps_split_one_pending_span", func(t *testing.T) {
		got, err := MendCoverage(&Coverage{To: 1000, Gaps: []Gap{
			{From: 100, To: 600, Reason: GapPending},
			{From: 150, To: 250, Reason: GapPaused},
			{From: 250, To: 350, Reason: GapPaused}, // touches paused before: merges across pending
			{From: 400, To: 450, Reason: GapStopped},
			{From: 425, To: 475, Reason: GapErased}, // trims tail of stopped
		}})
		if err != nil {
			t.Fatalf("MendCoverage: %v", err)
		}
		want := []Gap{
			{From: 100, To: 150, Reason: GapPending},
			{From: 150, To: 350, Reason: GapPaused},
			{From: 350, To: 400, Reason: GapPending},
			{From: 400, To: 425, Reason: GapStopped},
			{From: 425, To: 475, Reason: GapErased},
			{From: 475, To: 600, Reason: GapPending},
		}
		if !slices.Equal(got.Gaps, want) {
			t.Fatalf("gaps = %+v\nwant %+v", got.Gaps, want)
		}
	})

	t.Run("same_tier_confirmed_keeps_first_start_wins", func(t *testing.T) {
		got, err := MendCoverage(&Coverage{To: 1000, Gaps: []Gap{
			{From: 100, To: 300, Reason: GapPaused},
			{From: 200, To: 400, Reason: GapInterrupted},
			{From: 350, To: 500, Reason: GapStopped},
		}})
		if err != nil {
			t.Fatalf("MendCoverage: %v", err)
		}
		want := []Gap{
			{From: 100, To: 300, Reason: GapPaused},
			{From: 300, To: 400, Reason: GapInterrupted},
			{From: 400, To: 500, Reason: GapStopped},
		}
		if !slices.Equal(got.Gaps, want) {
			t.Fatalf("gaps = %+v\nwant %+v", got.Gaps, want)
		}
	})
}

func TestMendCoverageJoinGapsPreservesErasedAndConfirmedOverPending(t *testing.T) {
	t.Run("erased_never_joined_or_expanded_past_cap", func(t *testing.T) {
		var gaps []Gap
		// Build > MaxCoverageGaps alternating paused and pending gaps, plus two exact erased spans.
		erasedA := Gap{From: 5000, To: 5010, Reason: GapErased}
		erasedB := Gap{From: 5020, To: 5030, Reason: GapErased}
		gaps = append(gaps, erasedA, erasedB)
		// A long speculative pending spanning both erased windows must not swallow them.
		gaps = append(gaps, Gap{From: 4990, To: 5040, Reason: GapPending})
		for i := range MaxCoverageGaps + 30 {
			from := float64(10000 + i*100)
			reason := GapPaused
			if i%2 == 0 {
				reason = GapPending
			}
			gaps = append(gaps, Gap{From: from, To: from + 10, Reason: reason})
		}
		c, err := MendCoverage(&Coverage{To: 1e6, Gaps: gaps})
		if err != nil {
			t.Fatalf("MendCoverage: %v", err)
		}
		if len(c.Gaps) > MaxCoverageGaps {
			t.Fatalf("got %d gaps, want <= %d", len(c.Gaps), MaxCoverageGaps)
		}
		if !slices.Contains(c.Gaps, erasedA) || !slices.Contains(c.Gaps, erasedB) {
			t.Fatalf("erased spans were modified or dropped: %v", c.Gaps[:min(10, len(c.Gaps))])
		}
		for i := 1; i < len(c.Gaps); i++ {
			if c.Gaps[i].From < c.Gaps[i-1].To {
				t.Fatalf("overlapping gaps after join: %+v %+v", c.Gaps[i-1], c.Gaps[i])
			}
		}
	})

	t.Run("fallback_cross_reason_join_does_not_turn_confirmed_into_pending", func(t *testing.T) {
		// Alternate pending and paused tightly (> MaxCoverageGaps) so fallback cross-reason join runs.
		var gaps []Gap
		for i := range MaxCoverageGaps + 20 {
			from := float64(i * 20)
			reason := GapPending
			if i%2 == 1 {
				reason = GapPaused
			}
			gaps = append(gaps, Gap{From: from, To: from + 10, Reason: reason})
		}
		c, err := MendCoverage(&Coverage{To: 1e6, Gaps: gaps})
		if err != nil {
			t.Fatalf("MendCoverage: %v", err)
		}
		if len(c.Gaps) != MaxCoverageGaps {
			t.Fatalf("len = %d, want %d", len(c.Gaps), MaxCoverageGaps)
		}
		// Any joined pair spanning > 10s combined a pending + paused neighbour and must keep paused, never pending.
		for _, g := range c.Gaps {
			if g.To-g.From > 10 && g.Reason == GapPending {
				t.Fatalf("cross-reason join downgraded confirmed gap into pending: %+v", g)
			}
		}
	})
}
