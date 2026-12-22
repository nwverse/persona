package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

type meetingHealthPluginStore struct {
	*intakeTestStore
	healthtell.TellStore
}

func newMeetingHealthPluginStore() *meetingHealthPluginStore {
	return &meetingHealthPluginStore{
		intakeTestStore: &intakeTestStore{},
		TellStore:       &healthTellMemStore{},
	}
}

func (st *meetingHealthPluginStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return st.intakeTestStore.memStore.UpdateSetting(ctx, key, edit)
}

func TestMeetingAndHealthPluginsDefaultOffUpgradeAndLifecycle(t *testing.T) {
	if !recordinghost.InBuild(moduleswitch.Set{}) || !healthhost.InBuild(moduleswitch.Set{}) {
		t.Skip("recording and health modules must both be compiled in for lifecycle test")
	}

	ctx := t.Context()
	now := time.Now().Truncate(time.Second)
	dir := t.TempDir()
	seedModuleOffRecordings(t, dir, now)
	beforeFiles := moduleOffFiles(t, dir)

	st := newMeetingHealthPluginStore()
	// Pre-populate legacy upgrade data: historical health tells, health scheduled task,
	// legacy recording/meeting settings, and an old modules row without explicit recording/health choice.
	if _, _, err := st.InsertHealthTell(ctx, db.HealthTell{
		ID:       "tell_legacy_001",
		ClientID: "legacy-tell-client-1",
		Text:     "drank 500ml water",
		Source:   "shortcut",
	}); err != nil {
		t.Fatal(err)
	}
	legacyTask := schedule.Task{
		ID:        "workout-legacy-1",
		WorkoutID: "11111111-1111-4111-8111-111111111111",
		Title:     "Morning run",
		Prompt:    "Summarize workout",
		Repeat:    schedule.RepeatOnce,
		At:        now.Add(-5 * time.Minute),
		Enabled:   true,
		Space:     SpaceHealth,
		CreatedBy: "device",
		CreatedAt: now.Add(-10 * time.Minute),
	}
	if err := st.PutSetting(ctx, "assistant.tasks", []schedule.Task{legacyTask}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, modulesKey, ModuleSwitch{Disabled: []string{"lark"}}); err != nil {
		t.Fatal(err)
	}

	var active *Service
	closeActive := func() {
		if active != nil {
			active.knowledge.End()
			active = nil
		}
	}
	t.Cleanup(closeActive)

	newMgr := func() *Service {
		closeActive()
		f := healthHub()
		f.mu.Lock()
		f.hello.KB = &KBSettings{}
		f.mu.Unlock()
		off := ReadModuleSwitch(ctx, st, t.Logf)
		s := withSettings(t, f, New(Options{
			ID:         "assistant",
			Hub:        f,
			Store:      func() Store { return st },
			Logf:       testLogf(t),
			KB:         &knowledge.Options{Dir: dir},
			ModulesOff: off,
		}))
		active = s
		return s
	}

	modulesReq := func(s *Service, method, body string) assistantwire.ModuleSwitchView {
		t.Helper()
		r := httptest.NewRequest(method, assistantwire.ModulesPath, strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, "assistant")
		r.Header.Set(RoleHeader, roleFull)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var view assistantwire.ModuleSwitchView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatalf("%s %s = %d %s", method, assistantwire.ModulesPath, w.Code, w.Body)
		}
		return view
	}

	// 1. Default / upgrade without explicit choice: both recording and health stay OFF even with old data.
	t.Run("default_and_upgrade_stay_off_with_data_kept", func(t *testing.T) {
		freshOff := ReadModuleSwitch(ctx, &memStore{}, t.Logf)
		if !slices.Contains(freshOff, recordinghost.ModuleID) || !slices.Contains(freshOff, healthhost.ModuleID) {
			t.Fatalf("fresh install ReadModuleSwitch = %v, want recording and health off", freshOff)
		}
		if !slices.Contains(modapi.OptInModules(), recordinghost.ModuleID) || !slices.Contains(modapi.OptInModules(), healthhost.ModuleID) {
			t.Fatalf("OptInModules = %v, want recording and health", modapi.OptInModules())
		}

		s := newMgr()
		if s.recordingOn() || s.healthOn() {
			t.Fatalf("upgrade with old data auto-enabled modules: recordingOn=%v healthOn=%v", s.recordingOn(), s.healthOn())
		}
		feats := s.moduleFeatures()
		if !slices.Contains(feats, "modules") || slices.Contains(feats, "module.recording") || slices.Contains(feats, "module.health") {
			t.Fatalf("default moduleFeatures = %v, want modules without recording/health", feats)
		}

		view := modulesReq(s, http.MethodGet, "")
		if !slices.Contains(view.OptIn, "recording") || !slices.Contains(view.OptIn, "health") {
			t.Fatalf("modules view opt_in = %v, want recording and health", view.OptIn)
		}
		if slices.Contains(view.Loaded, "recording") || slices.Contains(view.Loaded, "health") {
			t.Fatalf("modules view loaded = %v, want neither recording nor health", view.Loaded)
		}
		if view.RestartRequired {
			t.Fatalf("clean startup reported restart_required=true: %+v", view)
		}

		// Direct calls to disabled write routes answer 404.
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v1/recordings", ""},
			{http.MethodPost, "/api/v1/assistant/health/tell", `{"client_id":"off-tell-client-1","text":"hi"}`},
			{http.MethodPost, "/api/v1/assistant/health/workouts", `{}`},
			{http.MethodGet, "/api/v1/assistant/health/intake", ""},
		} {
			if w := intakeHTTP(s, tc.method, tc.path, tc.body, roleFull); w.Code != http.StatusNotFound {
				t.Errorf("%s %s while off = %d, want 404", tc.method, tc.path, w.Code)
			}
		}

		// New Health conversation is refused while health is off.
		if _, err := s.Start(ctx, StartParams{Space: SpaceHealth, Text: "sleep check"}); err == nil {
			t.Error("Start(SpaceHealth) succeeded while health is off")
		}
		// Creating a scheduled task in Health space is refused while health is off.
		if s.schedule().TaskSpaceAllowed(ctx, SpaceHealth) {
			t.Error("TaskSpaceAllowed(SpaceHealth) = true while health is off")
		}
		// Due Health scheduled task is held without running or deleting.
		s.schedule().RunDue(ctx, now)
		tasks, _, _, err := s.schedule().PeekSchedule(ctx)
		if err != nil || len(tasks) != 1 || !tasks[0].Enabled || !tasks[0].LastRun.IsZero() {
			t.Fatalf("Health scheduled task changed while health was off: err=%v tasks=%+v", err, tasks)
		}
		// Manual run of a Health scheduled task is refused.
		if _, err := s.schedule().RunTaskNow(ctx, legacyTask.ID, now); err == nil {
			t.Error("RunTaskNow on Health task succeeded while health is off")
		}
		// Pending health_tell row stays intact (not consumed or dropped).
		pending, err := st.HealthTellsPending(ctx, 10)
		if err != nil || len(pending) != 1 || pending[0].ID != "tell_legacy_001" {
			t.Fatalf("pending health tells = %v (err=%v), want preserved legacy row", pending, err)
		}

		// Historical data stays readable and byte-for-byte unchanged, and Health privacy policy stays active.
		if code, out := moduleOffRequest(t, s, http.MethodGet, "/api/v1/kb/recordings"); code != http.StatusOK || !strings.Contains(string(out["items"]), moduleOffRec) {
			t.Fatalf("retained recordings list while off: code=%d items=%s", code, out["items"])
		}
		if after := moduleOffFiles(t, dir); len(after) != len(beforeFiles) {
			t.Fatalf("retained recording files changed while off: before=%d after=%d", len(beforeFiles), len(after))
		}
		if w := intakeHTTP(s, http.MethodGet, "/api/v1/assistant?space=health", "", roleFull); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sleep-000-0000"`) {
			t.Fatalf("retained health conversations unreadable while off: %d %s", w.Code, w.Body)
		}
		if p := s.trackPolicy(ctx, SpaceHealth); !p.ConfirmOutbound || !p.Redact {
			t.Fatalf("health privacy policy weakened while off: %+v", p)
		}
		if title, body := s.redactedNotice(ctx, "en", SpaceHealth); title == "" || body == "" {
			t.Fatalf("health redacted notice empty while off: %q / %q", title, body)
		}
	})

	// 2. Single-enable recording only -> saved with restart_required, active after restart while health stays off.
	t.Run("single_enable_recording_only", func(t *testing.T) {
		s := newMgr()
		view := modulesReq(s, http.MethodPut, `{"module":"recording","state":"enabled"}`)
		if !view.RestartRequired || !slices.Contains(view.Enabled, "recording") || slices.Contains(view.Loaded, "recording") {
			t.Fatalf("cold enable recording view = %+v, want enabled+!loaded+restart_required", view)
		}
		if s.recordingOn() {
			t.Fatal("cold module recording activated before restart")
		}

		// Restart with persisted choice.
		restarted := newMgr()
		if !restarted.recordingOn() || restarted.healthOn() {
			t.Fatalf("after recording-only restart: recordingOn=%v healthOn=%v", restarted.recordingOn(), restarted.healthOn())
		}
		feats := restarted.moduleFeatures()
		if !slices.Contains(feats, "module.recording") || slices.Contains(feats, "module.health") {
			t.Fatalf("recording-only features = %v", feats)
		}
		if w := intakeHTTP(restarted, http.MethodGet, "/api/v1/recordings", "", roleFull); w.Code == http.StatusNotFound {
			t.Fatalf("GET /api/v1/recordings returned 404 when recording enabled")
		}
		if w := intakeHTTP(restarted, http.MethodPost, "/api/v1/assistant/health/tell", `{"client_id":"rec-only-tell-1","text":"hi"}`, roleFull); w.Code != http.StatusNotFound {
			t.Fatalf("POST health/tell = %d while only recording enabled, want 404", w.Code)
		}
	})

	// 3. Single-enable health only (disable recording, enable health) -> health on, recording off after restart.
	t.Run("single_enable_health_only", func(t *testing.T) {
		s := newMgr()
		_ = modulesReq(s, http.MethodPut, `{"module":"recording","state":"disabled"}`)
		view := modulesReq(s, http.MethodPut, `{"module":"health","state":"enabled"}`)
		if !view.RestartRequired || !slices.Contains(view.Enabled, "health") || slices.Contains(view.Enabled, "recording") {
			t.Fatalf("switch to health-only view = %+v", view)
		}

		restarted := newMgr()
		if restarted.recordingOn() || !restarted.healthOn() {
			t.Fatalf("after health-only restart: recordingOn=%v healthOn=%v", restarted.recordingOn(), restarted.healthOn())
		}
		feats := restarted.moduleFeatures()
		if slices.Contains(feats, "module.recording") || !slices.Contains(feats, "module.health") {
			t.Fatalf("health-only features = %v", feats)
		}
		if !restarted.schedule().TaskSpaceAllowed(ctx, SpaceHealth) {
			t.Fatal("TaskSpaceAllowed(SpaceHealth) = false when health is enabled")
		}
		if w := intakeHTTP(restarted, http.MethodPost, "/api/v1/assistant/health/tell", `{"client_id":"health-only-tell-1","text":"note"}`, roleFull); w.Code != http.StatusAccepted {
			t.Fatalf("POST health/tell = %d %s when health enabled, want 202", w.Code, w.Body)
		}
		if w := intakeHTTP(restarted, http.MethodGet, "/api/v1/recordings", "", roleFull); w.Code != http.StatusNotFound {
			t.Fatalf("GET /api/v1/recordings = %d while only health enabled, want 404", w.Code)
		}
	})

	// 4. Dual-enable -> both on; then disable both while running -> in-flight data safe & persists off after restart.
	t.Run("dual_enable_then_disable_preserves_data_across_restart", func(t *testing.T) {
		s := newMgr()
		_ = modulesReq(s, http.MethodPut, `{"module":"recording","state":"enabled"}`)
		both := newMgr()
		if !both.recordingOn() || !both.healthOn() {
			t.Fatalf("dual enable failed: recordingOn=%v healthOn=%v", both.recordingOn(), both.healthOn())
		}
		feats := both.moduleFeatures()
		if !slices.Contains(feats, "module.recording") || !slices.Contains(feats, "module.health") {
			t.Fatalf("dual enable features = %v", feats)
		}

		// Disable both while active: running instance keeps serving until restart (cold reload, no abrupt drop).
		v1 := modulesReq(both, http.MethodPut, `{"module":"recording","state":"disabled"}`)
		v2 := modulesReq(both, http.MethodPut, `{"module":"health","state":"disabled"}`)
		if !v1.RestartRequired || !v2.RestartRequired {
			t.Fatalf("cold disable did not report restart_required: v1=%+v v2=%+v", v1, v2)
		}
		if !both.recordingOn() || !both.healthOn() {
			t.Fatal("cold disable tore down running modules before restart")
		}

		// Restart: both are off again and all historical & in-flight data remain intact.
		afterOff := newMgr()
		if afterOff.recordingOn() || afterOff.healthOn() {
			t.Fatalf("modules stayed on after disable+restart: recordingOn=%v healthOn=%v", afterOff.recordingOn(), afterOff.healthOn())
		}
		if code, out := moduleOffRequest(t, afterOff, http.MethodGet, "/api/v1/kb/recordings/"+moduleOffPending); code != http.StatusOK {
			t.Fatalf("pending recording detail after disable+restart = %d", code)
		} else {
			var d kb.Detail
			_ = json.Unmarshal(out["detail"], &d)
			if d.Paused != kb.PausedModuleOff {
				t.Fatalf("pending recording paused = %q, want %q", d.Paused, kb.PausedModuleOff)
			}
		}
		pending, err := st.HealthTellsPending(ctx, 10)
		if err != nil || len(pending) < 2 {
			t.Fatalf("pending health tells lost after disable+restart: err=%v rows=%+v", err, pending)
		}
		tasks, _, _, err := afterOff.schedule().PeekSchedule(ctx)
		if err != nil || len(tasks) != 1 || tasks[0].ID != legacyTask.ID {
			t.Fatalf("health scheduled task lost after disable+restart: err=%v tasks=%+v", err, tasks)
		}
		// Unrelated modules (e.g. captures) remain unaffected; explicit lark disable choice stays preserved.
		afterView := modulesReq(afterOff, http.MethodGet, "")
		if !slices.Contains(afterView.Disabled, "lark") {
			t.Fatalf("unrelated explicit disabled choice lost: %+v", afterView)
		}
	})
}

