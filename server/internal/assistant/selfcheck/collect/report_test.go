package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSelfCheckHalfOpenWindowOver200ArchiveRowsAndProbeDirConsistency(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	atSince := since
	atUntil := now
	atMid := now.Add(-2 * time.Hour)

	// Build 250 archive rows (> 200 SentAsUserMost cap): 245 noise rows + 3 valid bot group rows at the tail + 2 at exact until (must be excluded!).
	sentRows := make([]connectorwire.SentAsUser, 0, 250)
	for i := range 245 {
		sentRows = append(sentRows, makeSentRow(since.Add(time.Duration(i)*time.Minute), "larkcli", "message_send",
			fmt.Sprintf("oc_single_%d", i), "bot", "card", "assistant_message", "sent"))
	}
	// Valid target beyond index 200: 1 at exact since (included), 1 mid-window (included), 1 at exact until (excluded -> count must be 2, not 3!).
	sentRows = append(sentRows,
		makeSentRow(atSince, "larkcli", "message_send", "oc_tail_group", "bot", "card", "assistant_message", "sent"),
		makeSentRow(atMid, "larkcli", "message_send", "oc_tail_group", "bot", "card", "assistant_message", "sent"),
		makeSentRow(atUntil, "larkcli", "message_send", "oc_tail_group", "bot", "card", "assistant_message", "sent"),
	)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		nsCards: []db.NorthStarCard{
			// All manual cards are inside /tmp probeDir -> MUST yield Manual == 0 (never leaking probeDir count)!
			{ID: "p1", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/tmp/probe-1", UserNotifiedAt: &atMid},
			{ID: "p2", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/tmp/probe-2", UserNotifiedAt: &atMid},
			// 1 real auto-authorized card at exact since (INCLUDED) and 1 real manual card at exact until (EXCLUDED)!
			{ID: "real-auto", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &atSince},
			{ID: "at-until-excluded", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &atUntil},
		},
		sentAsUser: sentRows,
	}
	f := newFakeHost(t).withMachine()
	answerOutboundPrepare(f, map[string]assistantwire.InboxOutboundOption{
		"oc_tail_group": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		},
	}, nil)
	s := newServiceOn(t, f, st)

	rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
	if rep.Interventions.Manual != 0 || rep.Interventions.AutoAuthorized != 1 {
		t.Fatalf("probeDir & [since, until) boundary mismatch: got %+v, want manual=0 auto=1", rep.Interventions)
	}
	joined := strings.Join(rep.Lines, "\n")
	if strings.Contains(joined, "()") || strings.Contains(joined, "（）") {
		t.Fatalf("rendered empty parentheses in self-check output:\n%s", joined)
	}
	foundTail := false
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecStandingAuthBot && rec.Target == "oc_tail_group" {
			if rec.Count != 2 {
				t.Fatalf("oc_tail_group count = %d, want 2 (row at exact until must be excluded)", rec.Count)
			}
			foundTail = true
		}
	}
	if !foundTail {
		t.Fatalf("failed to find oc_tail_group past 200 rows: %+v", rep.Recommendations)
	}

	// Verify renderSelfCheckLines omits "()" even if Manual > 0 with empty ByCategory (plain fallback wording).
	plainRep := assistantwire.SelfCheckReport{
		WindowHours:   24,
		Interventions: assistantwire.SelfCheckInterventions{Manual: 3, AutoAuthorized: 1},
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		lines := selfcheck.RenderLines(lang, plainRep, selfcheck.ConfirmationKind)
		text := strings.Join(lines, "\n")
		if strings.Contains(text, "()") || strings.Contains(text, "（）") {
			t.Fatalf("[%s] empty parens rendered when ByCategory empty:\n%s", lang, text)
		}
	}
}

