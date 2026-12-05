//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
)

func TestScoreCandidates(t *testing.T) {
	known := func(h float64) models.CandidateHeadroom {
		return models.CandidateHeadroom{Known: true, H: h, Percent: h * 100}
	}
	c := func(i int, usable bool, h models.CandidateHeadroom, st models.CandidateStats) models.ScoreInput {
		return models.ScoreInput{Index: i, Launcher: "launcher-" + string(rune('a'+i)), Model: "model-x", Usable: usable, Headroom: h, Stats: st}
	}
	none := models.CandidateStats{}
	pooled := models.CandidateStats{N: 20, MinutesP50: 20, FirstPass: 0.75}
	cases := []struct {
		name   string
		in     []models.ScoreInput
		prior  models.CandidateStats
		index  int
		reason string
		scores []float64 // NaN: no score (passed over)
		skips  []string
	}{
		{name: "no data anywhere: the default prior, list order",
			in: []models.ScoreInput{c(0, true, models.CandidateHeadroom{}, none), c(1, true, models.CandidateHeadroom{}, none)}, index: 0, reason: models.DispatchFirst,
			// T = 30, FP = 0.5: 30 × 1.5 = 45; untried, no κ term
			scores: []float64{45, 45}, skips: []string{"", ""}},
		{name: "measured faster and cleaner wins on score",
			in:    []models.ScoreInput{c(0, true, models.CandidateHeadroom{}, none), c(1, true, models.CandidateHeadroom{}, models.CandidateStats{N: 10, MinutesP50: 10, FirstPass: 1})},
			prior: pooled, index: 1, reason: models.DispatchScore,
			// 0: T = 20, FP = 0.75 → 25, untried. 1: T = 200/15, FP = 13.75/15 → 14.44 + 2.01 = 16.45
			scores: []float64{25, 16.45}, skips: []string{"", ""}},
		{name: "quota pressure counts, unknown headroom adds nothing",
			in:    []models.ScoreInput{c(0, true, known(0.5), none), c(1, true, models.CandidateHeadroom{}, none)},
			index: 1, reason: models.DispatchScore, scores: []float64{50, 45}, skips: []string{"", ""}},
		{name: "within one point goes to the earlier candidate",
			in:    []models.ScoreInput{c(0, true, known(10), none), c(1, true, models.CandidateHeadroom{}, none)},
			index: 0, reason: models.DispatchFirst, scores: []float64{45.3, 45}, skips: []string{"", ""}},
		{name: "no headroom is passed over",
			in:    []models.ScoreInput{c(0, true, known(0), none), c(1, true, known(1), none)},
			index: 1, reason: models.DispatchQuota, scores: []float64{math.NaN(), 47.73}, skips: []string{models.DispatchQuota, ""}},
		{name: "not on this computer is passed over",
			in:    []models.ScoreInput{c(0, false, models.CandidateHeadroom{}, none), c(1, true, models.CandidateHeadroom{}, none)},
			index: 1, reason: models.DispatchUnavailable, scores: []float64{math.NaN(), 45}, skips: []string{models.DispatchUnavailable, ""}},
		{name: "quota is named over unavailable",
			in:    []models.ScoreInput{c(0, false, models.CandidateHeadroom{}, none), c(1, true, known(0), none), c(2, true, models.CandidateHeadroom{}, none)},
			index: 2, reason: models.DispatchQuota, scores: []float64{math.NaN(), math.NaN(), 45}, skips: []string{models.DispatchUnavailable, models.DispatchQuota, ""}},
		{name: "every usable over pace: the first usable",
			in:    []models.ScoreInput{c(0, false, models.CandidateHeadroom{}, none), c(1, true, known(0), none), c(2, true, known(0), none)},
			index: 1, reason: models.DispatchOverPace, scores: []float64{math.NaN(), math.NaN(), math.NaN()}, skips: []string{models.DispatchUnavailable, models.DispatchQuota, models.DispatchQuota}},
		{name: "none usable",
			in:    []models.ScoreInput{c(0, false, models.CandidateHeadroom{}, none)},
			index: -1, reason: models.DispatchUnavailable, scores: []float64{math.NaN()}, skips: []string{models.DispatchUnavailable}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := models.ScoreCandidates(tc.in, tc.prior, models.CandidatePolicyPace)
			if got.Index != tc.index || got.Reason != tc.reason {
				t.Fatalf("chose %d (%s), want %d (%s): %+v", got.Index, got.Reason, tc.index, tc.reason, got.Scores)
			}
			for i, line := range got.Scores {
				if line.Skip != tc.skips[i] {
					t.Errorf("candidate %d skip %q, want %q", i, line.Skip, tc.skips[i])
				}
				want := tc.scores[i]
				switch {
				case math.IsNaN(want) && line.Score != nil:
					t.Errorf("candidate %d scored %v, want none", i, *line.Score)
				case !math.IsNaN(want) && (line.Score == nil || math.Abs(*line.Score-want) > 0.011):
					t.Errorf("candidate %d score %v, want %v", i, line.Score, want)
				}
			}
		})
	}
}

