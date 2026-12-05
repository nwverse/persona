//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func policyTier(policy string) models.ModelTier {
	return models.ModelTier{
		Launcher:        "claude",
		Model:           "m0",
		Description:     "Development",
		CandidatePolicy: policy,
		Candidates: []models.TierCandidate{
			{Launcher: "claude", Model: "m0"},
			{Launcher: "codex", Model: "m1"},
		},
	}
}

func policyService(t *testing.T) (*Service, *fleetDevs, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "codex"}}
	s := newTestService(t, f)
	now := time.Now().UTC()
	d := newFleetDevs()
	d.accounts = []proto.UsageAccount{{
		ID: "claude-policy", Provider: "claude", SampledAt: now,
		Windows: []proto.UsageWindow{
			paceAt(now, "5h", 300, time.Hour, 5, ""),
			paceAt(now, "7d", 10080, 4*24*time.Hour, 55, ""),
		},
	}}
	s.devs = d
	s.models().RecordHealth(context.Background(), "server", "claude", models.HealthResult{Ok: true, Agent: "claude", Source: models.HealthSourceCheck})
	s.models().RecordHealth(context.Background(), "server", "codex", models.HealthResult{Ok: true, Agent: "codex", Source: models.HealthSourceCheck})
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{
		"ordered": policyTier(models.CandidatePolicyOrdered),
		"pace":    policyTier(""),
	}, nil)
	return s, d, f
}

func TestCandidatePolicyCanonicalAndSerialized(t *testing.T) {
	for _, c := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "", true},
		{"pace", "", true},
		{" pace ", "", true},
		{"ordered", models.CandidatePolicyOrdered, true},
		{" ordered ", models.CandidatePolicyOrdered, true},
		{"fastest", "", false},
	} {
		got, ok := assistantwire.CanonicalCandidatePolicy(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("CanonicalCandidatePolicy(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	raw, err := json.Marshal(models.ModelTier{Launcher: "claude"})
	if err != nil || strings.Contains(string(raw), "candidate_policy") {
		t.Fatalf("default tier serialization changed: %s (%v)", raw, err)
	}
	raw, err = json.Marshal(policyTier(models.CandidatePolicyOrdered))
	if err != nil || !strings.Contains(string(raw), `"candidate_policy":"ordered"`) {
		t.Fatalf("ordered tier serialization: %s (%v)", raw, err)
	}
	pace := policyTier(models.CandidatePolicyPace)
	pace.Normalize()
	if pace.CandidatePolicy != "" {
		t.Fatalf("pace was not canonicalized to the default: %+v", pace)
	}
}

func TestOrderedHeadroomUsesRemainingReserveNotLinearPace(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	account := proto.UsageAccount{
		ID: "a", Provider: "claude", SampledAt: now,
		Windows: []proto.UsageWindow{
			paceAt(now, "5h", 300, time.Hour, 5, ""),
			paceAt(now, "7d", 10080, 4*24*time.Hour, 55, ""),
		},
	}
	pace := models.HeadroomOfFor([]proto.UsageAccount{account}, "claude", "", now, models.CandidatePolicyPace)
	if !pace.Known || pace.H != 0 || pace.RecoversAt == nil {
		t.Fatalf("pace headroom = %+v, want known zero with a recovery time", pace)
	}
	ordered := models.HeadroomOfFor([]proto.UsageAccount{account}, "claude", "", now, models.CandidatePolicyOrdered)
	if !ordered.Known || math.Abs(ordered.H-0.35) > 1e-9 || ordered.RecoversAt != nil {
		t.Fatalf("ordered headroom = %+v, want 35 points from the weekly reserve", ordered)
	}
}

func TestOrderedWindowReserveAndExhaustion(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	reset := func(w proto.UsageWindow) time.Time { return *w.ResetsAt }
	for _, c := range []struct {
		name string
		w    proto.UsageWindow
		pp   float64
		ok   bool
	}{
		{name: "short below reserve", w: paceAt(now, "5h", 300, time.Hour, 80, ""), pp: 5, ok: true},
		{name: "short at reserve", w: paceAt(now, "5h", 300, time.Hour, 85, ""), ok: true},
		{name: "short exhausted", w: paceAt(now, "5h", 300, time.Hour, 95, ""), pp: -10, ok: true},
		{name: "weekly at reserve", w: paceAt(now, "7d", 10080, 4*24*time.Hour, 90, ""), ok: true},
		{name: "unused short without reset", w: proto.UsageWindow{Label: "5h", WindowMinutes: 300}, pp: 85, ok: true},
		{name: "unused weekly without reset", w: proto.UsageWindow{Label: "7d", WindowMinutes: 10080}, pp: 90, ok: true},
		{name: "used without reset stays unknown", w: proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			pp, at, ok := models.WindowHeadroomFor(c.w, now, models.CandidatePolicyOrdered)
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v", ok, c.ok)
			}
			if !ok {
				return
			}
			if math.Abs(pp-c.pp) > 1e-9 {
				t.Fatalf("headroom = %v, want %v", pp, c.pp)
			}
			if c.w.ResetsAt == nil {
				if !at.Equal(now) {
					t.Fatalf("unused window recovery = %v, want now", at)
				}
			} else if pp <= 0 && !at.Equal(reset(c.w)) {
				t.Fatalf("exhausted window recovery = %v, want reset %v", at, reset(c.w))
			}
		})
	}
	stale := proto.UsageAccount{ID: "stale", Provider: "claude", Stale: true, Windows: []proto.UsageWindow{
		paceAt(now, "5h", 300, time.Hour, 0, ""),
	}}
	if got := models.HeadroomOfFor([]proto.UsageAccount{stale}, "claude", "", now, models.CandidatePolicyOrdered); got.Known || !got.Stale {
		t.Fatalf("stale ordered quota = %+v, want unknown and stale", got)
	}
}

