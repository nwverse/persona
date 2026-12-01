package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// selfCheckTestStore implements confirmationStore, northStarStore, modelUsageStore, and selfCheckSentAsUserStore
// in memory for deterministic self-check unit tests without requiring Postgres.
type selfCheckTestStore struct {
	*memStore
	confirmCounts []db.ConfirmationCount
	confirmErr    error
	nsCards       []db.NorthStarCard
	modelUsage    map[string]db.ModelUsage
	sentAsUser    []db.SentAsUser
}

func (s *selfCheckTestStore) MarkConfirmationNotified(context.Context, string, time.Time, time.Time, string) error {
	return nil
}

func (s *selfCheckTestStore) MarkConfirmationAutoAuthorized(context.Context, string, time.Time, time.Time, string, string) error {
	return nil
}

func (s *selfCheckTestStore) ConfirmationCounts(context.Context, time.Time, time.Time) ([]db.ConfirmationCount, error) {
	if s.confirmErr != nil {
		return nil, s.confirmErr
	}
	return s.confirmCounts, nil
}

func (s *selfCheckTestStore) NorthStarCards(context.Context, time.Time, time.Time) ([]db.NorthStarCard, error) {
	return s.nsCards, nil
}

func (s *selfCheckTestStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return nil, nil
}

func (s *selfCheckTestStore) AddModelCall(context.Context, time.Time, db.ModelCall) error { return nil }

func (s *selfCheckTestStore) ModelUsageByPurpose(context.Context, time.Time, int) (map[string]db.ModelUsage, error) {
	return s.modelUsage, nil
}

func (s *selfCheckTestStore) SentAsUsers(_ context.Context, _ int64, _ int, connector string) ([]db.SentAsUser, int64, error) {
	var out []db.SentAsUser
	for _, row := range s.sentAsUser {
		if connector == "" || row.Connector == connector {
			out = append(out, row)
		}
	}
	return out, 0, nil
}

func makeSentRow(at time.Time, connector, action, chat, identity, throughKind, scenario string) db.SentAsUser {
	target, _ := json.Marshal(map[string]string{"chat": chat, "identity": identity})
	through, _ := json.Marshal(map[string]string{"kind": throughKind, "scenario": scenario, "outcome": "sent"})
	return db.SentAsUser{
		At:         at,
		Connector:  connector,
		Action:     action,
		Target:     target,
		LetThrough: through,
	}
}