func TestExistingHealthConversationWritesAndRecoveryBlockedWhileHealthOff(t *testing.T) {
	if !healthhost.InBuild(moduleswitch.Set{}) {
		t.Skip("health module must be compiled in")
	}
	ctx := t.Context()
	st := newMeetingHealthPluginStore()
	// Seed a pending health_tell row and a kept/undelivered owner message for an existing Health conversation
	// ("sleep-000-0000" from healthHub()) before Health is switched off.
	if _, _, err := st.InsertHealthTell(ctx, db.HealthTell{
		ID:       "tell_existing_1",
		ClientID: "existing-tell-1",
		Text:     "ate 30g protein",
		Source:   "shortcut",
	}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-2 * time.Minute)
	keptHealth := map[string][]keptMessage{
		"sleep-000-0000": {{
			ID:      "msg-health-pending-1",
			Machine: "server",
			Session: "sleep-000-0000",
			Params:  map[string]any{"session_id": "sleep-000-0000", "text": "follow up on sleep", "client_msg_id": "msg-health-pending-1"},
			At:      past,
			State:   "waiting",
			NextAt:  past,
		}},
	}
	if err := st.PutSetting(ctx, "assistant.undelivered", keptHealth); err != nil {
		t.Fatal(err)
	}

	// Start manager with health OFF (default opt-in).
	fOff := healthHub()
	sOff := withSettings(t, fOff, New(Options{
		ID:         "assistant",
		Hub:        fOff,
		Store:      func() Store { return st },
		Logf:       testLogf(t),
		ModulesOff: []string{healthhost.ModuleID},
	}))
	if sOff.healthOn() {
		t.Fatal("health module should be off")
	}

	// 1. Continuing an existing Health conversation via SendParams / sendOnce / KeepUndelivered is refused.
	if _, err := sOff.SendParams(ctx, SendParams{
		MachineID: "server",
		SessionID: "sleep-000-0000",
		Params:    map[string]any{"session_id": "sleep-000-0000", "text": "continue health chat", "client_msg_id": "c-health-1"},
	}); err == nil || !strings.Contains(err.Error(), "health module is disabled") {
		t.Fatalf("SendParams on existing Health chat while off = %v, want health module is disabled", err)
	}
	if err := sOff.sendOnce(ctx, "server", map[string]any{"session_id": "sleep-000-0000", "text": "direct sendOnce"}); err == nil || !strings.Contains(err.Error(), "health module is disabled") {
		t.Fatalf("sendOnce on existing Health chat while off = %v, want health module is disabled", err)
	}
	if _, err := sOff.keptMessages().KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
		MachineID: "server",
		SessionID: "sleep-000-0000",
		Params:    map[string]any{"client_msg_id": "c-health-keep", "text": "keep while off"},
	}); err == nil || !strings.Contains(err.Error(), "health module is disabled") {
		t.Fatalf("KeepUndelivered on existing Health chat while off = %v, want health module is disabled", err)
	}

	// 2. Normal non-Health conversation ("main-0000-0000") continues to work normally.
	if params, err := sOff.SendParams(ctx, SendParams{
		MachineID: "server",
		SessionID: "main-0000-0000",
		Params:    map[string]any{"session_id": "main-0000-0000", "text": "ordinary chat still works", "client_msg_id": "c-main-1"},
	}); err != nil || params == nil {
		t.Fatalf("SendParams on normal chat while health off failed: params=%v err=%v", params, err)
	}

	// 3. Pending kept owner message on Health conversation is held (not delivered, not failed, not dropped).
	sOff.keptMessages().RunKeptPass(ctx, time.Now())
	if len(fOff.sentOnce) != 0 {
		t.Fatalf("undelivered Pass sent to Health conversation while health off: %+v", fOff.sentOnce)
	}
	if !sOff.keptMessages().HasWaiting("sleep-000-0000") {
		t.Fatal("pending Health kept message was dropped instead of preserved while health off")
	}

	// 4. Direct TellRound does not deliver pending health_tell rows while health is off.
	if advanced := sOff.healthTell().TellRound(ctx, st); advanced {
		t.Fatal("TellRound advanced while health module is off")
	}
	if pending, err := st.HealthTellsPending(ctx, 10); err != nil || len(pending) != 1 || pending[0].ID != "tell_existing_1" {
		t.Fatalf("pending health_tell altered while off: err=%v rows=%+v", err, pending)
	}

	// 5. Interrupted turn recovery on existing Health conversation is skipped with zero node calls.
	sOff.turnResumeComponent().RecoverOne(ctx, db.TurnExecution{
		Machine:     "server",
		Session:     "sleep-000-0000",
		ClientMsgID: "interrupted-health-turn",
		State:       db.TurnRunning,
	})
	if len(fOff.sentOnce) != 0 {
		t.Fatalf("turnresume dispatched write to Health conversation while health off: %+v", fOff.sentOnce)
	}

	// 6. Historical Health conversation list remains readable.
	if w := intakeHTTP(sOff, http.MethodGet, "/api/v1/assistant?space=health", "", roleFull); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sleep-000-0000"`) {
		t.Fatalf("existing Health conversations not readable while off: %d %s", w.Code, w.Body)
	}

	// 7. Re-enabling Health restores SendParams on the existing Health conversation.
	fOn := healthHub()
	sOn := withSettings(t, fOn, New(Options{
		ID:    "assistant",
		Hub:   fOn,
		Store: func() Store { return st },
		Logf:  testLogf(t),
	}))
	if params, err := sOn.SendParams(ctx, SendParams{
		MachineID: "server",
		SessionID: "sleep-000-0000",
		Params:    map[string]any{"session_id": "sleep-000-0000", "text": "health re-enabled", "client_msg_id": "c-health-2"},
	}); err != nil || params == nil {
		t.Fatalf("SendParams on existing Health chat after re-enable failed: params=%v err=%v", params, err)
	}
}