func TestOrderedScoreKeepsDeclaredOrder(t *testing.T) {
	known := func(h float64) models.CandidateHeadroom {
		return models.CandidateHeadroom{Known: true, H: h, Percent: h * 100}
	}
	slow := models.CandidateStats{N: 10, MinutesP50: 30, FirstPass: 0.5}
	fast := models.CandidateStats{N: 10, MinutesP50: 10, FirstPass: 1}
	in := []models.ScoreInput{
		{Index: 0, Launcher: "claude", Model: "m0", Usable: true, Headroom: known(0.35), Stats: slow},
		{Index: 1, Launcher: "codex", Model: "m1", Usable: true, Stats: fast},
	}
	if got := models.ScoreCandidates(in, models.CandidateStats{}, models.CandidatePolicyPace); got.Index != 1 {
		t.Fatalf("pace chose %d, want the better score at 1: %+v", got.Index, got.Scores)
	}
	got := models.ScoreCandidates(in, models.CandidateStats{}, models.CandidatePolicyOrdered)
	if got.Index != 0 || got.Reason != models.DispatchFirst {
		t.Fatalf("ordered chose %d (%s), want candidate 0 first: %+v", got.Index, got.Reason, got.Scores)
	}

	in[0].Headroom = known(0)
	if got := models.ScoreCandidates(in, models.CandidateStats{}, models.CandidatePolicyOrdered); got.Index != 1 || got.Reason != models.DispatchQuota {
		t.Fatalf("reserve exhaustion chose %d (%s), want 1 (quota): %+v", got.Index, got.Reason, got.Scores)
	}
	in[0].Usable = false
	if got := models.ScoreCandidates(in, models.CandidateStats{}, models.CandidatePolicyOrdered); got.Index != 1 || got.Reason != models.DispatchUnavailable {
		t.Fatalf("unavailable candidate chose %d (%s), want 1 (unavailable): %+v", got.Index, got.Reason, got.Scores)
	}
	in[0].Usable, in[0].Headroom = true, models.CandidateHeadroom{}
	if got := models.ScoreCandidates(in, models.CandidateStats{}, models.CandidatePolicyOrdered); got.Index != 0 || got.Reason != models.DispatchFirst {
		t.Fatalf("unknown quota excluded candidate 0: %d (%s): %+v", got.Index, got.Reason, got.Scores)
	}
	in[0].Headroom, in[1].Headroom = known(0), known(0)
	if got := models.ScoreCandidates(in, models.CandidateStats{}, models.CandidatePolicyOrdered); got.Index != 0 || got.Reason != models.DispatchOverPace {
		t.Fatalf("all candidates exhausted chose %d (%s), want the first usable over pace: %+v", got.Index, got.Reason, got.Scores)
	}
}

