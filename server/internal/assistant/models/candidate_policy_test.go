package models

import (
	"testing"
)

func TestOrderedScoreKeepsDeclaredOrder(t *testing.T) {
	known := func(h float64) candidateHeadroom {
		return candidateHeadroom{Known: true, H: h, Percent: h * 100}
	}
	slow := CandidateStats{N: 10, MinutesP50: 30, FirstPass: 0.5}
	fast := CandidateStats{N: 10, MinutesP50: 10, FirstPass: 1}
	in := []ScoreInput{
		{Index: 0, Launcher: "claude", Model: "m0", Usable: true, Headroom: known(0.35), Stats: slow},
		{Index: 1, Launcher: "codex", Model: "m1", Usable: true, Stats: fast},
	}
	if got := ScoreCandidates(in, CandidateStats{}, CandidatePolicyPace); got.Index != 1 {
		t.Fatalf("pace chose %d, want the better score at 1: %+v", got.Index, got.Scores)
	}
	got := ScoreCandidates(in, CandidateStats{}, CandidatePolicyOrdered)
	if got.Index != 0 || got.Reason != DispatchFirst {
		t.Fatalf("ordered chose %d (%s), want candidate 0 first: %+v", got.Index, got.Reason, got.Scores)
	}

	in[0].Headroom = known(0)
	if got := ScoreCandidates(in, CandidateStats{}, CandidatePolicyOrdered); got.Index != 1 || got.Reason != DispatchQuota {
		t.Fatalf("reserve exhaustion chose %d (%s), want 1 (quota): %+v", got.Index, got.Reason, got.Scores)
	}
	in[0].Usable = false
	if got := ScoreCandidates(in, CandidateStats{}, CandidatePolicyOrdered); got.Index != 1 || got.Reason != DispatchUnavailable {
		t.Fatalf("unavailable candidate chose %d (%s), want 1 (unavailable): %+v", got.Index, got.Reason, got.Scores)
	}
	in[0].Usable, in[0].Headroom = true, candidateHeadroom{}
	if got := ScoreCandidates(in, CandidateStats{}, CandidatePolicyOrdered); got.Index != 0 || got.Reason != DispatchFirst {
		t.Fatalf("unknown quota excluded candidate 0: %d (%s): %+v", got.Index, got.Reason, got.Scores)
	}
	in[0].Headroom, in[1].Headroom = known(0), known(0)
	if got := ScoreCandidates(in, CandidateStats{}, CandidatePolicyOrdered); got.Index != 0 || got.Reason != DispatchOverPace {
		t.Fatalf("all candidates exhausted chose %d (%s), want the first usable over pace: %+v", got.Index, got.Reason, got.Scores)
	}
}
