package models

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

// A start with the previous Agent's dispatch keeps that candidate while it is listed, present and healthy; a clear
// problem (two rework rounds, three failed starts in a row) re-picks among the others with the rule named; a candidate
// gone from the list, another tier, or one this computer cannot run now leaves the usual choice (#14701).
func TestTierPickKeepsThePreviousCandidate(t *testing.T) {
	s, _ := pickerService(t, map[string]models.ModelTier{
		"dev":   {Launcher: "fast", Model: "m1", Candidates: []models.TierCandidate{{Launcher: "fast", Model: "m1"}, {Launcher: "claude", Model: "m2"}}, Aliases: []string{"standard"}},
		"gone":  {Launcher: "missing", Model: "m0", Candidates: []models.TierCandidate{{Launcher: "missing", Model: "m0"}, {Launcher: "fast", Model: "m1"}}},
		"one":   {Launcher: "claude", Model: "m2"},
		"other": {Launcher: "claude", Model: "m3"},
	})
	ctx := context.Background()
	prev := func(tier string, i int, launcher, model string) models.TaskDispatch {
		return models.TaskDispatch{Tier: tier, Candidate: i, Of: 2, Launcher: launcher, Model: model, Reason: "first"}
	}
	cases := []struct {
		name      string
		tier      string
		keep      *models.TierKeep
		candidate int
		reason    string
		rule      string
	}{
		{name: "no previous dispatch: the usual choice", tier: "dev", candidate: 0, reason: models.DispatchFirst},
		{name: "kept", tier: "dev", keep: &models.TierKeep{Prev: prev("dev", 1, "claude", "m2")}, candidate: 1, reason: models.DispatchKept},
		{name: "kept where the list moved it", tier: "dev", keep: &models.TierKeep{Prev: prev("dev", 0, "claude", "m2")}, candidate: 1, reason: models.DispatchKept},
		{name: "kept under an alias of the tier", tier: "dev", keep: &models.TierKeep{Prev: prev("standard", 1, "claude", "m2")}, candidate: 1, reason: models.DispatchKept},
		{name: "no longer listed: picked again", tier: "dev", keep: &models.TierKeep{Prev: prev("dev", 1, "claude", "m9")}, candidate: 0, reason: models.DispatchFirst},
		{name: "another tier's dispatch is not this one's", tier: "dev", keep: &models.TierKeep{Prev: prev("other", 0, "claude", "m2")}, candidate: 0, reason: models.DispatchFirst},
		{name: "not on this computer: picked again", tier: "gone", keep: &models.TierKeep{Prev: prev("gone", 0, "missing", "m0")}, candidate: 1, reason: models.DispatchUnavailable},
		{name: "one rework keeps", tier: "dev", keep: &models.TierKeep{Prev: prev("dev", 1, "claude", "m2"), Rework: 1}, candidate: 1, reason: models.DispatchKept},
		{name: "two reworks switch", tier: "dev", keep: &models.TierKeep{Prev: prev("dev", 1, "claude", "m2"), Rework: 2}, candidate: 0, reason: models.DispatchSwitched, rule: models.SwitchRework},
		{name: "three failed starts switch", tier: "dev", keep: &models.TierKeep{Prev: func() models.TaskDispatch { d := prev("dev", 0, "fast", "m1"); d.Failed = 3; return d }()},
			candidate: 1, reason: models.DispatchSwitched, rule: models.SwitchFailing},
		{name: "one candidate is kept", tier: "one", keep: &models.TierKeep{Prev: prev("one", 0, "claude", "m2")}, candidate: 0, reason: models.DispatchKept},
		{name: "one candidate stays despite a rule", tier: "one", keep: &models.TierKeep{Prev: prev("one", 0, "claude", "m2"), Rework: 3}, candidate: 0, reason: models.DispatchKept, rule: models.SwitchRework},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pick, err := s.models().PickTierCandidate(ctx, c.tier, models.TierFacts{Machine: "server", Keep: c.keep})
			if err != nil {
				t.Fatal(err)
			}
			if pick.Candidate != c.candidate || pick.Reason != c.reason {
				t.Fatalf("picked %d (%s), want %d (%s): %+v", pick.Candidate, pick.Reason, c.candidate, c.reason, pick)
			}
			if got, _ := pick.Args["rule"].(string); got != c.rule {
				t.Fatalf("rule %q, want %q (%v)", got, c.rule, pick.Args)
			}
			d := pick.Dispatch()
			if c.reason == models.DispatchKept || c.reason == models.DispatchSwitched {
				if _, ok := d.Args["from"]; !ok {
					t.Fatalf("a %s dispatch does not say where from: %+v", c.reason, d)
				}
			}
		})
	}
}

// Several candidates: the scorer chooses and its lines (score, headroom, efficiency) go to the model_routing detail;
// with no data the first usable candidate wins, as without scoring.
func TestScoredPickRecordsItsDetail(t *testing.T) {
	s, _ := pickerService(t, map[string]models.ModelTier{
		"dev": {Launcher: "fast", Model: "m1", Candidates: []models.TierCandidate{{Launcher: "fast", Model: "m1"}, {Launcher: "claude", Model: "m2"}}},
	})
	pick, err := s.models().PickTierCandidate(context.Background(), "dev", models.TierFacts{Machine: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 0 || pick.Reason != models.DispatchFirst || len(pick.Scores) != 2 || pick.Scores[0].Score == nil || pick.Scores[1].Score == nil {
		t.Fatalf("pick: %+v", pick)
	}
	var detail models.ModelRoutingDetail
	if err := json.Unmarshal(models.ModelRoutingOf(pick, "server").Detail, &detail); err != nil || len(detail.Scores) != 2 || detail.Scores[1].Launcher != "claude" {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	// A score that differs lands on the plan card with the candidates' lines.
	pick.Candidate, pick.Reason = 1, models.DispatchScore
	if d := pick.Dispatch(); d.Reason != models.DispatchScore || d.Args["candidates"] == nil {
		t.Fatalf("dispatch: %+v", d)
	}
}
