//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The usage-limit record's merge and clear rules (#9386, recordHealth). The first five are the counterexamples two
// adversarial reviews found in earlier fixes; the rest pin the rules that replace them.

func probeModel(params json.RawMessage) string {
	var p struct{ Model string }
	_ = json.Unmarshal(params, &p)
	return p.Model
}

// A limit recorded while a probe ran outlives that probe's pass.
func TestUsageLimitRuleNewerLimitOutlivesInFlightPass(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	oldReset, freshReset := time.Now().Add(time.Hour), time.Now().Add(7*24*time.Hour)
	seedUsageLimit(t, s, "l4", "You've hit your weekly limit", &oldReset)
	entered, release := make(chan struct{}), make(chan struct{})
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
		close(entered)
		select {
		case <-release:
		case <-time.After(3 * time.Second):
			return nil, fmt.Errorf("probe barrier timed out")
		}
		return proto.LauncherCheck{OK: true, Model: "m"}, nil
	})
	answer := make(chan bool, 1)
	go func() {
		_, bad := s.models().LauncherUnusableNow(ctx, "l4", "work")
		answer <- bad
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the on-demand probe did not run")
	}
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your weekly limit", Kind: models.ErrKindUsageLimit, ResetsAt: &freshReset, Source: models.HealthSourceSession})
	close(release)
	select {
	case bad := <-answer:
		rec := healthState(s, "l4", "work")
		if !bad || rec.Kind != models.ErrKindUsageLimit || rec.ResetsAt == nil || !rec.ResetsAt.Equal(freshReset.UTC()) {
			t.Fatalf("an older pass erased a newer limit: bad=%v record=%+v", bad, rec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the probe's answer never came")
	}
}

// A failed probe that reports a later weekly reset keeps refusing after the old short window passes.
func TestUsageLimitRuleLaterResetOutlivesOldWindow(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		shortReset, weeklyReset := time.Now().Add(300*time.Millisecond), time.Now().UTC().Add(7*24*time.Hour).Truncate(time.Minute)
		seedUsageLimit(t, s, "l4", "You've hit your weekly limit", &shortReset)
		f.checks["l4/work"] = proto.LauncherCheck{Error: fmt.Sprintf("You've hit your weekly limit · resets %s (UTC)", weeklyReset.Format("Jan 2, 3:04pm"))}
		if _, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); !bad {
			t.Fatal("the weekly limit did not refuse the start")
		}
		<-time.After(time.Until(shortReset.Add(50 * time.Millisecond))) // the bubble's clock
		if r, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); !bad {
			t.Fatalf("the weekly limit was dropped at the old short reset: %+v", r)
		}
	})
}

// A limit with a known reset: quota that came back is found and cleared early; quota still used up keeps refusing.
func TestUsageLimitRuleKnownResetRecoversOrHolds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer proto.LauncherCheck
		bad    bool
	}{
		{"still used up", proto.LauncherCheck{Error: "You've hit your weekly limit"}, true},
		{"came back", proto.LauncherCheck{OK: true, Agent: "claude", Model: "m"}, false},
		{"no answer", proto.LauncherCheck{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHubOn(t, newStorelessService)
			reset := time.Now().In(time.FixedZone("offset", -7*60*60)).Add(7 * 24 * time.Hour)
			seedUsageLimit(t, s, "l4", "You've hit your weekly limit", &reset)
			f.checks["l4/work"] = tc.answer
			if _, bad := s.models().LauncherUnusableNow(context.Background(), "l4", "work"); bad != tc.bad || checkedCount(f, "l4/work") != 1 {
				t.Fatalf("bad=%v want %v, probes=%d", bad, tc.bad, checkedCount(f, "l4/work"))
			}
			if rec := healthState(s, "l4", "work"); !tc.bad && (rec.State != models.HealthOK || rec.ResetsAt != nil || rec.LimitModels != nil) {
				t.Fatalf("recovery left the limit: %+v", rec)
			}
		})
	}
}