func TestSelfCheckNeverRecommendsSendAsUserAutoRule(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	notifiedAt := now.Add(-1 * time.Hour)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxPermission, SessionTitle: "Persona", UserNotified: 5},
		},
		nsCards: []db.NorthStarCard{
			{ID: "u1", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u2", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u3", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u4", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u5", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
		},
		sentAsUser: []connectorwire.SentAsUser{
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-4*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-5*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
		},
	}
	s := newServiceOn(t, newFakeHost(t).withMachine(), st)

	rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
	if rep.Interventions.Manual != 5 {
		t.Fatalf("manual = %d, want 5", rep.Interventions.Manual)
	}
	if len(rep.Recommendations) != 1 || rep.Recommendations[0].Code != assistantwire.SelfCheckRecKeepManualBoundary {
		t.Fatalf("recommendations = %+v, want single keep_manual_boundary", rep.Recommendations)
	}
}

func TestSelfCheckHealthyZeroInterventionDay(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	autoAt := now.Add(-2 * time.Hour)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		nsCards: []db.NorthStarCard{
			{ID: "a1", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "a2", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "a3", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
		},
	}
	s := newServiceOn(t, newFakeHost(t).withMachine(), st)

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		rep := s.selfCheck().At(ctx, now, time.UTC, lang, 24)
		if rep.Actionable() {
			t.Fatalf("[%s] healthy zero-intervention day should not be actionable", lang)
		}
		if rep.Interventions.Manual != 0 || rep.Interventions.AutoAuthorized != 3 {
			t.Fatalf("[%s] interventions = %+v", lang, rep.Interventions)
		}
		if len(rep.Recommendations) != 1 || rep.Recommendations[0].Code != assistantwire.SelfCheckRecHealthyDay {
			t.Fatalf("[%s] recommendations = %+v, want healthy_day", lang, rep.Recommendations)
		}
	}
}

func TestSelfCheckUnknownStoreHonestyAndConfirmOnlyFallback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	s := newServiceOn(t, newFakeHost(t).withMachine(), &memStore{})

	rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
	if !rep.Interventions.Unknown {
		t.Fatalf("expected unknown confirmation state on store without confirmationStore: %+v", rep.Interventions)
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecHealthyDay {
			t.Fatalf("must not claim healthy day when confirmation counts are unknown: %+v", rep.Recommendations)
		}
	}

	// Confirm-only store (no northStarStore) falls back cleanly to ConfirmationCounts.
	sConf := newServiceOn(t, newFakeHost(t).withMachine(), &selfCheckConfirmOnlyStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxQuestion, UserNotified: 2, AutoAuthorized: 1},
		},
	})
	repConf := sConf.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
	if repConf.Interventions.Unknown || repConf.Interventions.Manual != 2 || repConf.Interventions.AutoAuthorized != 1 {
		t.Fatalf("confirm-only fallback = %+v, want manual=2 auto=1", repConf.Interventions)
	}
}