func TestOrderedTierPickAndRoutingRecords(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := context.Background()
	pick, err := s.models().PickTierCandidate(ctx, "ordered", models.TierFacts{Machine: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 0 || pick.Reason != models.DispatchFirst || pick.Policy != models.CandidatePolicyOrdered ||
		len(pick.Scores) != 2 || math.Abs(pick.Scores[0].Headroom.Percent-35) > 1e-9 {
		t.Fatalf("ordered pick = %+v", pick)
	}
	dispatch := pick.Dispatch()
	if dispatch.Args["policy"] != models.CandidatePolicyOrdered {
		t.Fatalf("dispatch args = %+v, want policy ordered", dispatch.Args)
	}
	var detail models.ModelRoutingDetail
	if err := json.Unmarshal(models.ModelRoutingOf(pick, "server").Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Policy != models.CandidatePolicyOrdered {
		t.Fatalf("model_routing detail policy = %q, want ordered", detail.Policy)
	}

	view, err := s.models().ModelProfileCandidates(ctx, "economy")
	if err != nil {
		t.Fatal(err)
	}
	ordered, pace := view.Tiers["ordered"], view.Tiers["pace"]
	if len(ordered) != 2 || len(pace) != 2 {
		t.Fatalf("candidate view: ordered=%+v pace=%+v", ordered, pace)
	}
	if math.Abs(ordered[0].Headroom.Percent-35) > 1e-9 || !ordered[0].Headroom.Known || ordered[0].Headroom.RecoversAt != nil {
		t.Fatalf("ordered candidate status = %+v", ordered[0])
	}
	if !pace[0].Headroom.Known || pace[0].Headroom.Percent != 0 || pace[0].Headroom.RecoversAt == nil {
		t.Fatalf("pace candidate status = %+v", pace[0])
	}
}

func TestOrderedTierPickSkipsUnhealthyAndCoolingCandidates(t *testing.T) {
	t.Run("unhealthy", func(t *testing.T) {
		s, _, _ := policyService(t)
		ctx := context.Background()
		s.models().RecordHealth(ctx, "server", "claude", models.HealthResult{Err: "401 invalid key", Source: models.HealthSourceCheck})
		pick, err := s.models().PickTierCandidate(ctx, "ordered", models.TierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Candidate != 1 || pick.Reason != models.DispatchUnavailable {
			t.Fatalf("unhealthy candidate pick = %+v, want candidate 1 unavailable", pick)
		}
	})

	t.Run("gateway pool cooling down", func(t *testing.T) {
		s, d, f := policyService(t)
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "gw-claude"})
		now := time.Now().UTC()
		cool := now.Add(30 * time.Minute)
		d.gateways = proto.GatewayAccounts{Accounts: []proto.GatewayAccount{{
			Source: "pool-a", AccountID: "1", Provider: "claude", Status: "cooldown", CooldownUntil: &cool,
		}}}
		withLauncherGroups(s, models.LauncherGroup{Name: "gateway", Launchers: []string{"gw-claude"}, Cap: 2,
			QuotaPool: &models.GatewayQuotaPool{Source: "pool-a", Provider: "claude"}})
		putTierProfiles(t, s, "economy", map[string]models.ModelTier{"ordered": {
			Launcher: "gw-claude", Model: "m0", CandidatePolicy: models.CandidatePolicyOrdered,
			Candidates: []models.TierCandidate{{Launcher: "gw-claude", Model: "m0"}, {Launcher: "codex", Model: "m1"}},
		}}, nil)
		pick, err := s.models().PickTierCandidate(context.Background(), "ordered", models.TierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Candidate != 1 || pick.Reason != models.DispatchQuota || len(pick.Scores) != 2 ||
			pick.Scores[0].Headroom.H != 0 || pick.Scores[0].Headroom.RecoversAt == nil {
			t.Fatalf("cooling pool pick = %+v, want candidate 1 quota", pick)
		}
	})
}

func TestOrderedContinuationKeepsTheReserveCandidate(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := context.Background()
	keep := func(tier string) *models.TierKeep {
		return &models.TierKeep{Prev: models.TaskDispatch{Tier: tier, Candidate: 0, Of: 2, Launcher: "claude", Model: "m0", Reason: models.DispatchFirst}}
	}
	ordered, err := s.models().PickTierCandidate(ctx, "ordered", models.TierFacts{Machine: "server", Keep: keep("ordered")})
	if err != nil {
		t.Fatal(err)
	}
	if ordered.Candidate != 0 || ordered.Reason != models.DispatchKept {
		t.Fatalf("ordered continuation = %+v, want candidate 0 kept", ordered)
	}
	pace, err := s.models().PickTierCandidate(ctx, "pace", models.TierFacts{Machine: "server", Keep: keep("pace")})
	if err != nil {
		t.Fatal(err)
	}
	if pace.Candidate != 1 || pace.Reason != models.DispatchSwitched || pace.Args["rule"] != models.SwitchQuota {
		t.Fatalf("pace continuation = %+v, want candidate 1 switched for quota", pace)
	}
}

func TestOrderedProfileTrialRecordsPolicy(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := context.Background()
	ordered := policyTier(models.CandidatePolicyOrdered)
	ps := models.ModelProfiles{Revision: 2, Profiles: []models.ModelProfile{
		{ID: "active", Name: "Active", Tiers: map[string]models.ModelTier{"dev": {Launcher: "claude", Model: "m0"}}},
		{ID: "trial", Name: "Trial", Tiers: map[string]models.ModelTier{"dev": ordered}},
	}}
	if err := s.store().PutSetting(ctx, models.ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	active := db.ModelRoutingRow{ProfileID: "active", Tier: "dev", At: time.Now().UTC(), Detail: json.RawMessage(`{"machine":"server"}`)}
	s.models().RecordTrialRoutings(ctx, active)
	rows := s.store().(*memStore).ModelRoutings()
	if len(rows) != 1 || rows[0].ProfileID != "trial" || rows[0].Candidate != 0 {
		t.Fatalf("trial rows = %+v", rows)
	}
	var detail models.ModelRoutingDetail
	if err := json.Unmarshal(rows[0].Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Policy != models.CandidatePolicyOrdered {
		t.Fatalf("trial detail policy = %q, want ordered", detail.Policy)
	}
}

func TestCandidatePolicyPutPreservesOmissionAndResetsExplicitly(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	storeProfiles(t, st, models.ModelProfile{ID: "custom", Name: "Custom", Tiers: map[string]models.ModelTier{"dev": {
		Launcher: "claude", Model: "m0", Description: "Development", CandidatePolicy: models.CandidatePolicyOrdered,
		Candidates: []models.TierCandidate{{Launcher: "claude", Model: "m0"}, {Launcher: "codex", Model: "m1"}},
	}}})
	read := func() (models.ModelTier, int64) {
		t.Helper()
		ps, _, err := s.models().ReadModelProfiles(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(ps.Profiles) != 1 {
			t.Fatalf("profiles = %+v", ps.Profiles)
		}
		return ps.Profiles[0].Tiers["dev"], ps.Revision
	}
	put := func(body string, status int) {
		t.Helper()
		r := request(s, http.MethodPut, "/api/v1/model-profiles/custom", body)
		if r.Code != status {
			t.Fatalf("PUT = %d, want %d: %s", r.Code, status, r.Body.String())
		}
	}

	tier, revision := read()
	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"dev":{"launcher":"claude","model":"m2","description":"Development"}}}`, revision), http.StatusOK)
	tier, revision = read()
	if tier.CandidatePolicy != models.CandidatePolicyOrdered || tier.Model != "m2" || len(tier.Candidates) != 2 || tier.Candidates[0].Model != "m2" {
		t.Fatalf("older flat PUT lost hidden candidates or policy: %+v", tier)
	}

	// The older flat-shape rename path preserves the same hidden field.
	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"coding":{"launcher":"claude","model":"m2","description":"Development"}}}`, revision), http.StatusOK)
	all, _, err := s.models().ReadModelProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	renamed, ok := all.Profiles[0].Tiers["coding"]
	if !ok || renamed.CandidatePolicy != models.CandidatePolicyOrdered || len(renamed.Candidates) != 2 {
		t.Fatalf("rename lost policy or candidates: %+v", all.Profiles[0].Tiers)
	}
	revision = all.Revision

	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"coding":{"launcher":"claude","model":"m2","description":"Development","candidate_policy":"pace"}}}`, revision), http.StatusOK)
	all, _, err = s.models().ReadModelProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if all.Profiles[0].Tiers["coding"].CandidatePolicy != "" {
		t.Fatalf("explicit pace was not canonicalized: %+v", all.Profiles[0].Tiers["coding"])
	}
	revision = all.Revision

	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"coding":{"launcher":"claude","model":"m2","description":"Development","candidate_policy":"ordered"}}}`, revision), http.StatusOK)
	all, _, err = s.models().ReadModelProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	revision = all.Revision
	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"coding":{"launcher":"claude","model":"m2","description":"Development","candidate_policy":""}}}`, revision), http.StatusOK)
	all, _, err = s.models().ReadModelProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if all.Profiles[0].Tiers["coding"].CandidatePolicy != "" {
		t.Fatalf("explicit empty policy was not a reset: %+v", all.Profiles[0].Tiers["coding"])
	}

	before, puts := profileStoreSnapshot(st.memStore)
	bad := fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"coding":{"launcher":"claude","model":"m2","description":"Development","candidate_policy":"fastest"}}}`, all.Revision)
	if r := request(s, http.MethodPut, "/api/v1/model-profiles/custom", bad); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid policy = %d, want 400: %s", r.Code, r.Body.String())
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
}