// A limit whose reset is unknown is probed too, throttled: within the throttle no probe; after it, quota that came
// back clears it and quota still used up keeps refusing.
func TestUsageLimitRuleUnknownResetIsRechecked(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer proto.LauncherCheck
		bad    bool
	}{
		{"still used up", proto.LauncherCheck{Error: "usage limit reached"}, true},
		{"came back", proto.LauncherCheck{OK: true, Model: "m"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHubOn(t, newStorelessService)
			ctx := context.Background()
			s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "usage limit reached", Source: models.HealthSourceCheck})
			f.checks["l4/work"] = tc.answer
			if _, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); !bad || checkedCount(f, "l4/work") != 0 {
				t.Fatalf("fresh evidence: bad=%v probes=%d, want refused without a probe", bad, checkedCount(f, "l4/work"))
			}
			expireRecheckThrottle(s, "l4")
			if _, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); bad != tc.bad || checkedCount(f, "l4/work") != 1 {
				t.Fatalf("after the throttle: bad=%v want %v, probes=%d", bad, tc.bad, checkedCount(f, "l4/work"))
			}
			if _, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); bad != tc.bad || checkedCount(f, "l4/work") != 1 {
				t.Fatalf("right after a probe: bad=%v probes=%d, want no second probe", bad, checkedCount(f, "l4/work"))
			}
		})
	}
}

// Two families used up, each with its own reset (Sonnet's unknown, so the limit's is too): a pass of one clears only
// that one, and the next probe asks the other.
func TestUsageLimitRulePassClearsOnlyItsFamily(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	reset := time.Now().Add(7 * 24 * time.Hour)
	seedUsageLimit(t, s, "l4", "You've hit your Opus limit", &reset)
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Sonnet limit", Kind: models.ErrKindUsageLimit, Source: models.HealthSourceSession})
	if rec := healthState(s, "l4", "work"); !slices.Equal(rec.LimitFamilies(), []string{"opus", "sonnet"}) || rec.ResetsAt != nil || !rec.LimitResets["opus"].Equal(reset) {
		t.Fatalf("second family did not add to the first: %+v", rec)
	}
	var asked []string
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, params json.RawMessage) (any, error) {
		m := probeModel(params)
		asked = append(asked, m)
		return proto.LauncherCheck{OK: true, Model: "claude-" + m + "-4"}, nil
	})
	expireRecheckThrottle(s, "l4")
	if _, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); !bad {
		t.Fatal("an Opus pass cleared the Sonnet limit too")
	}
	if rec := healthState(s, "l4", "work"); !slices.Equal(rec.LimitFamilies(), []string{"sonnet"}) || rec.ResetsAt != nil {
		t.Fatalf("after the Sonnet pass: %+v", rec)
	}
	expireRecheckThrottle(s, "l4")
	if _, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); bad {
		t.Fatal("a Sonnet pass left the limit")
	}
	if !slices.Equal(asked, []string{"opus", "sonnet"}) {
		t.Fatalf("probes asked %v", asked)
	}
}

// An older failure (a probe that started before the record changed) still adds a later reset and a family, and
// never shortens or narrows the limit; an older pass is dropped.
func TestUsageLimitRuleOlderResultOnlyAdds(t *testing.T) {
	s, _ := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	reset, later, earlier := time.Now().Add(time.Hour), time.Now().UTC().Add(48*time.Hour), time.Now().Add(time.Minute)
	seedUsageLimit(t, s, "l4", "You've hit your Opus limit", &reset)
	older := models.LauncherHealth{CheckedAt: time.Now().Add(-time.Hour)}
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your weekly limit", ResetsAt: &earlier, Source: models.HealthSourceCheck, Observed: &older})
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Ok: true, Model: "claude-opus-4", Source: models.HealthSourceCheck, Observed: &older})
	if rec := healthState(s, "l4", "work"); !rec.Unusable() || !rec.ResetsAt.Equal(reset.UTC()) || !slices.Equal(rec.LimitFamilies(), []string{"opus"}) {
		t.Fatalf("an older result took from the limit: %+v", rec)
	}
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Sonnet limit", ResetsAt: &later, Source: models.HealthSourceCheck, Observed: &older})
	if rec := healthState(s, "l4", "work"); !rec.ResetsAt.Equal(later) || !slices.Equal(rec.LimitFamilies(), []string{"opus", "sonnet"}) {
		t.Fatalf("an older failure's later reset and family were lost: %+v", rec)
	}
}

