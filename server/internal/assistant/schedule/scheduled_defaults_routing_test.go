package schedule

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

type scheduledDefaultsModelsHost struct {
	*modelsHostSK
}

func (*scheduledDefaultsModelsHost) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func (*scheduledDefaultsModelsHost) LogicalUpdatePick(context.Context, string, func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	return false, nil
}

type scheduledDefaultsRoutingHost struct {
	hostSK
	mu          sync.Mutex
	workoutRef  assistantwire.SessionRef
	started     []TaskExecution
	sourceSends []string
}

func (h *scheduledDefaultsRoutingHost) SpaceCwd(_ context.Context, _ assistantwire.Device, _ string) string {
	return ""
}

func (h *scheduledDefaultsRoutingHost) PrepareSpace(_ context.Context, _, space string) (string, error) {
	if space == identity.SpaceHealth {
		return "/health", nil
	}
	return "", nil
}

func (h *scheduledDefaultsRoutingHost) CheckSpaceTaskCwd(_ context.Context, _, _, _ string) error {
	return nil
}

func (h *scheduledDefaultsRoutingHost) GateRun(context.Context, Task) error { return nil }

func (h *scheduledDefaultsRoutingHost) PrepareWorkoutRun(_ context.Context, t Task) (Task, WorkoutRouting, error) {
	h.mu.Lock()
	ref := h.workoutRef
	h.mu.Unlock()
	if !t.HealthWorkoutReport() || ref.SessionID == "" {
		return t, WorkoutRouting{}, nil
	}
	t.MachineID, t.SessionID = ref.MachineID, ref.SessionID
	return t, DailyWorkoutRouting(nil), nil
}

func (h *scheduledDefaultsRoutingHost) DirectionTaskPrompt(_ context.Context, t Task, due, now time.Time, loc *time.Location, manual, kb bool) string {
	return TaskPrompt(t, due, now, loc, manual, kb, false)
}

func (h *scheduledDefaultsRoutingHost) SendModel(context.Context, string, string, map[string]any, i18n.Lang) error {
	return nil
}

func (h *scheduledDefaultsRoutingHost) ValidateTaskSelections(context.Context, string, string, map[string]any, bool) error {
	return nil
}

func (h *scheduledDefaultsRoutingHost) ClearConversationOriginDevice(string) {}

func (h *scheduledDefaultsRoutingHost) StartTaskConversation(_ context.Context, _ Task, _ string, ex TaskExecution, _ string) (proto.Session, error) {
	h.mu.Lock()
	h.started = append(h.started, ex)
	h.mu.Unlock()
	return proto.Session{MachineID: ex.MachineID, SessionID: "started-chat", Launcher: ex.Launcher, Model: ex.Model, Effort: ex.Effort}, nil
}

func (h *scheduledDefaultsRoutingHost) ScheduledWake(string, time.Time)              {}
func (h *scheduledDefaultsRoutingHost) TitleFixed(string, string, time.Time, string) {}
func (h *scheduledDefaultsRoutingHost) ScheduledTodoSnapshot(context.Context, Task, ScheduleRun) (ScheduleTodoSnapshot, bool) {
	return ScheduleTodoSnapshot{}, false
}
func (h *scheduledDefaultsRoutingHost) TaskOwnOrigin(context.Context, Task) bool { return false }
func (h *scheduledDefaultsRoutingHost) NewGuestSessionID() string                { return "guest-workout" }
func (h *scheduledDefaultsRoutingHost) SendUnknown(error) bool                   { return false }