func TestSelfCheckSummaryAnswersAllThreeQuestionsAndLocales(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	notifiedAt := now.Add(-2 * time.Hour)
	autoAt := now.Add(-3 * time.Hour)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxQuestion, SessionTitle: "Worker A", UserNotified: 4},
			{MachineID: "box-1", SessionID: "s-2", Kind: proto.IxPermission, SessionTitle: "Persona", UserNotified: 3, AutoAuthorized: 2},
			{MachineID: "box-1", SessionID: "s-3", Kind: proto.IxPlan, SessionTitle: "Worker B", UserNotified: 1},
		},
		nsCards: []db.NorthStarCard{
			{ID: "c1", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c2", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c3", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c4", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c5", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "c6", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "c7", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "c8", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "c9", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "c10", Kind: proto.IxPlan, UserNotifiedAt: &notifiedAt},
			// Local probe in /tmp must be excluded.
			{ID: "c-probe", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/tmp/probe-dir", UserNotifiedAt: &notifiedAt},
		},
		modelUsage: map[string]db.ModelUsage{
			"agent.title": {Calls: 15, Failures: 4}, // 26.7%
		},
		sentAsUser: []db.SentAsUser{
			// 3 manual bot-channel approvals on oc_synthetic_bot_group without an existing rule -> MUST recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_synthetic_bot_group", "bot", "card", "assistant_message"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_synthetic_bot_group", "bot", "card", "assistant_message"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_synthetic_bot_group", "bot", "card", "assistant_message"),
			// 2 manual bot-channel approvals on oc_already_granted WITH existing standing rule -> MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_already_granted", "bot", "card", "assistant_message"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_already_granted", "bot", "card", "assistant_message"),
			// 4 manual send-as-user approvals -> MUST NEVER recommend auto-approval!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message"),
			makeSentRow(now.Add(-4*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message"),
		},
	}

	// Pre-populate standing authorization for oc_already_granted.
	if err := st.PutSetting(ctx, standingAuthorizationsKey, StandingAuthorizations{
		Revision: 1,
		Authorizations: []StandingAuthorization{{
			ID:         "sa_existing_1",
			Actions:    []string{"send"},
			Reversible: true,
			Quote:      "Allow bot alerts to synthetic test group",
			Source:     "test-fixture",
			GrantedAt:  now.Add(-24 * time.Hour),
			Messages: &MessageAuthorization{
				Channel:  "larkcli",
				Target:   "oc_already_granted",
				Scenario: "assistant_message",
				Identity: "bot",
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	s := newServiceOn(t, newFakeHub().withMachine(), st)
	s.purposeHealth.now = func() time.Time { return now }

	// Trip kb.project circuit breaker (5/20 = 25%) with active fallback.
	kbKey := purposeHealthKey{Purpose: "kb.project", Provider: "launcher.flaky", Model: "weak-model"}
	for range 15 {
		s.purposeHealth.record(kbKey, nil, false, false, nil)
	}
	for range 5 {
		s.purposeHealth.record(kbKey, context.DeadlineExceeded, false, false, nil)
	}
	s.purposeHealth.noteFallbackRouted(kbKey, "launcher.stable/good-model", nil)

	// Record card ledger entries for today.
	s.countCard(ctx, now, cardCount{Source: cardAgentPermission, Category: cardCatNone, Owner: "lead-1", N: 3})
	s.countCard(ctx, now, cardCount{Source: cardDecisionDirection, Category: cardCatDirection, Owner: "lead-1", N: 2})
	s.countCard(ctx, now, cardCount{Source: cardAgentDone, Category: cardCatSubscribed, Owner: "lead-1", Held: 5})

	// Populate open supervised todos: 2 parked, 2 needs_user, 1 pending_review, 1 closed (excluded), 1 someday (excluded).
	doneAt := now.Add(-time.Hour)
	someday := now.Add(48 * time.Hour)
	s.todos.mu.Lock()
	s.todos.todos = map[string]*Todo{
		"t-park-1": {ID: "t-park-1", Title: "Waiting on CI mirror", UpdatedAt: now.Add(-6 * time.Hour),
			Supervision: &Supervision{State: reviewParked, UpdatedAt: now.Add(-6 * time.Hour)}},
		"t-park-2": {ID: "t-park-2", Title: "Waiting on vendor reply", UpdatedAt: now.Add(-2 * time.Hour),
			Supervision: &Supervision{State: reviewParked, UpdatedAt: now.Add(-2 * time.Hour)}},
		"t-need-1": {ID: "t-need-1", Title: "Choose release window", UpdatedAt: now.Add(-10 * time.Hour),
			Supervision: &Supervision{State: reviewNeedsUser, UpdatedAt: now.Add(-10 * time.Hour)}},
		"t-need-2": {ID: "t-need-2", Title: "Approve budget cap", UpdatedAt: now.Add(-4 * time.Hour),
			Supervision: &Supervision{State: reviewNeedsUser, UpdatedAt: now.Add(-4 * time.Hour)}},
		"t-pend-1": {ID: "t-pend-1", Title: "Under review", UpdatedAt: now.Add(-1 * time.Hour),
			Supervision: &Supervision{State: reviewPending, UpdatedAt: now.Add(-1 * time.Hour)}},
		"t-closed": {ID: "t-closed", Title: "Already done", DoneAt: &doneAt,
			Supervision: &Supervision{State: reviewParked}},
		"t-later": {ID: "t-later", Title: "Deferred", SomedayUntil: &someday,
			Supervision: &Supervision{State: reviewParked}},
	}
	s.todos.mu.Unlock()

	// Verify Q1, Q2, Q3 numbers and rendering across all 3 locales.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		rep := s.selfCheckAt(ctx, now, time.UTC, lang, 24)
		if !rep.Actionable() {
			t.Fatalf("[%s] expected report actionable", lang)
		}
		// Q1 assertions
		if rep.Interventions.Unknown || rep.Interventions.Manual != 8 || rep.Interventions.AutoAuthorized != 2 {
			t.Fatalf("[%s] Q1 interventions = %+v, want manual=8 auto=2", lang, rep.Interventions)
		}
		if rep.Interventions.CardsPushed != 5 || rep.Interventions.CardsHeld != 5 || rep.Interventions.CardBugs != 3 || rep.Interventions.TopCardBug != cardAgentPermission {
			t.Fatalf("[%s] Q1 card ledger = %+v", lang, rep.Interventions)
		}
		// Q2 assertions
		if len(rep.Hotspots.TopManualApprovals) == 0 || rep.Hotspots.TopManualApprovals[0].Category != "ask_user" || rep.Hotspots.TopManualApprovals[0].Manual != 4 {
			t.Fatalf("[%s] Q2 top manual approvals = %+v", lang, rep.Hotspots.TopManualApprovals)
		}
		if len(rep.Hotspots.FailingPurposes) < 2 || rep.Hotspots.FailingPurposes[0].Purpose != "kb.project" || rep.Hotspots.FailingPurposes[0].CircuitState != assistantwire.PurposeCircuitOpen {
			t.Fatalf("[%s] Q2 failing purposes = %+v", lang, rep.Hotspots.FailingPurposes)
		}
		if rep.Hotspots.StalledTasks.Total != 4 || rep.Hotspots.StalledTasks.Parked != 2 || rep.Hotspots.StalledTasks.NeedsUser != 2 || rep.Hotspots.StalledTasks.PendingReview != 1 {
			t.Fatalf("[%s] Q2 stalled = %+v", lang, rep.Hotspots.StalledTasks)
		}
		if rep.Hotspots.StalledTasks.Samples[0].TodoID != wireids.TodoID("t-need-1") {
			t.Fatalf("[%s] oldest stalled sample = %+v, want t-need-1", lang, rep.Hotspots.StalledTasks.Samples[0])
		}
		// Q3 assertions: bot candidate recommended, owner send-as-user NEVER recommended, existing rule NOT duplicated.
		var foundBot, foundModel, foundBugs, foundStalled bool
		for _, rec := range rep.Recommendations {
			if strings.Contains(rec.Target, "oc_synthetic_owner_chat") || strings.Contains(rec.Message, "oc_synthetic_owner_chat") {
				t.Fatalf("[%s] MUST NEVER recommend auto-rule for send-as-user target: %+v", lang, rec)
			}
			if strings.Contains(rec.Target, "oc_already_granted") || strings.Contains(rec.Message, "oc_already_granted") {
				t.Fatalf("[%s] duplicated already-granted standing authorization: %+v", lang, rec)
			}
			switch rec.Code {
			case assistantwire.SelfCheckRecStandingAuthBot:
				if rec.Target == "oc_synthetic_bot_group" && rec.Count == 3 {
					foundBot = true
				}
			case assistantwire.SelfCheckRecModelFallback:
				if rec.Target == "kb.project" {
					foundModel = true
				}
			case assistantwire.SelfCheckRecCardLedgerBugs:
				foundBugs = true
			case assistantwire.SelfCheckRecStalledBacklog:
				foundStalled = true
			}
		}
		if !foundBot || !foundModel || !foundBugs || !foundStalled {
			t.Fatalf("[%s] missing recommendations: bot=%v model=%v bugs=%v stalled=%v (all=%+v)",
				lang, foundBot, foundModel, foundBugs, foundStalled, rep.Recommendations)
		}
		// Verify zero untranslated keys or unexpanded placeholders.
		joined := strings.Join(rep.Lines, "\n")
		if strings.Contains(joined, "assistant-self_check.") || strings.Contains(joined, "{") || strings.Contains(joined, "}") {
			t.Fatalf("[%s] untranslated key or unexpanded placeholder in lines:\n%s", lang, joined)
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
		sentAsUser: []db.SentAsUser{
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message"),
			makeSentRow(now.Add(-4*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message"),
			makeSentRow(now.Add(-5*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message"),
		},
	}
	s := newServiceOn(t, newFakeHub().withMachine(), st)

	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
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

	st := &selfCheckTestStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxPermission, AutoAuthorized: 3},
		},
	}
	s := newServiceOn(t, newFakeHub().withMachine(), st)

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		rep := s.selfCheckAt(ctx, now, time.UTC, lang, 24)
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

func TestSelfCheckUnknownStoreHonesty(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})

	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if !rep.Interventions.Unknown {
		t.Fatalf("expected unknown confirmation state on store without confirmationStore: %+v", rep.Interventions)
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecHealthyDay {
			t.Fatalf("must not claim healthy day when confirmation counts are unknown: %+v", rep.Recommendations)
		}
	}
}

func TestSelfCheckHTTPRouteBriefingAndCardLedgerIntegration(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	st := &selfCheckTestStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxQuestion, UserNotified: 2},
		},
	}
	s, f := newQuietServiceOn(t, st)

	// Add 1 stalled parked todo and 1 tripped background purpose.
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos["t-stalled"] = &Todo{
		ID: "t-stalled", Title: "Blocked migration", UpdatedAt: now.Add(-3 * time.Hour),
		Supervision: &Supervision{State: reviewParked, UpdatedAt: now.Add(-3 * time.Hour)},
	}
	s.todos.mu.Unlock()
	kbKey := purposeHealthKey{Purpose: "kb.project", Provider: "launcher.p1", Model: "m1"}
	for range 7 {
		s.purposeHealth.record(kbKey, nil, false, false, nil)
	}
	for range 3 {
		s.purposeHealth.record(kbKey, context.DeadlineExceeded, false, false, nil)
	}

	// 1. HTTP route: full role gets 200 JSON in requested locale; invalid hours gets 400; guest gets 403.
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check?hours=24&lang=zh-Hans", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET self-check = %d: %s", w.Code, w.Body.String())
	}
	var got assistantwire.SelfCheckReport
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode self-check: %v", err)
	}
	if got.Language != string(i18n.ZhHans) || got.Interventions.Manual != 2 || got.Hotspots.StalledTasks.Parked != 1 || len(got.Hotspots.FailingPurposes) != 1 {
		t.Fatalf("unexpected HTTP report: %+v", got)
	}

	wBad := httptest.NewRecorder()
	s.ServeHTTP(wBad, httptest.NewRequest("GET", "/api/v1/assistant/self-check?hours=999", nil))
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid hours = %d, want 400", wBad.Code)
	}

	rGuest := httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil)
	rGuest.Header.Set(RoleHeader, "guest")
	wGuest := httptest.NewRecorder()
	s.ServeHTTP(wGuest, rGuest)
	if wGuest.Code != http.StatusForbidden {
		t.Fatalf("guest GET self-check = %d, want 403", wGuest.Code)
	}

	// 2. Daily briefing port includes concise self-check highlights for tripped model & stalled tasks.
	conf := (briefTaskPort{s: s}).Confirmations(ctx, now, time.UTC, string(i18n.En))
	joinedConf := strings.Join(conf.Lines, "\n")
	if !strings.Contains(joinedConf, "kb.project") || !strings.Contains(joinedConf, "Stalled tasks: 1") {
		t.Fatalf("briefing confirmation lines missing self-check highlights:\n%s", joinedConf)
	}

	// 3. reportCardLedger delivers the self-check quietly to the main conversation without pushing to the phone.
	pushesBefore := len(f.pushed())
	loc := s.location(ctx)
	today := now.In(loc)
	s.reportCardLedger(ctx, time.Date(today.Year(), today.Month(), today.Day(), 23, 30, 0, 0, loc))
	kept := laterFor(s, "conv1")
	if len(kept) != 1 || !kept[0].Internal {
		t.Fatalf("expected 1 internal quiet relay in main conversation, got %+v", kept)
	}
	if !strings.Contains(kept[0].Text, "kb.project") {
		t.Fatalf("reportCardLedger omitted self-check summary:\n%s", kept[0].Text)
	}
	if len(f.pushed()) != pushesBefore {
		t.Fatal("reportCardLedger with self-check pushed to phone")
	}
}