// A failure that did not reach the quota (a timeout) leaves the Opus limit, so a later Sonnet pass cannot admit Opus.
func TestUsageLimitRuleOtherFailureKeepsLimit(t *testing.T) {
	s, _ := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	reset := time.Now().Add(7 * 24 * time.Hour)
	seedUsageLimit(t, s, "l4", "You've hit your Opus limit", &reset)
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "context deadline exceeded", Source: models.HealthSourceCheck})
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Ok: true, Model: "claude-sonnet-4-5", Source: models.HealthSourceCheck})
	if rec := healthState(s, "l4", "work"); !rec.Unusable() || rec.Kind != models.ErrKindUsageLimit || !slices.Equal(rec.LimitFamilies(), []string{"opus"}) {
		t.Fatalf("a timeout erased the Opus limit: %+v", rec)
	}
}

// A record written before limit_models keeps its family from the error's words.
func TestUsageLimitRuleLegacyRecordKeepsFamily(t *testing.T) {
	s, _ := launcherHealthHubOn(t, newStorelessService)
	reset := time.Now().Add(time.Hour)
	seedUsageLimit(t, s, "l4", "You've hit your Opus limit", &reset)
	editHealth(s, "l4", "work", func(r *models.LauncherHealth) { r.LimitModels = nil })
	s.models().RecordHealth(context.Background(), "l4", "work", models.HealthResult{Ok: true, Model: "claude-sonnet-4-5", Source: models.HealthSourceCheck})
	if rec := healthState(s, "l4", "work"); !rec.Unusable() {
		t.Fatalf("a Sonnet pass cleared a legacy Opus record: %+v", rec)
	}
}

// An agent's turn that meets the Opus limit with a later reset is not "known already" for being before another
// family's reset: once Sonnet's pass clears Sonnet, Opus holds until its own new reset.
func TestUsageLimitRuleTurnLimitKeepsItsFamilysReset(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	soon, mid, week := time.Now().Add(time.Hour), time.Now().UTC().Add(72*time.Hour).Truncate(time.Second), time.Now().Add(7*24*time.Hour)
	seedUsageLimit(t, s, "l4", "You've hit your Opus limit", &soon)
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Sonnet limit", Kind: models.ErrKindUsageLimit, ResetsAt: &week, Source: models.HealthSourceSession})
	f.setSessions("l4", proto.Session{SessionID: "s1", Launcher: "work", Status: proto.StatusIdle, State: proto.StateUnread, UpdatedAt: time.Now(),
		TurnError: "You've hit your Opus limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &mid})
	s.models().LauncherLimitTurnEnded(ctx, "l4", "s1")
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Ok: true, Model: "claude-sonnet-4-5", Source: models.HealthSourceCheck})
	if rec := healthState(s, "l4", "work"); rec.ResetsAt == nil || !rec.ResetsAt.Equal(mid) || !slices.Equal(rec.LimitFamilies(), []string{"opus"}) {
		t.Fatalf("the turn's later Opus reset was dropped: %+v", rec)
	}
}