func scheduledDefaultsDispatchFixture(t *testing.T) (*Component, *hubST, *scheduledDefaultsRoutingHost) {
	t.Helper()
	f := newFakeHubST().withMachine()
	f.launcherList = []proto.Launcher{
		{Name: "main-cli", Source: "zshrc", Agent: "claude"},
		{Name: "sched-cli", Source: "zshrc", Agent: "codex"},
		{Name: "workout-cli", Source: "zshrc", Agent: "codex"},
	}
	base := newTestServiceSK(t, f)
	stHost := base.host.(*hostST)
	mh := &modelsHostST{tagsModelHost: &tagsModelHost{&modelsTestHost{base: stHost.FakeBase}}, FakeBase: stHost.FakeBase, schedule: base}
	stHost.models = models.New(&scheduledDefaultsModelsHost{&modelsHostSK{mh}})
	stHost.models.AllowAllDiscovered(true)
	h := &scheduledDefaultsRoutingHost{}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
		var req struct{ Name string }
		_ = json.Unmarshal(raw, &req)
		efforts := []string{"low", "medium", "high"}
		switch req.Name {
		case "main-cli":
			return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{{ID: "main-model", Efforts: efforts}}}, nil
		case "sched-cli":
			return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{{ID: "sched-model", Efforts: efforts}, {ID: "tier-model", Efforts: efforts}}}, nil
		case "workout-cli":
			return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{{ID: "workout-model", Efforts: efforts}}}, nil
		default:
			return proto.LauncherModels{}, nil
		}
	})
	f.answerNode(assistantwire.DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var req struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &req)
		if req.SessionID != "" {
			h.mu.Lock()
			h.sourceSends = append(h.sourceSends, req.SessionID)
			h.mu.Unlock()
		}
		return map[string]any{"ok": true}, nil
	})
	setModel(t, base, "assistant", assistantwire.ModelBinding{Provider: "launcher.main-cli", Model: "main-model", Effort: "high"})
	putTierProfiles(t, base, "economy", map[string]models.ModelTier{
		"fast": {Launcher: "sched-cli", Model: "tier-model", Effort: "low"},
	}, nil)
	base.host.(*hostST).serviceHostStub = serviceHostStub{h}
	return base, f, h
}

