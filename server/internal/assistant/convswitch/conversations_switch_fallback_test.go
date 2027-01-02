package convswitch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type fallbackModelsHost struct {
	models.Host
	settings models.SettingsView
}

func (host *fallbackModelsHost) Settings(context.Context) models.SettingsView { return host.settings }

// Store reports no database: launcher discovery then takes the same empty-managed-launcher path as before.
func (host *fallbackModelsHost) Store() platform.Store          { return nil }
func (host *fallbackModelsHost) Lang(context.Context) i18n.Lang { return i18n.Lang("en") }
func (host *fallbackModelsHost) Logf(string, ...any)            {}

func TestLimitFallbackRechecksQueuedAgyToClaude(t *testing.T) {
	host := &fallbackModelsHost{}
	component := models.New(host)
	row := proto.Session{Launcher: "agy", TurnErrorKind: proto.TurnErrorUsageLimit}
	target := models.ConversationExecution{Machine: "server", Launcher: "claude"}
	for _, test := range []struct {
		saved []string
		want  bool
	}{
		{[]string{" claude "}, true},
		{[]string{"codex"}, false},
		{nil, false},
	} {
		host.settings = models.NewSettingsView("server", "", "", "agy", "", test.saved, false)
		allowed, known := component.LimitFallbackStillAllowed(t.Context(), models.ConversationExecution{Machine: "server", Launcher: "agy"}, target, row)
		if !known || allowed != test.want {
			t.Errorf("saved=%v: allowed=%t known=%t", test.saved, allowed, known)
		}
	}
}

// A usage-limit fallback's batch is due at its restore, or at its deadline while its forward switch waits in the busy
// queue; it is pending while its continuation is still to hand over, which no item state shows.
func TestLimitFallbackDueAndPending(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	item := func(outcome string) []ConversationSwitchItem {
		return []ConversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: outcome}}
	}
	fb := func(done, continued bool, restoreAt time.Time) *ConversationSwitchFallback {
		return &ConversationSwitchFallback{ResetsAt: now.Add(time.Hour), RestoreAt: restoreAt, Done: done, Continued: continued}
	}
	state := ConversationSwitchState{Batches: []ConversationSwitchBatch{
		{ID: "a", Items: item(Switched), Fallback: fb(false, true, now.Add(3*time.Hour))},
		{ID: "b", Items: item(Switched), Fallback: fb(false, true, now.Add(2*time.Hour))},
		{ID: "c", Items: item(Switched), Fallback: fb(true, true, now)},
		{ID: "d", Items: item(Switched)},
	}}
	if got := limitFallbackDue(state); !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("due: %v", got)
	}
	if limitFallbackPending(state) {
		t.Fatal("pending with every continuation handed over")
	}
	state.Batches[0].Fallback.Continued = false
	if !limitFallbackPending(state) {
		t.Fatal("a continuation still to hand over is not pending")
	}
	if got := limitFallbackDue(ConversationSwitchState{}); !got.IsZero() {
		t.Fatalf("due with no fallback: %v", got)
	}
}

type switchHealthModelsHost struct {
	models.Host
	store    platform.Store
	settings models.SettingsView
}

func (host *switchHealthModelsHost) Store() platform.Store { return host.store }
func (host *switchHealthModelsHost) Settings(context.Context) models.SettingsView {
	return host.settings
}
func (host *switchHealthModelsHost) Lang(context.Context) i18n.Lang        { return i18n.Lang("en") }
func (host *switchHealthModelsHost) Logf(string, ...any)                   {}
func (host *switchHealthModelsHost) Event(context.Context, map[string]any) {}
func (host *switchHealthModelsHost) NodeSessionsWhere(string, func(*proto.Session) bool) ([]proto.Session, int) {
	return nil, 0
}
func (host *switchHealthModelsHost) DeviceLayer() models.DeviceLayer         { return nil }
func (host *switchHealthModelsHost) PhysicalDeviceLayer() models.DeviceLayer { return nil }
func (host *switchHealthModelsHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{}
}

func TestSwitchHealthGatesBlockMatchingRouteModel(t *testing.T) {
	host := &switchHealthModelsHost{
		store:    &platformtest.MemStore{},
		settings: models.NewSettingsView("server", "", "", "claude", "", nil, false),
	}
	m := models.New(host)
	ctx := t.Context()
	m.RecordHealth(ctx, "box", "work", models.HealthResult{
		Agent: "claude", Model: "model-m", Kind: models.ErrKindModelRoute,
		Err: "API Error: 400 Model route not found for caller", Source: models.HealthSourceCheck,
	})

	if _, bad := UnusableForSwitchStart(ctx, m, "box", "work", "model-m"); !bad {
		t.Fatal("UnusableForSwitchStart admitted failed model M")
	}
	if _, bad := UnusableForSwitchStart(ctx, m, "box", "work", "model-s"); bad {
		t.Fatal("UnusableForSwitchStart blocked healthy sibling S")
	}

	op := &db.ConversationSwitch{OperationID: "op-1", CreatedAt: time.Now()}
	conv := &db.LogicalConversation{MachineID: "box", SessionID: "chat"}
	reject := func(error, bool) error { return errors.New("rejected") }
	if _, _, done, err := PrepareHealthBeforeHandoff(ctx, nil, m, conv, op, "box", "work", "model-m", time.Minute, nil, reject); !done || err == nil {
		t.Fatalf("PrepareHealthBeforeHandoff for failed model M = done %v err %v, want rejection", done, err)
	}
	if _, _, done, err := PrepareHealthBeforeHandoff(ctx, nil, m, conv, op, "box", "work", "model-s", time.Minute, nil, reject); done || err != nil {
		t.Fatalf("PrepareHealthBeforeHandoff for sibling S = done %v err %v, want pass", done, err)
	}

	if _, cancel, done, err := PrepareHealthBeforeRPC(ctx, m, op, "box", "work", "model-m", time.Minute, nil, reject); !done || err == nil {
		cancel()
		t.Fatalf("PrepareHealthBeforeRPC for failed model M = done %v err %v, want rejection", done, err)
	}
	if _, cancel, done, err := PrepareHealthBeforeRPC(ctx, m, op, "box", "work", "model-s", time.Minute, nil, reject); done || err != nil {
		cancel()
		t.Fatalf("PrepareHealthBeforeRPC for sibling S = done %v err %v, want pass", done, err)
	}
}