// limit_resets and the unknown resets survive a restart; rev does not, and a probe in the new process compares against
// the version it read there.
func TestUsageLimitRuleRestartKeepsFamilyResets(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	reset := time.Now().UTC().Add(7 * 24 * time.Hour)
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Opus limit", ResetsAt: &reset, Source: models.HealthSourceSession})
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Sonnet limit", Source: models.HealthSourceSession})
	restarted := reloadHealthService(t, s, f)
	loaded := healthState(restarted, "l4", "work")
	if loaded.Rev != 0 || !slices.Equal(loaded.LimitFamilies(), []string{"opus", "sonnet"}) || !loaded.LimitResets["opus"].Equal(reset) || loaded.ResetsAt != nil {
		t.Fatalf("reloaded: %+v", loaded)
	}
	partial := restarted.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Ok: true, Model: "claude-opus-4-1", Source: models.HealthSourceCheck, Observed: &loaded})
	if partial.Rev == 0 || !partial.Unusable() || !slices.Equal(partial.LimitFamilies(), []string{"sonnet"}) || partial.ResetsAt != nil {
		t.Fatalf("a current pass after the restart: %+v", partial)
	}
	if stale := restarted.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Ok: true, Model: "claude-sonnet-4-5", Source: models.HealthSourceCheck, Observed: &loaded}); !stale.Unusable() || stale.Rev != partial.Rev {
		t.Fatalf("a pass against the version before was taken: %+v", stale)
	}
}

// A record persisted with resets_at but no limit_resets (main's format: no limit_models either) keeps its reset for
// each family through a bare failure. The variant with limit_models was written only by this PR's first commit,
// never by main; the same rule reads it.
func TestUsageLimitRuleLegacyResetSurvivesBareFailure(t *testing.T) {
	for name, modelList := range map[string][]string{"main": nil, "first commit": {"opus"}} {
		t.Run(name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			ctx := context.Background()
			reset := time.Now().UTC().Add(7 * 24 * time.Hour)
			legacy := map[string]any{"machine": "l4", "launcher": "work", "state": models.HealthFailing, "kind": models.ErrKindUsageLimit,
				"error": "You've hit your Opus limit", "checked_at": time.Now().UTC().Add(-time.Minute), "source": models.HealthSourceSession, "resets_at": reset}
			if modelList != nil {
				legacy["limit_models"] = modelList
			}
			if err := s.store().PutSetting(ctx, models.LaunchersHealthKey, map[string]any{"records": []any{legacy}}); err != nil {
				t.Fatal(err)
			}
			reloaded := reloadHealthService(t, s, f)
			after := reloaded.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "usage limit reached", Source: models.HealthSourceCheck})
			editHealth(reloaded, "l4", "work", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-models.HealthStale - time.Minute) })
			if _, bad := reloaded.models().LauncherUnusable(ctx, "l4", "work"); after.ResetsAt == nil || !after.ResetsAt.Equal(reset) || !after.LimitResets["opus"].Equal(reset) || !bad {
				t.Fatalf("a bare failure dropped the persisted reset: %+v, still refused %v", after, bad)
			}
		})
	}
}