func TestScheduleDefaultAndWorkoutDefaultRuntimeRouting(t *testing.T) {
	ctx := t.Context()
	c, f, h := scheduledDefaultsDispatchFixture(t)
	now := time.Now().UTC()

	followup := Task{ID: "fu_modeless", Title: "Check status", Prompt: "Check status", Repeat: RepeatOnce, At: now, Enabled: true}
	tiered := Task{ID: "fu_tiered", Title: "Tiered follow-up", Prompt: "Check tier", Repeat: RepeatOnce, At: now, Enabled: true, Tier: "fast"}
	workout := Task{ID: "workout-abc", WorkoutID: "abc", Title: "Morning run", Prompt: "Analyze workout", Repeat: RepeatOnce, At: now, Enabled: true, Space: identity.SpaceHealth}
	workout2 := Task{ID: "workout-def", WorkoutID: "def", Title: "Evening ride", Prompt: "Analyze workout", Repeat: RepeatOnce, At: now, Enabled: true, Space: identity.SpaceHealth}
	setTasks(c, followup, tiered, workout, workout2)

	// 1. Unset: both model-less follow-up and workout report inherit main chat, and HasOwnModel stays false.
	if own, err := c.HasOwnModel(ctx, followup); err != nil || own {
		t.Fatalf("HasOwnModel(followup) unset = %v, %v, want false", own, err)
	}
	if own, err := c.HasOwnModel(ctx, workout); err != nil || own {
		t.Fatalf("HasOwnModel(workout) unset = %v, %v, want false", own, err)
	}
	for _, task := range []Task{followup, workout} {
		ex, err := c.TaskExecution(ctx, task, true)
		if err != nil {
			t.Fatalf("unset TaskExecution(%s): %v", task.ID, err)
		}
		if ex.Launcher != "main-cli" || ex.Model != "main-model" || ex.Effort != "high" {
			t.Fatalf("unset %s routed to %+v, want main-cli/main-model/high", task.ID, ex)
		}
	}

	// 2. Configure independent schedule.default and health.workout; main chat stays untouched.
	setModel(t, c, models.PurposeScheduleDefault, assistantwire.ModelBinding{Provider: "launcher.sched-cli", Model: "sched-model", Effort: "low"})
	setModel(t, c, models.PurposeWorkoutReport, assistantwire.ModelBinding{Provider: "launcher.workout-cli", Model: "workout-model", Effort: "medium"})

	if own, err := c.HasOwnModel(ctx, followup); err != nil || !own {
		t.Fatalf("HasOwnModel(followup) set = %v, %v, want true", own, err)
	}
	if own, err := c.HasOwnModel(ctx, workout); err != nil || !own {
		t.Fatalf("HasOwnModel(workout) set = %v, %v, want true", own, err)
	}
	if mainB, err := c.host.Models().ResolveModel(ctx, "assistant"); err != nil || mainB.Provider != "launcher.main-cli" || mainB.Model != "main-model" {
		t.Fatalf("main chat binding changed: %+v, %v", mainB, err)
	}

	// Model-less follow-up routes to schedule.default; explicit-tier task still uses its tier; workout uses health.workout.
	if ex, err := c.TaskExecution(ctx, followup, true); err != nil || ex.Launcher != "sched-cli" || ex.Model != "sched-model" || ex.Effort != "low" {
		t.Fatalf("followup routed to %+v, err=%v", ex, err)
	}
	if ex, err := c.TaskExecution(ctx, tiered, true); err != nil || ex.Launcher != "sched-cli" || ex.Model != "tier-model" || ex.Effort != "low" {
		t.Fatalf("tiered task routed to %+v, err=%v", ex, err)
	}
	if ex, err := c.TaskExecution(ctx, workout, true); err != nil || ex.Launcher != "workout-cli" || ex.Model != "workout-model" || ex.Effort != "medium" {
		t.Fatalf("workout routed to %+v, err=%v", ex, err)
	}

	// 3. End-to-end dispatch: workout with an existing Health chat on main-cli (no matching pick) must NOT silently
	//    continue on main-cli; it starts a Health conversation on workout-cli/workout-model instead.
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "health-main-chat", Assistant: true, Cwd: "/health", Launcher: "main-cli", Model: "main-model", Space: identity.SpaceHealth})
	h.mu.Lock()
	h.workoutRef = assistantwire.SessionRef{MachineID: "server", SessionID: "health-main-chat"}
	h.mu.Unlock()

	res := c.runTaskOnce(workout, now, now, false, false, 0, &scheduledDispatchTracker{ctx: ctx})
	if res.err != nil || !res.handled {
		t.Fatalf("workout dispatch with mismatched Health chat failed: %+v", res)
	}
	h.mu.Lock()
	startedCount, sourceCount := len(h.started), len(h.sourceSends)
	var firstStarted TaskExecution
	if startedCount > 0 {
		firstStarted = h.started[0]
	}
	h.mu.Unlock()
	if sourceCount != 0 || startedCount != 1 || firstStarted.Launcher != "workout-cli" || firstStarted.Model != "workout-model" || firstStarted.Effort != "medium" {
		t.Fatalf("mismatched Health chat: sourceSends=%d started=%+v, want fresh start on workout-cli/workout-model/medium", sourceCount, firstStarted)
	}

	// 4. When the existing Health chat already carries a matching model_pick, the workout report continues in it.
	seeded := proto.Session{MachineID: "server", SessionID: "health-workout-chat", Assistant: true, Cwd: "/health", Launcher: "workout-cli", Model: "workout-model", Effort: "medium", Space: identity.SpaceHealth}
	c.host.Models().KeepStartPick(ctx, &seeded, "workout-cli", "workout-model", "medium", "", "", true)
	f.setSessions("server", seeded)
	h.mu.Lock()
	h.workoutRef = assistantwire.SessionRef{MachineID: "server", SessionID: "health-workout-chat"}
	h.started = nil
	h.sourceSends = nil
	h.mu.Unlock()

	res = c.runTaskOnce(workout2, now, now, false, false, 0, &scheduledDispatchTracker{ctx: ctx})
	if res.err != nil || !res.handled {
		t.Fatalf("workout dispatch with matching Health chat failed: %+v", res)
	}
	h.mu.Lock()
	startedCount, sourceSends := len(h.started), append([]string(nil), h.sourceSends...)
	h.mu.Unlock()
	if startedCount != 0 || len(sourceSends) != 1 || sourceSends[0] != "health-workout-chat" {
		t.Fatalf("matching Health chat: started=%d sourceSends=%v, want continuation in health-workout-chat", startedCount, sourceSends)
	}
}