func TestCandidatePolicyInvalidPutIsLocalized(t *testing.T) {
	s, _, st := modelService(t)
	storeProfiles(t, st, models.ModelProfile{ID: "custom", Name: "Custom", Tiers: map[string]models.ModelTier{"dev": {Launcher: "claude"}}})
	revision := profilesOf(t, s).Revision
	for _, lang := range i18n.Langs {
		body := fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"dev":{"launcher":"claude","candidate_policy":"fastest"}}}`, revision)
		res, err := serveHTTP(context.Background(), s, assistantwire.HTTPRequest{
			Method: http.MethodPut,
			Path:   "/api/v1/model-profiles/custom",
			Header: map[string][]string{
				RoleHeader:        {"full"},
				"Accept-Language": {string(lang)},
			},
			Body: []byte(body),
		}, s.lang)
		if err != nil {
			t.Fatal(err)
		}
		want := i18n.T(lang, "assistant-model_profiles.err_tier_candidate_policy", i18n.Args{"tier": "dev", "policy": "fastest"})
		if res.Status != http.StatusBadRequest || !strings.Contains(string(res.Body), want) {
			t.Fatalf("%s: %d %s, want %q", lang, res.Status, res.Body, want)
		}
	}
}

func TestCandidatePolicyPersonaSettings(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := context.Background()
	if _, err := s.setModelTiers(ctx, json.RawMessage(`{"tier":"ordered","candidate_policy":"fastest","profiles":["economy"]}`)); err == nil {
		t.Fatal("invalid candidate policy was accepted")
	}
	change, err := s.setModelTiers(ctx, json.RawMessage(`{"tier":"pace","candidate_policy":"ordered","profiles":["economy"]}`))
	if err != nil {
		t.Fatal(err)
	}
	after := change.profileAfter["economy"].Tiers["pace"]
	if after.CandidatePolicy != models.CandidatePolicyOrdered || !strings.Contains(change.cardText(i18n.En), i18n.T(i18n.En, "assistant-model_profiles.candidate_policy_ordered")) {
		t.Fatalf("persona_settings proposal = %+v, card %q", after, change.cardText(i18n.En))
	}
	reset, err := s.setModelTiers(ctx, json.RawMessage(`{"tier":"ordered","candidate_policy":"pace","profiles":["economy"]}`))
	if err != nil || reset.profileAfter["economy"].Tiers["ordered"].CandidatePolicy != "" {
		t.Fatalf("persona_settings pace reset = %+v (%v)", reset, err)
	}
	out, err := s.getModelTiers(ctx)
	if err != nil || !strings.Contains(out, "[ordered candidates]") {
		t.Fatalf("get tiers = %q (%v)", out, err)
	}
}

func TestOrderedCandidatePolicyConcurrentPicks(t *testing.T) {
	s, _, _ := policyService(t)
	const workers = 32
	errs := make(chan string, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pick, err := s.models().PickTierCandidate(context.Background(), "ordered", models.TierFacts{Machine: "server"})
			if err != nil {
				errs <- err.Error()
				return
			}
			if pick.Candidate != 0 || pick.Reason != models.DispatchFirst || pick.Policy != models.CandidatePolicyOrdered {
				errs <- fmt.Sprintf("pick = %+v", pick)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