// A turn that repeats a family's known limit is nothing new, whatever another family's reset: it neither refreshes
// the evidence nor delays the next probe.
func TestUsageLimitRuleDuplicateTurnWithUnknownSibling(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Opus limit", ResetsAt: &reset, Source: models.HealthSourceSession})
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Sonnet limit", Source: models.HealthSourceSession})
	editHealth(s, "l4", "work", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-time.Minute) })
	before := healthState(s, "l4", "work")
	f.setSessions("l4", proto.Session{SessionID: "dup", Launcher: "work", Status: proto.StatusIdle, State: proto.StateUnread,
		UpdatedAt: time.Now().Add(-time.Minute), TurnError: "You've hit your Opus limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset})
	s.models().LauncherLimitTurnSettled(ctx, "l4", "dup")
	after := healthState(s, "l4", "work")
	f.checks["l4/work"] = proto.LauncherCheck{OK: true, Model: "claude-opus-4-1"}
	s.models().LauncherUnusableNow(ctx, "l4", "work")
	if after.Rev != before.Rev || !after.CheckedAt.Equal(before.CheckedAt) || checkedCount(f, "l4/work") != 1 {
		t.Fatalf("a repeated Opus turn refreshed the record (rev %d → %d) and held off the probe (%d probes)", before.Rev, after.Rev, checkedCount(f, "l4/work"))
	}
}

// The fold rows of the design table (docs/server/launcher-health.md, "Usage-limit record rules"), one case each.
func TestUsageLimitRuleFoldTable(t *testing.T) {
	now := time.Now().UTC()
	past, h1, d3 := now.Add(-time.Minute), now.Add(time.Hour), now.Add(72*time.Hour)
	at := func(t time.Time) *time.Time { return &t }
	type limit struct {
		families []string
		resets   map[string]time.Time
		agg      *time.Time
	}
	for _, tc := range []struct {
		name    string
		rec     models.LauncherHealth
		event   limit
		want    limit
		changed bool
	}{
		{"no family, later reset", models.LauncherHealth{ResetsAt: at(h1)}, limit{agg: at(d3)}, limit{agg: at(d3)}, true},
		{"no family, unknown learns reset", models.LauncherHealth{}, limit{agg: at(h1)}, limit{agg: at(h1)}, true},
		{"no family, unknown says nothing", models.LauncherHealth{ResetsAt: at(h1)}, limit{}, limit{agg: at(h1)}, false},
		{"bare later reset moves known resets only", models.LauncherHealth{LimitModels: []string{"opus", "sonnet"}, LimitResets: map[string]time.Time{"opus": h1}},
			limit{agg: at(d3)}, limit{[]string{"opus", "sonnet"}, map[string]time.Time{"opus": d3}, nil}, true},
		{"bare earlier reset says nothing", models.LauncherHealth{LimitModels: []string{"opus"}, LimitResets: map[string]time.Time{"opus": d3}, ResetsAt: at(d3)},
			limit{agg: at(h1)}, limit{[]string{"opus"}, map[string]time.Time{"opus": d3}, at(d3)}, false},
		{"bare unknown says nothing", models.LauncherHealth{LimitModels: []string{"opus"}, LimitResets: map[string]time.Time{"opus": d3}, ResetsAt: at(d3)},
			limit{}, limit{[]string{"opus"}, map[string]time.Time{"opus": d3}, at(d3)}, false},
		{"new family with unknown reset", models.LauncherHealth{LimitModels: []string{"opus"}, LimitResets: map[string]time.Time{"opus": h1}, ResetsAt: at(h1)},
			limit{families: []string{"sonnet"}}, limit{[]string{"opus", "sonnet"}, map[string]time.Time{"opus": h1}, nil}, true},
		{"own family, later reset", models.LauncherHealth{LimitModels: []string{"opus"}, LimitResets: map[string]time.Time{"opus": h1}, ResetsAt: at(h1)},
			limit{[]string{"opus"}, nil, at(d3)}, limit{[]string{"opus"}, map[string]time.Time{"opus": d3}, at(d3)}, true},
		{"own family, earlier reset", models.LauncherHealth{LimitModels: []string{"opus"}, LimitResets: map[string]time.Time{"opus": d3}, ResetsAt: at(d3)},
			limit{[]string{"opus"}, nil, at(h1)}, limit{[]string{"opus"}, map[string]time.Time{"opus": d3}, at(d3)}, false},
		{"own family, unknown reset", models.LauncherHealth{LimitModels: []string{"opus"}, LimitResets: map[string]time.Time{"opus": h1}, ResetsAt: at(h1)},
			limit{families: []string{"opus"}}, limit{[]string{"opus"}, map[string]time.Time{"opus": h1}, at(h1)}, false},
		{"unknown family learns its reset", models.LauncherHealth{LimitModels: []string{"opus", "sonnet"}, LimitResets: map[string]time.Time{"opus": h1}},
			limit{[]string{"sonnet"}, nil, at(d3)}, limit{[]string{"opus", "sonnet"}, map[string]time.Time{"opus": h1, "sonnet": d3}, at(d3)}, true},
		{"passed reset named again is a new limit", models.LauncherHealth{LimitModels: []string{"opus", "sonnet"}, LimitResets: map[string]time.Time{"opus": past}},
			limit{families: []string{"opus"}}, limit{[]string{"opus", "sonnet"}, nil, nil}, true},
		{"no-family limit named: its reset is a floor", models.LauncherHealth{ResetsAt: at(d3)},
			limit{[]string{"opus"}, nil, at(h1)}, limit{[]string{"opus"}, map[string]time.Time{"opus": d3}, at(d3)}, true},
		{"no-family limit named with unknown reset", models.LauncherHealth{ResetsAt: at(d3)},
			limit{families: []string{"opus"}}, limit{[]string{"opus"}, nil, nil}, true},
		{"main's format, nothing new", models.LauncherHealth{Error: "You've hit your Opus limit", ResetsAt: at(d3)},
			limit{[]string{"opus"}, nil, at(d3)}, limit{[]string{"opus"}, map[string]time.Time{"opus": d3}, at(d3)}, false},
		{"first commit's format, bare failure", models.LauncherHealth{LimitModels: []string{"opus"}, ResetsAt: at(d3)},
			limit{}, limit{[]string{"opus"}, map[string]time.Time{"opus": d3}, at(d3)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.rec
			rec.Kind = models.ErrKindUsageLimit
			changed := models.FoldLimit(&rec, tc.event.families, tc.event.agg)
			if changed != tc.changed || !slices.Equal(rec.LimitModels, tc.want.families) ||
				!maps.EqualFunc(rec.LimitResets, tc.want.resets, time.Time.Equal) || !models.SameReset(rec.ResetsAt, tc.want.agg) {
				t.Fatalf("changed=%v models=%v resets=%v reset=%v; want changed=%v %+v", changed, rec.LimitModels, rec.LimitResets, rec.ResetsAt, tc.changed, tc.want)
			}
		})
	}
}

// The event rows of the design table: what advances the record's rev and check time, and what is dropped.
func TestUsageLimitRuleEventRevisions(t *testing.T) {
	s, _ := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	reset := time.Now().Add(time.Hour)
	seedUsageLimit(t, s, "l4", "You've hit your Opus limit", &reset)
	step := func(name string, r models.HealthResult, advances, fresh bool) models.LauncherHealth {
		t.Helper()
		before := healthState(s, "l4", "work")
		after := s.models().RecordHealth(ctx, "l4", "work", r)
		if (after.Rev != before.Rev) != advances || !after.CheckedAt.Equal(before.CheckedAt) != fresh {
			t.Fatalf("%s: rev %d → %d, checked %v → %v; want advance=%v fresh=%v", name, before.Rev, after.Rev, before.CheckedAt, after.CheckedAt, advances, fresh)
		}
		return after
	}
	older := models.LauncherHealth{CheckedAt: time.Now().Add(-time.Hour)}
	step("older failure, nothing new", models.HealthResult{Err: "You've hit your Opus limit", Source: models.HealthSourceCheck, Observed: &older}, false, false)
	if r := step("older failure, new family", models.HealthResult{Err: "You've hit your Sonnet limit", Source: models.HealthSourceCheck, Observed: &older}, true, false); !slices.Equal(r.LimitFamilies(), []string{"opus", "sonnet"}) {
		t.Fatalf("older failure's family: %+v", r)
	}
	step("older pass", models.HealthResult{Ok: true, Model: "claude-opus-4", Source: models.HealthSourceCheck, Observed: &older}, false, false)
	step("timeout", models.HealthResult{Err: "context deadline exceeded", Source: models.HealthSourceCheck}, false, false)
	step("pass of no limited family", models.HealthResult{Ok: true, Model: "claude-haiku-4", Source: models.HealthSourceCheck}, false, false)
	step("current failure", models.HealthResult{Err: "You've hit your Opus limit", Source: models.HealthSourceCheck}, true, true)
	step("pass of one family", models.HealthResult{Ok: true, Model: "claude-opus-4", Source: models.HealthSourceCheck}, true, true)
	if r := step("pass of the last family", models.HealthResult{Ok: true, Model: "claude-sonnet-4-5", Source: models.HealthSourceCheck}, true, true); r.State != models.HealthOK || r.LimitModels != nil || r.LimitResets != nil || r.ResetsAt != nil {
		t.Fatalf("after the last family's pass: %+v", r)
	}
}

// A background task wakes the same Agent again and again, and each turn ends on the same limit: once recorded, a turn
// that adds nothing neither advances the record nor refreshes its evidence, so the next probe is not held off.
func TestUsageLimitRuleRepeatedUnknownResetTurn(t *testing.T) {
	for name, opus := range map[string]bool{"alone": false, "beside a known reset": true} {
		t.Run(name, func(t *testing.T) {
			s, f := launcherHealthHubOn(t, newStorelessService)
			ctx := context.Background()
			if opus {
				reset := time.Now().Add(time.Hour)
				seedUsageLimit(t, s, "l4", "You've hit your Opus limit", &reset)
			}
			f.setSessions("l4", familyLimitTurn("s1", "You've hit your Sonnet limit", time.Now().Add(-time.Minute), nil))
			s.models().LauncherLimitTurnSettled(ctx, "l4", "s1")
			first := healthState(s, "l4", "work")
			if !slices.Contains(first.LimitFamilies(), "sonnet") || !first.Unusable() {
				t.Fatalf("the first turn was not recorded: %+v", first)
			}
			for _, at := range []time.Time{time.Now().Add(-time.Minute), time.Now()} {
				f.setSessions("l4", familyLimitTurn("s1", "You've hit your Sonnet limit", at, nil))
				s.models().LauncherLimitTurnSettled(ctx, "l4", "s1")
			}
			if again := healthState(s, "l4", "work"); again.Rev != first.Rev || !again.CheckedAt.Equal(first.CheckedAt) {
				t.Fatalf("a repeated turn changed the record: rev %d → %d, checked %v → %v", first.Rev, again.Rev, first.CheckedAt, again.CheckedAt)
			}
			// Its evidence still from the first turn, the next start probes it at once.
			f.checks["l4/work"] = proto.LauncherCheck{Error: "You've hit your Sonnet limit"}
			if _, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); !bad || checkedCount(f, "l4/work") != 1 {
				t.Fatalf("after repeated turns: bad=%v probes=%d", bad, checkedCount(f, "l4/work"))
			}
		})
	}
}