func TestSelfCheckThroughputTokenAggregationSortingAndTopLimit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC)

	var rows []throughputUsageSample
	var wantTotal24h, wantTotal7d int64
	var wantTurns24h, wantTurns7d int64

	// 20 machines (> Top 16 cap), with deliberate tie on 7d tokens between node-02 and node-03
	// broken by 24h tokens desc, and tie on both 7d & 24h between node-04 and node-05 broken by ID asc.
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("node-%02d", i)
		tok7dOnly := int64((21 - i) * 1000)
		tok24h := int64((21 - i) * 100)
		switch i {
		case 2:
			tok7dOnly, tok24h = 15000, 4000 // 7d=19000, 24h=4000
		case 3:
			tok7dOnly, tok24h = 16000, 3000 // 7d=19000, 24h=3000 (loses to node-02 on 24h)
		case 4:
			tok7dOnly, tok24h = 15000, 2000 // 7d=17000, 24h=2000 (beats node-05 by ID asc)
		case 5:
			tok7dOnly, tok24h = 15000, 2000 // 7d=17000, 24h=2000
		}
		agent := fmt.Sprintf("engine-%02d", i)
		switch i {
		case 1:
			agent = "Claude" // case-normalized to "claude"
		case 20:
			agent = "  " // blank normalized to "unknown"
		}
		// Inside [until-7d, until-24h)
		rows = append(rows, throughputUsageSample{
			At: now.Add(-48 * time.Hour), Machine: id, Agent: agent,
			Input: tok7dOnly / 2, Output: tok7dOnly - tok7dOnly/2, Requests: 10,
		})
		// Inside [until-24h, until)
		rows = append(rows, throughputUsageSample{
			At: now.Add(-2 * time.Hour), Machine: id, Agent: agent,
			CacheRead: tok24h, Requests: 5,
		})
		wantTotal7d += tok7dOnly + tok24h
		wantTotal24h += tok24h
		wantTurns7d += 15
		wantTurns24h += 5
	}
	// Rows strictly outside [until-7d, until) MUST be excluded.
	rows = append(rows,
		throughputUsageSample{At: now.Add(-7*24*time.Hour - time.Minute), Machine: "node-old", Agent: "claude", Input: 999999, Requests: 99},
		throughputUsageSample{At: now, Machine: "node-exact-until", Agent: "claude", Input: 888888, Requests: 88},
	)

	st := &selfCheckThroughputTestStore{
		selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
		usageRows:          rows,
	}
	f := newFakeHost(t).withMachine()
	f.devices = []devices.Summary{
		{ID: "node-01", Name: "Primary Box", Online: true, Reachable: true},
		{ID: "node-02", Name: "Runner Alpha", Online: true, Reachable: true},
	}
	f.fleetNames["node-01"] = "Primary Box"
	f.fleetNames["node-02"] = "Runner Alpha"
	s := newServiceOn(t, f, st)

	// Run multiple times to confirm zero map-iteration nondeterminism.
	var firstBytes []byte
	for iter := range 5 {
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatalf("iter %d: expected non-nil Throughput", iter)
		}
		if tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("iter %d: expected all sub-sources known, got %+v", iter, tp)
		}
		if tp.TotalTokens24h != wantTotal24h || tp.TotalTokens7d != wantTotal7d {
			t.Fatalf("iter %d: tokens 24h=%d (want %d) 7d=%d (want %d)", iter, tp.TotalTokens24h, wantTotal24h, tp.TotalTokens7d, wantTotal7d)
		}
		if tp.AvgDailyTokens7d != wantTotal7d/7 {
			t.Fatalf("iter %d: avg_daily_tokens_7d=%d, want %d", iter, tp.AvgDailyTokens7d, wantTotal7d/7)
		}
		if tp.TotalTurns24h != wantTurns24h || tp.TotalTurns7d != wantTurns7d {
			t.Fatalf("iter %d: turns 24h=%d (want %d) 7d=%d (want %d)", iter, tp.TotalTurns24h, wantTurns24h, tp.TotalTurns7d, wantTurns7d)
		}
		if len(tp.ByMachine) != 16 {
			t.Fatalf("iter %d: len(by_machine)=%d, want cap %d", iter, len(tp.ByMachine), 16)
		}
		if len(tp.ByEngine) != 16 {
			t.Fatalf("iter %d: len(by_engine)=%d, want cap %d", iter, len(tp.ByEngine), 16)
		}
		if tp.ByMachine[0].MachineID != wireids.MachineID("node-01") || tp.ByMachine[0].MachineName != "Primary Box" {
			t.Fatalf("iter %d: by_machine[0]=%+v, want node-01 / Primary Box", iter, tp.ByMachine[0])
		}
		if tp.ByMachine[1].MachineID != wireids.MachineID("node-02") || tp.ByMachine[2].MachineID != wireids.MachineID("node-03") {
			t.Fatalf("iter %d: 24h tie-break failed: [1]=%+v [2]=%+v", iter, tp.ByMachine[1], tp.ByMachine[2])
		}
		if tp.ByMachine[3].MachineID != wireids.MachineID("node-04") || tp.ByMachine[4].MachineID != wireids.MachineID("node-05") {
			t.Fatalf("iter %d: name tie-break failed: [3]=%+v [4]=%+v", iter, tp.ByMachine[3], tp.ByMachine[4])
		}
		if tp.ByEngine[0].Engine != "claude" {
			t.Fatalf("iter %d: normalized engine[0]=%q, want claude", iter, tp.ByEngine[0].Engine)
		}
		// Verify zero-intervention healthy day stays non-actionable even with heavy throughput!
		if rep.Actionable() {
			t.Fatalf("iter %d: observational throughput MUST NOT make healthy report actionable", iter)
		}
		raw, err := json.Marshal(tp)
		if err != nil {
			t.Fatalf("iter %d: marshal throughput: %v", iter, err)
		}
		if iter == 0 {
			firstBytes = raw
		} else if string(raw) != string(firstBytes) {
			t.Fatalf("iter %d: nondeterministic throughput JSON:\nfirst=%s\ncurr =%s", iter, firstBytes, raw)
		}
	}
}

