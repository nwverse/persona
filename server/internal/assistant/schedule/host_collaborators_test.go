package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestNilCollaboratorsFailClosed verifies that omitting any construction Option, passing a nil Option,
// passing nil callbacks, or wiring a nil-returning models getter never panics and fails closed for
// security, origin, receipt-retention, workout-routing, knowledge, and model checks.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	workoutTask := Task{ID: "workout-1", WorkoutID: "wk-1", Space: "health"}
	ordinaryTask := Task{ID: "rt-1", Title: "Daily", Repeat: RepeatDaily}

	variants := []struct {
		name string
		c    *Component
	}{
		{name: "nil_component", c: nil},
		{name: "zero_component", c: &Component{}},
		{name: "omitted_options", c: New(nil)},
		{name: "explicit_nil_option", c: New(nil, nil)},
		{name: "new_with_features_nil_option", c: NewWithFeatures(nil, nil, nil, nil, nil)},
		{
			name: "all_nil_callbacks",
			c: New(
				nil,
				WithModels(nil),
				WithInboxAccess(nil, nil),
				WithInternalScheduleCaller(nil),
				WithWorkoutCollaborators(nil, nil),
				WithTaskKnowledge(nil),
				WithUnattendedChecks(nil, nil),
				WithDelayedWaitArmers(nil, nil),
				WithRuntimeCallbacks(nil, nil, nil, nil, nil, nil, nil),
				WithSpacePrivacy(nil, nil, nil, nil, nil),
				WithSpaceWorkspace(nil, nil, nil),
				WithSettingsQueries(nil, nil, nil, nil, nil),
				WithQuietArchive(nil),
			),
		},
		{
			name: "nil_returning_models_getter",
			c:    New(nil, WithModels(func() *models.Component { return nil })),
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.c

			if got := c.modelsComp(); got != nil {
				t.Fatalf("modelsComp() = %v, want nil", got)
			}
			if !c.isInboxModelCall(ctx, "mac", "sess", "") {
				t.Fatal("isInboxModelCall must fail closed (true) when unwired")
			}
			if origin, known := c.managerOriginDecision(ctx, "mac", "sess", "", false); origin != "" || known {
				t.Fatalf("managerOriginDecision = (%q, %v), want (\"\", false)", origin, known)
			}
			if !c.isInternalScheduleCaller(ctx, "mac", "sess") {
				t.Fatal("isInternalScheduleCaller must fail closed (true) when unwired")
			}
			if err := c.keepWorkoutReceipt(ctx, workoutTask); !errors.Is(err, errWorkoutUnavailable) {
				t.Fatalf("keepWorkoutReceipt(workout) = %v, want errWorkoutUnavailable", err)
			}
			if err := c.keepWorkoutReceipt(ctx, ordinaryTask); err != nil {
				t.Fatalf("keepWorkoutReceipt(ordinary) = %v, want nil", err)
			}
			if _, _, err := c.prepareWorkoutRun(ctx, workoutTask); !errors.Is(err, errWorkoutUnavailable) {
				t.Fatalf("prepareWorkoutRun(workout) = %v, want errWorkoutUnavailable", err)
			}
			if gotTask, routing, err := c.prepareWorkoutRun(ctx, ordinaryTask); err != nil || gotTask.ID != ordinaryTask.ID || routing.UsesOngoingChat() {
				t.Fatalf("prepareWorkoutRun(ordinary) = (%+v, %+v, %v), want passthrough", gotTask, routing, err)
			}
			if dir, enabled := c.taskKnowledge(ctx); dir != "" || enabled {
				t.Fatalf("taskKnowledge = (%q, %v), want (\"\", false)", dir, enabled)
			}
			if id, waking := c.activeExternalWatchWake("mac", "sess", now); id != "" || !waking {
				t.Fatalf("activeExternalWatchWake = (%q, %v), want (\"\", true) fail-closed", id, waking)
			}
			if !c.isInboxAgent("sess") {
				t.Fatal("isInboxAgent must fail closed (true) when unwired")
			}
			if c.isMuted("mac", "sess") {
				t.Fatal("isMuted must default to false when unwired")
			}
			if c.loadWork(ctx) {
				t.Fatal("loadWork must fail closed (false) when unwired")
			}
			if entry, ok := c.workEntry([2]string{"mac", "sess"}); ok || entry.WakeAt != nil || entry.Work.On != "" {
				t.Fatalf("workEntry = (%+v, %v), want zero/false", entry, ok)
			}
			if c.transientTriageOn(ctx) {
				t.Fatal("transientTriageOn must fail closed (false) when unwired")
			}

			// Space privacy gates must fail closed when unwired.
			if c.crossSpaceDenied(ctx, "", "") {
				t.Fatal("crossSpaceDenied(\"\", \"\") should stay false for same main space")
			}
			if c.crossSpaceDenied(ctx, "health", "health") {
				t.Fatal("crossSpaceDenied(\"health\", \"health\") should stay false for same space")
			}
			if !c.crossSpaceDenied(ctx, "", "health") {
				t.Fatal("crossSpaceDenied(\"\", \"health\") must fail closed (true) when unwired")
			}
			if !c.crossSpaceDenied(ctx, "health", "") {
				t.Fatal("crossSpaceDenied(\"health\", \"\") must fail closed (true) when unwired")
			}
			if !c.crossSpaceDenied(ctx, "health", "finance") {
				t.Fatal("crossSpaceDenied(\"health\", \"finance\") must fail closed (true) when unwired")
			}
			if sp, ok := c.selfSpace(ctx, ""); sp != "" || !ok {
				t.Fatalf("selfSpace(\"\") = (%q, %v), want (\"\", true)", sp, ok)
			}
			if sp, ok := c.selfSpace(ctx, "sess-1"); sp != "" || ok {
				t.Fatalf("selfSpace(\"sess-1\") = (%q, %v), want (\"\", false) fail-closed", sp, ok)
			}
			if !c.exitRedact(ctx, "sensitive", "sess-1", "") {
				t.Fatal("exitRedact(main) must fail closed (true) when unwired")
			}
			if !c.exitRedact(ctx, "sensitive", "sess-1", "health") {
				t.Fatal("exitRedact(health) must fail closed (true) when unwired")
			}
			wantTitle := i18n.T(i18n.En, "assistant-health.sensitive_notice_title")
			wantBody := i18n.T(i18n.En, "assistant-health.sensitive_notice_body")
			if title, body := c.redactedNotice(ctx, i18n.En, "health"); title != wantTitle || body != wantBody {
				t.Fatalf("redactedNotice = (%q, %q), want generic (%q, %q)", title, body, wantTitle, wantBody)
			}
			if err := c.confirmOutboundOrErr(ctx, "mac", "sess", "", "", "schedule_routine", "secret", "summary", json.RawMessage(`{}`), "nothing"); !errors.Is(err, errSpacePrivacyUnavailable) {
				t.Fatalf("confirmOutboundOrErr = %v, want errSpacePrivacyUnavailable", err)
			}

			// Space workspace collaborators must fail closed when unwired.
			if cwd, err := c.prepareSpace(ctx, "mac", ""); cwd != "" || !errors.Is(err, errSpaceWorkspaceUnavailable) {
				t.Fatalf("prepareSpace(main) = (%q, %v), want errSpaceWorkspaceUnavailable", cwd, err)
			}
			if cwd, err := c.prepareSpace(ctx, "mac", "health"); cwd != "" || !errors.Is(err, errSpaceWorkspaceUnavailable) {
				t.Fatalf("prepareSpace(health) = (%q, %v), want errSpaceWorkspaceUnavailable", cwd, err)
			}
			if cwd := c.spaceCwd(ctx, assistantwire.Device{ID: "mac", Home: "/home/user"}, "health"); cwd != "" {
				t.Fatalf("spaceCwd = %q, want \"\" when unwired", cwd)
			}
			if err := c.checkSpaceTaskCwd(ctx, "mac", "health", "/tmp"); !errors.Is(err, errSpaceWorkspaceUnavailable) {
				t.Fatalf("checkSpaceTaskCwd = %v, want errSpaceWorkspaceUnavailable", err)
			}
			if err := c.checkSpaceTaskCwd(ctx, "", "notes", ""); !errors.Is(err, errSpaceWorkspaceUnavailable) {
				t.Fatalf("checkSpaceTaskCwd(probe) = %v, want errSpaceWorkspaceUnavailable", err)
			}

			// Settings queries and quiet archive must fail closed when unwired.
			if got := c.settingsMachineID(ctx); got != "" {
				t.Fatalf("settingsMachineID = %q, want \"\"", got)
			}
			if mainID, known := c.knownMain(ctx); mainID != "" || known {
				t.Fatalf("knownMain = (%q, %v), want (\"\", false) fail-closed", mainID, known)
			}
			if mode := c.defaultPermissionMode(ctx); mode != "default" {
				t.Fatalf("defaultPermissionMode = %q, want \"default\" fail-closed", mode)
			}
			if err := c.missingAssistantMachine(ctx); !errors.Is(err, errAssistantMachineMissing) {
				t.Fatalf("missingAssistantMachine = %v, want errAssistantMachineMissing", err)
			}
			if to, ok := c.scheduleFailureTarget(ctx, ordinaryTask); to != "" || ok {
				t.Fatalf("scheduleFailureTarget = (%q, %v), want (\"\", false)", to, ok)
			}
			if archived, err := c.archiveQuietScheduledConversation(ctx, "mac", "sess", 1, now); archived || !errors.Is(err, errQuietArchiveUnavailable) {
				t.Fatalf("archiveQuietScheduledConversation = (%v, %v), want (false, errQuietArchiveUnavailable)", archived, err)
			}

			// Safe no-op one-way callbacks must not panic.
			c.armFanoutWake(DelayedWait{ID: "dw-1"}, true)
			c.armReceiptRecheck(DelayedWait{ID: "dw-2"}, true)
			c.publishSessions("mac")
			c.snapshotOld()
			taskCopy := ordinaryTask
			runCopy := ScheduleRun{ID: "run-1"}
			c.retargetFormerMainTask(ctx, &taskCopy, &runCopy)

			// Non-nil component model-dependent entry points fail closed with errModelsUnavailable / conservative defaults.
			if c != nil {
				if _, err := c.HasOwnModel(ctx, ordinaryTask); !errors.Is(err, errModelsUnavailable) {
					t.Fatalf("HasOwnModel = %v, want errModelsUnavailable", err)
				}
				if _, err := c.FollowupKeepsModel(ctx, "mac", "sess", &proto.MessageSource{Kind: proto.SourceFollowup}); !errors.Is(err, errModelsUnavailable) {
					t.Fatalf("FollowupKeepsModel = %v, want errModelsUnavailable", err)
				}
				if _, err := c.ResolveTaskTier(ctx, "fast", "mac", false); !errors.Is(err, errModelsUnavailable) {
					t.Fatalf("ResolveTaskTier = %v, want errModelsUnavailable", err)
				}
				if _, err := c.TaskBinding(ctx, ordinaryTask, "mac"); !errors.Is(err, errModelsUnavailable) {
					t.Fatalf("TaskBinding = %v, want errModelsUnavailable", err)
				}
				if _, err := c.TaskModelBaseline(ctx, ordinaryTask.ID, "mac"); !errors.Is(err, errModelsUnavailable) {
					t.Fatalf("TaskModelBaseline = %v, want errModelsUnavailable", err)
				}
				if _, err := c.CheckTaskLauncher(ctx, "mac", "claude"); !errors.Is(err, errModelsUnavailable) {
					t.Fatalf("CheckTaskLauncher = %v, want errModelsUnavailable", err)
				}
				if got := c.FallbackLaunchers(ctx, "", "mac"); got != nil {
					t.Fatalf("FallbackLaunchers = %v, want nil", got)
				}
				if got := c.boundRunProof(ctx, Task{ID: "t1", Repeat: RepeatDaily, RunSessionID: "s1", RunMachineID: "mac", RunLauncher: "claude"}.WithOwnerConfigTrust()); got != runUnproven {
					t.Fatalf("boundRunProof = %v, want runUnproven", got)
				}
				if c.workoutSessionMatchesBinding(ctx, "mac", "sess", assistantwire.ModelBinding{Provider: "launcher.claude"}) {
					t.Fatal("workoutSessionMatchesBinding must fail closed (false) when models is nil")
				}
				if got := c.taskGuardrailBlock(ctx, ordinaryTask, taskRunModel{effective: assistantwire.ModelBinding{Provider: "launcher.claude"}}, false); got != nil {
					t.Fatalf("taskGuardrailBlock = %v, want nil", got)
				}
				// recurringCallUnattended must fail closed when unattended checks / inbox access are unwired.
				if !c.LiveUnattended(ctx, "mac", "sess") {
					t.Fatal("LiveUnattended must fail closed (true) when unattended checks are unwired")
				}
				// MayBeMain must fail closed when knownMain is unwired.
				if !c.MayBeMain(ctx, "any-session") {
					t.Fatal("MayBeMain must fail closed (true) when knownMain is unwired")
				}
				// TaskSpaceAllowed must fail closed for custom spaces when checkSpaceTaskCwd is unwired.
				if c.TaskSpaceAllowed(ctx, "notes") {
					t.Fatal("TaskSpaceAllowed(\"notes\") must fail closed (false) when workspace collaborator is unwired")
				}
			}
		})
	}

	// Positive delegation checks: every wired option reaches its callback cleanly.
	t.Run("wired_options_delegate", func(t *testing.T) {
		var (
			fanoutArmed, receiptArmed, published, snapshotted, retargeted bool
		)
		mc := &models.Component{}
		c := New(
			nil,
			WithModels(func() *models.Component { return mc }),
			WithInboxAccess(
				func(_ context.Context, _, _, _ string) bool { return false },
				func(_ context.Context, _, _, _ string, _ bool) (string, bool) { return "inbox", true },
			),
			WithInternalScheduleCaller(func(context.Context, string, string) bool { return false }),
			WithWorkoutCollaborators(
				func(context.Context, Task) error { return nil },
				func(_ context.Context, task Task) (Task, WorkoutRouting, error) {
					task.Title = "routed"
					return task, WorkoutRouting{}, nil
				},
			),
			WithTaskKnowledge(func(context.Context) (string, bool) { return "/kb", true }),
			WithUnattendedChecks(
				func(string, string, time.Time) (assistantwire.ExternalWatchID, bool) { return "", false },
				func(string) bool { return false },
			),
			WithDelayedWaitArmers(
				func(DelayedWait, bool) { fanoutArmed = true },
				func(DelayedWait, bool) { receiptArmed = true },
			),
			WithRuntimeCallbacks(
				func(string, string) bool { return true },
				func(string) { published = true },
				func() { snapshotted = true },
				func(context.Context) bool { return true },
				func([2]string) (db.SessionWork, bool) {
					return db.SessionWork{Work: proto.WorkState{On: proto.WaitTransient}}, true
				},
				func(context.Context) bool { return true },
				func(context.Context, *Task, *ScheduleRun) { retargeted = true },
			),
			WithSpacePrivacy(
				func(_ context.Context, caller, target string) bool { return caller == "deny" && target == "secret" },
				func(_ context.Context, self string) (string, bool) { return "space-" + self, true },
				func(_ context.Context, _, _, space string) bool { return space == "secret" },
				func(_ context.Context, _ i18n.Lang, space string) (string, string) {
					return "title:" + space, "body:" + space
				},
				func(_ context.Context, _, _, _, _, tool, _, _ string, _ json.RawMessage, _ string) error {
					if tool == "blocked" {
						return errors.New("declined")
					}
					return nil
				},
			),
			WithSpaceWorkspace(
				func(_ context.Context, machine, space string) (string, error) {
					return "/" + machine + "/" + space, nil
				},
				func(_ context.Context, d assistantwire.Device, space string) string { return d.Home + "/" + space },
				func(_ context.Context, _, space, cwd string) error {
					if space == "bad" || cwd == "/forbidden" {
						return errors.New("invalid cwd")
					}
					return nil
				},
			),
			WithSettingsQueries(
				func(context.Context) string { return "mac-default" },
				func(context.Context) (string, bool) { return "main-conv", true },
				func(context.Context) string { return "plan" },
				func(context.Context) error { return errors.New("custom missing machine") },
				func(_ context.Context, t Task) (string, bool) { return "sup-" + t.ID, true },
			),
			WithQuietArchive(func(_ context.Context, _, _ string, _ int64, _ time.Time) (bool, error) {
				return true, nil
			}),
		)

		if c.modelsComp() != mc {
			t.Fatal("WithModels did not delegate")
		}
		if c.isInboxModelCall(ctx, "mac", "sess", "") {
			t.Fatal("WithInboxAccess isModelCall did not delegate")
		}
		if origin, ok := c.managerOriginDecision(ctx, "mac", "sess", "", false); origin != "inbox" || !ok {
			t.Fatalf("WithInboxAccess managerOriginDecision = (%q, %v)", origin, ok)
		}
		if c.isInternalScheduleCaller(ctx, "mac", "sess") {
			t.Fatal("WithInternalScheduleCaller did not delegate")
		}
		if err := c.keepWorkoutReceipt(ctx, workoutTask); err != nil {
			t.Fatalf("WithWorkoutCollaborators keepReceipt = %v", err)
		}
		if got, _, err := c.prepareWorkoutRun(ctx, workoutTask); err != nil || got.Title != "routed" {
			t.Fatalf("WithWorkoutCollaborators prepareRun = (%+v, %v)", got, err)
		}
		if dir, ok := c.taskKnowledge(ctx); dir != "/kb" || !ok {
			t.Fatalf("WithTaskKnowledge = (%q, %v)", dir, ok)
		}
		if _, waking := c.activeExternalWatchWake("mac", "sess", now); waking {
			t.Fatal("WithUnattendedChecks activeExternalWatchWake did not delegate")
		}
		if c.isInboxAgent("sess") {
			t.Fatal("WithUnattendedChecks isInboxAgent did not delegate")
		}
		if c.LiveUnattended(ctx, "mac", "sess") {
			t.Fatal("LiveUnattended should be false when all unattended checks return false")
		}
		if !c.isMuted("mac", "sess") || !c.loadWork(ctx) || !c.transientTriageOn(ctx) {
			t.Fatal("WithRuntimeCallbacks readers did not delegate")
		}
		if entry, ok := c.workEntry([2]string{"mac", "sess"}); !ok || entry.Work.On != proto.WaitTransient {
			t.Fatalf("WithRuntimeCallbacks workEntry = (%+v, %v)", entry, ok)
		}
		c.armFanoutWake(DelayedWait{ID: "dw-1"}, true)
		c.armReceiptRecheck(DelayedWait{ID: "dw-2"}, true)
		c.publishSessions("mac")
		c.snapshotOld()
		c.retargetFormerMainTask(ctx, &ordinaryTask, &ScheduleRun{})
		if !fanoutArmed || !receiptArmed || !published || !snapshotted || !retargeted {
			t.Fatalf("one-way callbacks not all invoked: fanout=%v receipt=%v publish=%v snap=%v retarget=%v",
				fanoutArmed, receiptArmed, published, snapshotted, retargeted)
		}
		if !c.crossSpaceDenied(ctx, "deny", "secret") || c.crossSpaceDenied(ctx, "", "notes") {
			t.Fatal("WithSpacePrivacy crossSpaceDenied did not delegate")
		}
		if sp, ok := c.selfSpace(ctx, "s1"); sp != "space-s1" || !ok {
			t.Fatalf("WithSpacePrivacy selfSpace = (%q, %v)", sp, ok)
		}
		if !c.exitRedact(ctx, "x", "s1", "secret") || c.exitRedact(ctx, "x", "s1", "open") {
			t.Fatal("WithSpacePrivacy exitRedact did not delegate")
		}
		if title, body := c.redactedNotice(ctx, i18n.En, "health"); title != "title:health" || body != "body:health" {
			t.Fatalf("WithSpacePrivacy redactedNotice = (%q, %q)", title, body)
		}
		if err := c.confirmOutboundOrErr(ctx, "mac", "s1", "", "", "ok", "", "", nil, ""); err != nil {
			t.Fatalf("WithSpacePrivacy confirmOutboundOrErr(ok) = %v", err)
		}
		if err := c.confirmOutboundOrErr(ctx, "mac", "s1", "", "", "blocked", "", "", nil, ""); err == nil {
			t.Fatal("WithSpacePrivacy confirmOutboundOrErr(blocked) did not delegate error")
		}
		if cwd, err := c.prepareSpace(ctx, "mac", "health"); err != nil || cwd != "/mac/health" {
			t.Fatalf("WithSpaceWorkspace prepareSpace = (%q, %v)", cwd, err)
		}
		if cwd := c.spaceCwd(ctx, assistantwire.Device{Home: "/h"}, "health"); cwd != "/h/health" {
			t.Fatalf("WithSpaceWorkspace spaceCwd = %q", cwd)
		}
		if err := c.checkSpaceTaskCwd(ctx, "mac", "notes", "/ok"); err != nil {
			t.Fatalf("WithSpaceWorkspace checkSpaceTaskCwd(ok) = %v", err)
		}
		if err := c.checkSpaceTaskCwd(ctx, "mac", "notes", "/forbidden"); err == nil {
			t.Fatal("WithSpaceWorkspace checkSpaceTaskCwd(forbidden) did not delegate error")
		}
		if got := c.settingsMachineID(ctx); got != "mac-default" {
			t.Fatalf("WithSettingsQueries settingsMachineID = %q", got)
		}
		if mainID, known := c.knownMain(ctx); mainID != "main-conv" || !known {
			t.Fatalf("WithSettingsQueries knownMain = (%q, %v)", mainID, known)
		}
		if c.MayBeMain(ctx, "other-conv") || !c.MayBeMain(ctx, "main-conv") {
			t.Fatal("MayBeMain did not delegate to WithSettingsQueries knownMain")
		}
		if mode := c.defaultPermissionMode(ctx); mode != "plan" {
			t.Fatalf("WithSettingsQueries defaultPermissionMode = %q", mode)
		}
		if err := c.missingAssistantMachine(ctx); err == nil || err.Error() != "custom missing machine" {
			t.Fatalf("WithSettingsQueries missingAssistantMachine = %v", err)
		}
		if to, ok := c.scheduleFailureTarget(ctx, ordinaryTask); to != "sup-rt-1" || !ok {
			t.Fatalf("WithSettingsQueries scheduleFailureTarget = (%q, %v)", to, ok)
		}
		if archived, err := c.archiveQuietScheduledConversation(ctx, "mac", "s1", 1, now); !archived || err != nil {
			t.Fatalf("WithQuietArchive = (%v, %v)", archived, err)
		}
	})
}