// A turn's limit with no known reset counts from the turn's own time, not from when the hub read it: it holds until
// healthStale after the turn, and a turn older than that is not recorded. A reset further off than healthLimitMax is
// misread and counts as none; a turn's time ahead of the hub's clock counts as now.
func TestUsageLimitRuleUnknownResetTurnLifetime(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		now := time.Now()
		misread := now.Add(models.HealthLimitMax + 24*time.Hour)
		f.setSessions("l4",
			familyLimitTurn("fresh", "You've hit your Sonnet limit", now, nil),
			familyLimitTurn("old", "You've hit your Sonnet limit", now.Add(-models.HealthStale+time.Hour), nil),
			familyLimitTurn("stale", "You've hit your Sonnet limit", now.Add(-models.HealthStale-time.Minute), nil),
			familyLimitTurn("misread", "You've hit your Sonnet limit", now.Add(-models.HealthStale+2*time.Hour), &misread),
			familyLimitTurn("ahead", "You've hit your Sonnet limit", now.Add(time.Hour), nil))
		settle := func(sid string) models.LauncherHealth {
			t.Helper()
			target := s.models().ResolveHealthTarget(ctx, "l4", "work")
			s.models().HealthState().Mu.Lock()
			if r, _ := s.models().HealthState().RecordFor("l4", "work", target); r != nil {
				r.State = models.HealthOK // the limit before is over: the turn starts a record of its own
			}
			s.models().HealthState().Mu.Unlock()
			s.models().LauncherLimitTurnSettled(ctx, "l4", sid)
			return healthState(s, "l4", "work")
		}
		if r := settle("stale"); r.State != "" {
			t.Fatalf("a turn older than healthStale was recorded: %+v", r)
		}
		for _, c := range []struct {
			sid  string
			want time.Time
		}{
			{"fresh", now}, {"old", now.Add(-models.HealthStale + time.Hour)}, {"misread", now.Add(-models.HealthStale + 2*time.Hour)}, {"ahead", now},
		} {
			r := settle(c.sid)
			if r.Kind != models.ErrKindUsageLimit || r.Source != models.HealthSourceSession || !slices.Equal(r.LimitFamilies(), []string{"sonnet"}) || r.ResetsAt != nil ||
				!r.CheckedAt.Equal(c.want) || !r.Unusable() {
				t.Fatalf("%s: %+v, want checked at %v", c.sid, r, c.want)
			}
		}
		settle("old")
		time.Sleep(time.Hour - time.Minute) // sleep-ok: the fake clock of a synctest bubble, no wall time
		if _, bad := s.models().LauncherUnusable(ctx, "l4", "work"); !bad {
			t.Fatal("the old turn's limit ended before healthStale after the turn")
		}
		time.Sleep(2 * time.Minute) // sleep-ok: the fake clock of a synctest bubble, no wall time
		if r, bad := s.models().LauncherUnusable(ctx, "l4", "work"); bad {
			t.Fatalf("the old turn's limit outlived healthStale after the turn: %+v", r)
		}
	})
}