func TestSelfCheckThroughputDayNightBoundariesAcrossTimezones(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name string
		tz   string
	}{
		{name: "Asia/Shanghai (UTC+8)", tz: "Asia/Shanghai"},
		{name: "America/Los_Angeles (UTC-8)", tz: "America/Los_Angeles"},
		{name: "Asia/Kolkata (UTC+5:30)", tz: "Asia/Kolkata"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.tz)
			if err != nil {
				t.Fatalf("load tz %s: %v", tc.tz, err)
			}
			// Anchor at 2026-12-02 12:37:19 local (non-whole-hour boundary to exercise partial-hour spans).
			now := time.Date(2026, 12, 2, 12, 37, 19, 0, loc)

			// 4 exact boundary samples inside the trailing 24h window:
			//   - 2026-12-01 22:59 local -> DAY
			//   - 2026-12-01 23:00 local -> NIGHT
			//   - 2026-12-02 08:59 local -> NIGHT
			//   - 2026-12-02 09:00 local -> DAY
			// Plus 2 samples in [until-7d, until-24h) to verify 7d vs 24h separation:
			//   - 2026-11-28 15:00 local -> DAY (7d only)
			//   - 2026-11-28 03:00 local -> NIGHT (7d only)
			rows := []throughputUsageSample{
				{At: time.Date(2026, 12, 1, 22, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 1, 23, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 2, 8, 59, 0, 0, loc), Machine: "m1", Agent: "codex", Input: 400, Requests: 4},
				{At: time.Date(2026, 12, 2, 9, 0, 0, 0, loc), Machine: "m1", Agent: "codex", Input: 300, Requests: 3},
				// 7d-only
				{At: time.Date(2026, 11, 28, 15, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
				{At: time.Date(2026, 11, 28, 3, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 1500, Requests: 15},
			}

			st := &selfCheckThroughputTestStore{
				selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
				usageRows:          rows,
			}
			s := newServiceOn(t, newFakeHost(t).withMachine(), st)
			rep := s.selfCheck().At(ctx, now, loc, i18n.En, 24)
			tp := rep.Throughput
			if tp == nil {
				t.Fatal("expected non-nil Throughput")
			}
			if tp.Timezone != loc.String() {
				t.Fatalf("timezone = %q, want %q", tp.Timezone, loc.String())
			}
			if tp.NightWindow != "23:00-08:59" {
				t.Fatalf("night_window = %q, want %q", tp.NightWindow, "23:00-08:59")
			}
			// 24h: day_tokens = 100+300 = 400, night_tokens = 200+400 = 600 -> night ratio = 0.6
			//      day_turns  = 1+3 = 4,       night_turns  = 2+4 = 6       -> night ratio = 0.6
			if tp.DayNight24h.DayTokens != 400 || tp.DayNight24h.NightTokens != 600 ||
				tp.DayNight24h.DayTurns != 4 || tp.DayNight24h.NightTurns != 6 {
				t.Fatalf("day_night_24h = %+v, want day=400/4 night=600/6", tp.DayNight24h)
			}
			if !approxEqual(tp.DayNight24h.NightTokenRatio, 0.6, 1e-9) || !approxEqual(tp.DayNight24h.NightTurnRatio, 0.6, 1e-9) {
				t.Fatalf("day_night_24h ratios = %+v, want 0.6/0.6", tp.DayNight24h)
			}
			// 7d: day_tokens = 400+500 = 900, night_tokens = 600+1500 = 2100 -> night ratio = 0.7
			//     day_turns  = 4+5 = 9,       night_turns  = 6+15 = 21       -> night ratio = 0.7
			if tp.DayNight7d.DayTokens != 900 || tp.DayNight7d.NightTokens != 2100 ||
				tp.DayNight7d.DayTurns != 9 || tp.DayNight7d.NightTurns != 21 {
				t.Fatalf("day_night_7d = %+v, want day=900/9 night=2100/21", tp.DayNight7d)
			}
			if !approxEqual(tp.DayNight7d.NightTokenRatio, 0.7, 1e-9) || !approxEqual(tp.DayNight7d.NightTurnRatio, 0.7, 1e-9) {
				t.Fatalf("day_night_7d ratios = %+v, want 0.7/0.7", tp.DayNight7d)
			}
		})
	}

	// End-to-end check with 500ns past whole hour verifies UsageSpans receives microsecond-unique bounds
	// (exhaustive DST and sub-hour boundary monotonicity tests live in assistant/autopull/policy_test.go).
	t.Run("sub-microsecond until normalizes cleanly end-to-end", func(t *testing.T) {
		nowNano := time.Date(2026, 12, 2, 14, 0, 0, 500, time.UTC)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows: []throughputUsageSample{
				{At: time.Date(2026, 12, 2, 13, 30, 0, 0, time.UTC), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
			},
		}
		s := newServiceOn(t, newFakeHost(t).withMachine(), st)
		rep := s.selfCheck().At(ctx, nowNano, time.UTC, i18n.En, 24)
		if rep.Throughput == nil || rep.Throughput.TotalTokens24h != 500 {
			t.Fatalf("unexpected throughput on sub-microsecond until: %+v", rep.Throughput)
		}
		for i := 1; i < len(st.lastUsageBounds); i++ {
			if st.lastUsageBounds[i].Sub(st.lastUsageBounds[i-1]) < time.Microsecond {
				t.Fatalf("duplicate or sub-µs bound at %d: %s vs %s", i, st.lastUsageBounds[i-1], st.lastUsageBounds[i])
			}
		}
	})
}