func TestTierStatsOf(t *testing.T) {
	samples := []db.ModelRoutingSample{
		{Tier: "dev", Launcher: "a", Model: "m", ActualMinutes: 10, FirstPass: true},
		{Tier: "dev", Launcher: "a", Model: "m", ActualMinutes: 30, FirstPass: false},
		{Tier: "dev", Launcher: "a", Model: "m", ActualMinutes: 20, FirstPass: true},
		{Tier: "dev", Launcher: "b", Model: "m", ActualMinutes: 40, FirstPass: true},
		{Tier: "dev", Launcher: "b", Model: "m", ActualMinutes: 0, FirstPass: true}, // no duration: not a sample
	}
	got := models.TierStatsOf(samples)
	a := got.By[models.CandidateStatsKey{Launcher: "a", Model: "m"}]
	if a.N != 3 || a.MinutesP50 != 20 || math.Abs(a.FirstPass-2.0/3) > 1e-9 {
		t.Fatalf("a = %+v", a)
	}
	if b := got.By[models.CandidateStatsKey{Launcher: "b", Model: "m"}]; b.N != 1 || b.MinutesP50 != 40 || b.FirstPass != 1 {
		t.Fatalf("b = %+v", b)
	}
	if got.Prior.N != 4 || got.Prior.MinutesP50 != 25 || got.Prior.FirstPass != 0.75 {
		t.Fatalf("prior = %+v", got.Prior)
	}
	if empty := models.TierStatsOf(nil); empty.Prior.N != 0 || len(empty.By) != 0 {
		t.Fatalf("empty = %+v", empty)
	}
}

// fakeRoutingStore answers ModelRoutingSamples for candidateTierStats.
type fakeRoutingStore struct {
	Store
	samples []db.ModelRoutingSample
	err     error
	asked   string
	since   time.Time
}

func (f *fakeRoutingStore) ModelRoutingSamples(_ context.Context, tier string, since, _ time.Time, _ int) ([]db.ModelRoutingSample, error) {
	f.asked, f.since = tier, since
	return f.samples, f.err
}

func TestCandidateTierStatsReadsFourteenDays(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	store := &fakeRoutingStore{samples: []db.ModelRoutingSample{{Tier: "dev", Launcher: "a", Model: "m", ActualMinutes: 12, FirstPass: true}}}
	s := withKnowledge(&Service{logf: func(string, ...any) {}})
	s.setStore(func() Store { return store })
	got := s.models().CandidateTierStats(context.Background(), "dev", now)
	if store.asked != "dev" || !store.since.Equal(now.AddDate(0, 0, -14)) {
		t.Fatalf("asked %q since %v", store.asked, store.since)
	}
	if got.By[models.CandidateStatsKey{Launcher: "a", Model: "m"}].N != 1 || got.Prior.MinutesP50 != 12 {
		t.Fatalf("stats = %+v", got)
	}
	store.err = errors.New("down")
	if got := s.models().CandidateTierStats(context.Background(), "dev", now); got.Prior.N != 0 {
		t.Fatalf("a failed read is no data, got %+v", got)
	}
	emptySvc := withKnowledge(&Service{})
	emptySvc.setStore(func() Store { return nil })
	if got := emptySvc.models().CandidateTierStats(context.Background(), "dev", now); got.Prior.N != 0 {
		t.Fatalf("no store is no data, got %+v", got)
	}
}