// A family whose reset is unknown makes the record's reset unknown, but takes nothing from another family's known
// reset: once the unknown family's evidence is stale, Opus's weekly limit still holds until its own reset.
func TestUsageLimitRuleUnknownFamilyKeepsOtherFamilysReset(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		week := time.Now().UTC().Add(7 * 24 * time.Hour)
		s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "You've hit your Opus limit", ResetsAt: &week, Source: models.HealthSourceSession, Kind: models.ErrKindUsageLimit})
		f.setSessions("l4", familyLimitTurn("s1", "You've hit your Sonnet limit", time.Now(), nil))
		s.models().LauncherLimitTurnSettled(ctx, "l4", "s1")
		if r := healthState(s, "l4", "work"); !slices.Equal(r.LimitFamilies(), []string{"opus", "sonnet"}) || r.ResetsAt != nil {
			t.Fatalf("the Sonnet turn was not added: %+v", r)
		}
		time.Sleep(models.HealthStale + time.Hour) // sleep-ok: the fake clock of a synctest bubble, no wall time
		if r, bad := s.models().LauncherUnusable(ctx, "l4", "work"); !bad || !r.LimitResets["opus"].Equal(week) {
			t.Fatalf("Opus's weekly limit ended with Sonnet's evidence: bad=%v %+v", bad, r)
		}
		// Held by Opus's reset alone, the record's evidence is stale: a new Sonnet turn renews it, once.
		for range 2 {
			before := healthState(s, "l4", "work")
			f.setSessions("l4", familyLimitTurn("s1", "You've hit your Sonnet limit", time.Now(), nil))
			s.models().LauncherLimitTurnSettled(ctx, "l4", "s1")
			after := healthState(s, "l4", "work")
			if renewed := before.CheckedAt.Before(time.Now().Add(-models.HealthStale)); (after.Rev != before.Rev) != renewed ||
				renewed && !after.CheckedAt.Equal(time.Now()) {
				t.Fatalf("a Sonnet turn on stale evidence: renewed=%v, rev %d → %d, checked %v → %v", renewed, before.Rev, after.Rev, before.CheckedAt, after.CheckedAt)
			}
		}
		time.Sleep(time.Until(week.Add(time.Minute))) // sleep-ok: the fake clock of a synctest bubble, no wall time
		if r, bad := s.models().LauncherUnusable(ctx, "l4", "work"); bad {
			t.Fatalf("held past every known reset with stale evidence: %+v", r)
		}
	})
}