func TestSelfCheckThroughputInterventionsPer1kTurnsAndZeroDivisionSafety(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	in24h := now.Add(-2 * time.Hour)
	in7dOnly := now.Add(-72 * time.Hour)
	old8d := now.Add(-8 * 24 * time.Hour)
	atUntil := now

	t.Run("normal 24h and 7d intervention rates", func(t *testing.T) {
		cards := []db.NorthStarCard{
			// 5 manual interventions in 24h
			{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
			{ID: "m2", Kind: proto.IxPermission, UserNotifiedAt: &in24h},
			{ID: "m3", Kind: proto.IxPermission, UserNotifiedAt: &in24h},
			{ID: "m4", Kind: proto.IxPlan, UserNotifiedAt: &in24h},
			{ID: "m5", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
			// Auto-authorized & /tmp probe & exact-until & 8d-old MUST NOT count!
			{ID: "auto-1", Kind: proto.IxPermission, AutoAuthorizedAt: &in24h},
			{ID: "probe-1", Kind: proto.IxPermission, Cwd: "/tmp/test-probe", UserNotifiedAt: &in24h},
			{ID: "until-1", Kind: proto.IxQuestion, UserNotifiedAt: &atUntil},
			{ID: "old-1", Kind: proto.IxQuestion, UserNotifiedAt: &old8d},
		}
		// 16 additional manual interventions in [until-7d, until-24h) -> total 7d = 21
		for i := range 16 {
			cards = append(cards, db.NorthStarCard{
				ID: fmt.Sprintf("w7-%d", i), Kind: proto.IxPermission, UserNotifiedAt: &in7dOnly,
			})
		}

		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}, nsCards: cards},
			usageRows: []throughputUsageSample{
				{At: in24h, Machine: "box-1", Agent: "claude", Input: 10000, Requests: 2500},
				{At: in7dOnly, Machine: "box-1", Agent: "claude", Input: 30000, Requests: 7500},
			},
		}
		s := newServiceOn(t, newFakeHost(t).withMachine(), st)
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.HumanInterventions24h != 5 || tp.HumanInterventions7d != 21 {
			t.Fatalf("interventions 24h=%d 7d=%d, want 5 and 21", tp.HumanInterventions24h, tp.HumanInterventions7d)
		}
		if tp.TotalTurns24h != 2500 || tp.TotalTurns7d != 10000 {
			t.Fatalf("turns 24h=%d 7d=%d, want 2500 and 10000", tp.TotalTurns24h, tp.TotalTurns7d)
		}
		// 5 / 2500 * 1000 = 2.0 ; 21 / 10000 * 1000 = 2.1
		if !approxEqual(tp.InterventionsPer1kTurns24h, 2.0, 1e-9) {
			t.Fatalf("interventions_per_1k_turns_24h = %v, want 2.0", tp.InterventionsPer1kTurns24h)
		}
		if !approxEqual(tp.InterventionsPer1kTurns7d, 2.1, 1e-9) {
			t.Fatalf("interventions_per_1k_turns_7d = %v, want 2.1", tp.InterventionsPer1kTurns7d)
		}
		if _, err := json.Marshal(rep); err != nil {
			t.Fatalf("json.Marshal(rep): %v", err)
		}
	})

	t.Run("hours=168 reuses prefetched 7d NorthStarCards without duplicate DB query", func(t *testing.T) {
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
					{ID: "m2", Kind: proto.IxPermission, UserNotifiedAt: &in7dOnly},
				},
			},
			usageRows: []throughputUsageSample{
				{At: in24h, Machine: "box-1", Agent: "claude", Input: 1000, Requests: 1000},
				{At: in7dOnly, Machine: "box-1", Agent: "claude", Input: 1000, Requests: 1000},
			},
		}
		s := newServiceOn(t, newFakeHost(t).withMachine(), st)
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 168)
		if got := st.northStarCalls.Load(); got != 1 {
			t.Fatalf("NorthStarCards calls for hours=168 = %d, want 1 (reused)", got)
		}
		if rep.Throughput == nil || rep.Throughput.HumanInterventions24h != 1 || rep.Throughput.HumanInterventions7d != 2 {
			t.Fatalf("unexpected reused 7d throughput counts: %+v", rep.Throughput)
		}
	})

	t.Run("zero turns returns finite 0 and marshals cleanly", func(t *testing.T) {
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
				},
			},
			// Zero usage rows -> total_turns == 0, total_tokens == 0!
			usageRows: nil,
		}
		s := newServiceOn(t, newFakeHost(t).withMachine(), st)
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.InterventionsPer1kTurns24h != 0 || tp.InterventionsPer1kTurns7d != 0 ||
			tp.DayNight24h.NightTurnRatio != 0 || tp.DayNight24h.NightTokenRatio != 0 ||
			tp.DayNight7d.NightTurnRatio != 0 || tp.DayNight7d.NightTokenRatio != 0 {
			t.Fatalf("expected all zero-denominator ratios/rates == 0, got %+v", tp)
		}
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatalf("json.Marshal failed on zero-turn report: %v", err)
		}
		if strings.Contains(string(raw), "NaN") || strings.Contains(string(raw), "Inf") {
			t.Fatalf("non-finite JSON output: %s", raw)
		}
	})

	t.Run("confirmationStore fallback when northStarStore absent", func(t *testing.T) {
		s := newServiceOn(t, newFakeHost(t).withMachine(), &selfCheckConfirmOnlyStore{
			memStore: &memStore{},
			confirmCounts: []db.ConfirmationCount{
				{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxPermission, UserNotified: 3},
			},
		})
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		if rep.Throughput == nil || rep.Throughput.InterventionsUnknown ||
			rep.Throughput.HumanInterventions24h != 3 || rep.Throughput.HumanInterventions7d != 3 ||
			!rep.Throughput.UsageUnknown || !rep.Throughput.WorkersUnknown {
			t.Fatalf("unexpected confirm-only throughput: %+v", rep.Throughput)
		}
	})
}

func TestSelfCheckThroughputQuietHoursAlignmentAndNightWindow(t *testing.T) {
	ctx := context.Background()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	now := time.Date(2026, 12, 4, 16, 37, 19, 0, loc)
	cases := []struct {
		name, qh, wantWin                string
		rows                             []throughputUsageSample
		day24, night24, dayT24, nightT24 int64
		day7, night7, dayT7, nightT7     int64
	}{
		{
			name: "cross_midnight_23_00_to_10_00", qh: "23:00-10:00", wantWin: "23:00-10:00",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 3, 22, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 3, 23, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 4, 9, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 300, Requests: 3},
				{At: time.Date(2026, 12, 4, 9, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 400, Requests: 4},
				{At: time.Date(2026, 12, 4, 10, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
				{At: time.Date(2026, 11, 30, 9, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 1000, Requests: 10},
				{At: time.Date(2026, 11, 30, 10, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
			},
			day24: 600, night24: 900, dayT24: 6, nightT24: 9,
			day7: 1100, night7: 1900, dayT7: 11, nightT7: 19,
		},
		{
			name: "sub_hour_22_30_to_07_30", qh: "22:30-07:30", wantWin: "22:30-07:30",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 3, 22, 15, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 3, 22, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 4, 7, 15, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 400, Requests: 4},
				{At: time.Date(2026, 12, 4, 7, 30, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
			},
			day24: 600, night24: 600, dayT24: 6, nightT24: 6, day7: 600, night7: 600, dayT7: 6, nightT7: 6,
		},
		{
			name: "same_hour_13_15_to_13_45", qh: "13:15-13:45", wantWin: "13:15-13:45",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 4, 13, 10, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 4, 13, 20, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 250, Requests: 2},
				{At: time.Date(2026, 12, 4, 13, 50, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 150, Requests: 3},
			},
			day24: 250, night24: 250, dayT24: 4, nightT24: 2, day7: 250, night7: 250, dayT7: 4, nightT7: 2,
		},
		{
			name: "invalid_fallback_23_00_to_08_59", qh: "25:00-08:00", wantWin: "23:00-08:59",
			rows: []throughputUsageSample{
				{At: time.Date(2026, 12, 4, 8, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 4, 9, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 300, Requests: 3},
			},
			day24: 300, night24: 200, dayT24: 3, nightT24: 2, day7: 300, night7: 200, dayT7: 3, nightT7: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &selfCheckThroughputTestStore{selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}}, usageRows: tc.rows}
			s := newServiceOn(t, newFakeHost(t).withMachine(), st)
			s.host.settings.quietHours = tc.qh
			tp := s.selfCheck().At(ctx, now, loc, i18n.En, 24).Throughput
			if tp == nil || tp.NightWindow != tc.wantWin ||
				tp.DayNight24h.DayTokens != tc.day24 || tp.DayNight24h.NightTokens != tc.night24 ||
				tp.DayNight24h.DayTurns != tc.dayT24 || tp.DayNight24h.NightTurns != tc.nightT24 ||
				tp.DayNight7d.DayTokens != tc.day7 || tp.DayNight7d.NightTokens != tc.night7 ||
				tp.DayNight7d.DayTurns != tc.dayT7 || tp.DayNight7d.NightTurns != tc.nightT7 {
				t.Fatalf("case %s mismatch: %+v", tc.name, tp)
			}
		})
	}
}
