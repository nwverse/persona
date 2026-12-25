package assembly

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/pageroutine"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistant/workouts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// Models collaborator ports (DirectionPort, ConversationPolicyPort, WorkflowBudgetPort) are explicit compile-time
// interfaces wired via constructor options (no optional host type assertions). Drive the real assembly adapter through
// each interface directly and verify NewModels fails fast when any required port is omitted.
func TestModelsHostExplicitPorts(t *testing.T) {
	ctx := t.Context()
	controller := &workflowbudget.Controller{}
	var changed string
	var visitorMachine, visitorSession string
	var allowedPurpose string
	var resumed assistantwire.WorkflowID
	h := modelsHost{modelsPorts: modelsPorts{
		ModelPickChanged: func(_ context.Context, sid string) { changed = sid },
		IsVisitorConversation: func(_ context.Context, machine, sid string) bool {
			visitorMachine, visitorSession = machine, sid
			return true
		},
		ModelPurposeAllowed: func(_ context.Context, purpose string) bool {
			allowedPurpose = purpose
			return false
		},
		WorkflowBudgetController: func() *workflowbudget.Controller { return controller },
		OnWorkflowBudgetResumed: func(_ context.Context, wf assistantwire.WorkflowID) {
			resumed = wf
		},
		IsDirectionLead: func(_ context.Context, sid string) bool { return sid == "lead-1" },
		DirectionLeads:  func(context.Context) []string { return []string{"lead-1"} },
		DirectionPinPick: func(_ context.Context, machine, sid string) (models.ModelPick, bool) {
			return models.ModelPick{MachineID: machine, Launcher: "claude", Model: "sonnet"}, sid == "lead-1"
		},
		SwitchAllConversation: func(_ context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
			return sid, assistantwire.ModelConversationRoleSupervisor, "code"
		},
		FollowAcrossAgents: func(context.Context) bool { return true },
	}}

	var policy models.ConversationPolicyPort = h
	policy.ModelPickChanged(ctx, "side-1")
	if changed != "side-1" {
		t.Fatalf("ModelPickChanged saw %q, want side-1", changed)
	}
	if !policy.IsVisitorConversation(ctx, "machine-1", "side-1") || visitorMachine != "machine-1" || visitorSession != "side-1" {
		t.Fatalf("IsVisitorConversation did not delegate: %q/%q", visitorMachine, visitorSession)
	}
	if policy.ModelPurposeAllowed(ctx, "review") || allowedPurpose != "review" {
		t.Fatalf("ModelPurposeAllowed saw %q, want review and false", allowedPurpose)
	}
	title, role, purpose := policy.SwitchAllConversation(ctx, "machine-1", "lead-1")
	if title != "lead-1" || role != assistantwire.ModelConversationRoleSupervisor || purpose != "code" {
		t.Fatalf("SwitchAllConversation = %q, %q, %q", title, role, purpose)
	}
	if !policy.FollowAcrossAgents(ctx) {
		t.Fatal("FollowAcrossAgents did not delegate")
	}

	var budget models.WorkflowBudgetPort = h
	if budget.WorkflowBudgetController() != controller {
		t.Fatal("WorkflowBudgetController did not return the port's controller")
	}
	budget.OnWorkflowBudgetResumed(ctx, assistantwire.WorkflowID("wf-1"))
	if resumed != assistantwire.WorkflowID("wf-1") {
		t.Fatalf("OnWorkflowBudgetResumed saw %q, want wf-1", resumed)
	}

	var directions models.DirectionPort = h
	if !directions.IsDirectionLead(ctx, "lead-1") || directions.IsDirectionLead(ctx, "side-1") {
		t.Fatal("IsDirectionLead did not delegate")
	}
	if got := directions.DirectionLeads(ctx); len(got) != 1 || got[0] != "lead-1" {
		t.Fatalf("DirectionLeads = %v, want [lead-1]", got)
	}
	if pick, ok := directions.DirectionPinPick(ctx, "machine-1", "lead-1"); !ok || pick.Launcher != "claude" || pick.Model != "sonnet" {
		t.Fatalf("DirectionPinPick = %+v ok=%v, want claude/sonnet", pick, ok)
	}

	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	var nonNilSessions platform.SessionLookup = struct{ platform.SessionLookup }{}
	var nonNilRequest platform.Request = struct{ platform.Request }{}
	fullPorts := func() ModelsPorts {
		return ModelsPorts{
			Settings:                func(context.Context) models.SettingsView { return models.SettingsView{} },
			ConversationMachine:     func(_ context.Context, _, m string) string { return m },
			LogicalExecutionMachine: func(_ context.Context, m, _ string) string { return m },
			LogicalRefusal:          func(context.Context, string) error { return nil },
			ExternalScope:           func(context.Context, string, string) bool { return false },
			ExternalStartScope:      func(context.Context, string, string, models.ModelPick) bool { return false },
			ModelPurposeAllowed:     func(context.Context, string) bool { return true },
			IsVisitorConversation:   func(context.Context, string, string) bool { return false },
			ModelPickChanged:        func(context.Context, string) {},
			SwitchAllConversation: func(_ context.Context, _, sid string) (string, assistantwire.ModelConversationRole, string) {
				return sid, assistantwire.ModelConversationRoleOther, "assistant"
			},
			FollowAcrossAgents:       func(context.Context) bool { return false },
			IsDirectionLead:          func(context.Context, string) bool { return false },
			DirectionLeads:           func(context.Context) []string { return nil },
			DirectionPinPick:         func(context.Context, string, string) (models.ModelPick, bool) { return models.ModelPick{}, false },
			WorkflowBudgetController: func() *workflowbudget.Controller { return controller },
			OnWorkflowBudgetResumed:  func(context.Context, assistantwire.WorkflowID) {},
		}
	}

	expectPanic("NewModels missing all ports", "missing required port", func() {
		NewModels(nil, nil, nil, nil, ModelsPorts{})
	})
	for _, tc := range []struct {
		name   string
		mutate func(*ModelsPorts)
	}{
		{"ModelPurposeAllowed", func(p *ModelsPorts) { p.ModelPurposeAllowed = nil }},
		{"IsVisitorConversation", func(p *ModelsPorts) { p.IsVisitorConversation = nil }},
		{"ModelPickChanged", func(p *ModelsPorts) { p.ModelPickChanged = nil }},
		{"SwitchAllConversation", func(p *ModelsPorts) { p.SwitchAllConversation = nil }},
		{"FollowAcrossAgents", func(p *ModelsPorts) { p.FollowAcrossAgents = nil }},
		{"IsDirectionLead", func(p *ModelsPorts) { p.IsDirectionLead = nil }},
		{"DirectionLeads", func(p *ModelsPorts) { p.DirectionLeads = nil }},
		{"DirectionPinPick", func(p *ModelsPorts) { p.DirectionPinPick = nil }},
		{"WorkflowBudgetController", func(p *ModelsPorts) { p.WorkflowBudgetController = nil }},
		{"OnWorkflowBudgetResumed", func(p *ModelsPorts) { p.OnWorkflowBudgetResumed = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewModels(nonNilBase, nonNilRoutes, nonNilSessions, nonNilRequest, p)
			})
		})
	}
	if NewModels(nonNilBase, nonNilRoutes, nonNilSessions, nonNilRequest, fullPorts()) == nil {
		t.Fatal("NewModels returned nil with all required ports")
	}
	expectPanic("nil WorkflowBudgetController return", "nil WorkflowBudgetController collaborator", func() {
		nilCtrl := modelsHost{modelsPorts: modelsPorts{
			WorkflowBudgetController: func() *workflowbudget.Controller { return nil },
		}}
		_ = nilCtrl.WorkflowBudgetController()
	})
}

type stubViewsPageRoutines struct {
	views.PageRoutines
	accessChanged func(context.Context)
}

func (s stubViewsPageRoutines) AccessChanged(ctx context.Context) { s.accessChanged(ctx) }

type stubPageRoutinePages struct{ pageroutine.Pages }

// StartingPageScope and PageRoutines().AccessChanged are explicit compile-time requirements on views.Host (no
// optional type assertions). Drive the real assembly adapter through views.Host directly and verify NewViews and
// NewPageRoutine fail fast when required ports are omitted.
func TestViewsAndPageRoutineExplicitPorts(t *testing.T) {
	ctx := t.Context()
	var scopeMachine, scopeSession string
	var accessChanged bool
	routines := stubViewsPageRoutines{accessChanged: func(context.Context) { accessChanged = true }}
	var h views.Host = viewsHost{viewsPorts: viewsPorts{
		StartingPageScope: func(_ context.Context, machine, session string) (outward, routine, starting bool) {
			scopeMachine, scopeSession = machine, session
			return true, true, true
		},
		PageRoutines: func() views.PageRoutines { return routines },
	}}

	outward, routine, starting := h.StartingPageScope(ctx, "machine-1", "session-1")
	if !outward || !routine || !starting || scopeMachine != "machine-1" || scopeSession != "session-1" {
		t.Fatalf("StartingPageScope did not delegate: %v/%v/%v, %q/%q", outward, routine, starting, scopeMachine, scopeSession)
	}
	h.PageRoutines().AccessChanged(ctx)
	if !accessChanged {
		t.Fatal("PageRoutines().AccessChanged did not delegate")
	}

	pages := stubPageRoutinePages{}
	var prHost pageroutine.Host = pageRoutineHost{pageRoutinePorts: pageRoutinePorts{
		Pages: func() pageroutine.Pages { return pages },
	}}
	if prHost.Pages() != pages {
		t.Fatal("pageRoutineHost.Pages did not delegate")
	}

	expectPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, "missing required port") {
				t.Fatalf("%s: unexpected panic: %v", name, r)
			}
		}()
		fn()
	}

	expectPanic("NewViews missing ports", func() {
		NewViews(platform.Base(nil), platform.Routes(nil), platform.SessionLookup(nil), ViewsPorts{})
	})
	expectPanic("NewPageRoutine missing ports", func() {
		NewPageRoutine(platform.Base(nil), platform.SessionLookup(nil), PageRoutinePorts{})
	})

	// Verify NewPageRoutine succeeds when all required ports are supplied (no *views.Component needed).
	fullPRPorts := PageRoutinePorts{
		CanonicalMachine:     func(m string) string { return m },
		GuestOf:              func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil },
		BackgroundSupervisor: func(context.Context, string) bool { return false },
		OutwardReader:        func(context.Context, string, string) bool { return false },
		Starts:               func() *sessionauth.PageRoutineStartBook { return &sessionauth.PageRoutineStartBook{} },
		StartingCount:        func(string) int { return 0 },
		AccessChanged:        func(context.Context) {},
		DiscoveryChanged:     func() {},
		SameMachine:          func(a, b string) bool { return a == b },
		Schedule:             func() *schedule.Component { return nil },
		SessionOrigin: func(context.Context, string, string) (string, string, string, bool, error) {
			return "", "", "", false, nil
		},
		Pages: func() pageroutine.Pages { return pages },
	}
	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilSessions platform.SessionLookup = struct{ platform.SessionLookup }{}
	if NewPageRoutine(nonNilBase, nonNilSessions, fullPRPorts) == nil {
		t.Fatal("NewPageRoutine returned nil")
	}
}

// AfterHistorySync is wired explicitly through durablehistory.WithAfterHistorySync rather than an optional host
// type assertion. Verify NewDurableHistory enforces every required port at construction time and succeeds when all
// required ports are supplied.
func TestDurableHistoryExplicitPorts(t *testing.T) {
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func() DurableHistoryPorts {
		return DurableHistoryPorts{
			ConversationAvailable: func(context.Context, string, string) error { return nil },
			Eligible:              func(context.Context, string, string) bool { return true },
			ListedSession:         func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
			ListedSessions:        func(context.Context, string) ([]proto.Session, bool) { return nil, false },
			LogicalConversation:   func(context.Context, string, string) (*db.LogicalConversation, error) { return nil, nil },
			ObserveLogical:        func(context.Context, string, string, string, string, int, int64) error { return nil },
			PhysicalAliases:       func(m string) []string { return []string{m} },
			SameMachine:           func(a, b string) bool { return a == b },
			Shadows:               func(context.Context) func(string, string) bool { return func(string, string) bool { return false } },
			AfterHistorySync:      func(context.Context, durablehistory.PageStore, string, proto.Session) {},
		}
	}

	expectPanic("NewDurableHistory missing all ports", "missing required port", func() {
		NewDurableHistory(nil, nil, DurableHistoryPorts{})
	})
	for _, tc := range []struct {
		name   string
		mutate func(*DurableHistoryPorts)
	}{
		{"ConversationAvailable", func(p *DurableHistoryPorts) { p.ConversationAvailable = nil }},
		{"Eligible", func(p *DurableHistoryPorts) { p.Eligible = nil }},
		{"ListedSession", func(p *DurableHistoryPorts) { p.ListedSession = nil }},
		{"ListedSessions", func(p *DurableHistoryPorts) { p.ListedSessions = nil }},
		{"LogicalConversation", func(p *DurableHistoryPorts) { p.LogicalConversation = nil }},
		{"ObserveLogical", func(p *DurableHistoryPorts) { p.ObserveLogical = nil }},
		{"PhysicalAliases", func(p *DurableHistoryPorts) { p.PhysicalAliases = nil }},
		{"SameMachine", func(p *DurableHistoryPorts) { p.SameMachine = nil }},
		{"Shadows", func(p *DurableHistoryPorts) { p.Shadows = nil }},
		{"AfterHistorySync", func(p *DurableHistoryPorts) { p.AfterHistorySync = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewDurableHistory(nonNilBase, nonNilRoutes, p)
			})
		})
	}
	if NewDurableHistory(nonNilBase, nonNilRoutes, fullPorts()) == nil {
		t.Fatal("NewDurableHistory returned nil with all required ports")
	}
}

// The A2A engine requires launch-budget, stop-loss and content-taint capabilities directly on a2ahop.Deps.
// Drive the real assembly adapter through the Deps interface and verify NewA2AHop fails fast if a required
// admission port is missing at construction time.
func TestA2AHopHostRequiredAdmissionPorts(t *testing.T) {
	ctx := t.Context()
	from := a2ahop.Ref{Machine: "machine-1", Session: "session-1"}
	to := a2ahop.Ref{Machine: "machine-2", Session: "session-2"}
	var budgetTask string
	var stopLossFrom, stopLossTo a2ahop.Ref
	var launcher, model string
	var propagateFrom a2ahop.Ref
	var propagateText string
	var sessionScoped bool
	var recordMachine, recordSession string
	var recordedTaint *proto.ContentTaint
	wantTaint := &proto.ContentTaint{Origin: "origin-1"}
	var deps a2ahop.Deps = a2aHopHost{a2aHopPorts: a2aHopPorts{
		AdmitA2ALaunchBudget: func(_ context.Context, got a2ahop.Ref, taskID string) error {
			if got != from {
				t.Fatalf("AdmitA2ALaunchBudget from = %+v, want %+v", got, from)
			}
			budgetTask = taskID
			return nil
		},
		AdmitA2AStopLoss: func(_ context.Context, from, to a2ahop.Ref, gotLauncher, gotModel string) error {
			stopLossFrom, stopLossTo = from, to
			launcher, model = gotLauncher, gotModel
			return nil
		},
		PropagateA2ATaint: func(_ context.Context, got a2ahop.Ref, extra *proto.ContentTaint, text string, gotScoped bool) *proto.ContentTaint {
			propagateFrom, propagateText, sessionScoped = got, text, gotScoped
			return wantTaint
		},
		RecordSessionContentTaint: func(machine, session string, ct *proto.ContentTaint) {
			recordMachine, recordSession, recordedTaint = machine, session, ct
		},
	}}
	if err := deps.AdmitA2ALaunchBudget(ctx, from, "task-1"); err != nil || budgetTask != "task-1" {
		t.Fatalf("AdmitA2ALaunchBudget task = %q err = %v, want task-1", budgetTask, err)
	}
	if err := deps.AdmitA2AStopLoss(ctx, from, to, "launcher-1", "model-1"); err != nil ||
		stopLossFrom != from || stopLossTo != to || launcher != "launcher-1" || model != "model-1" {
		t.Fatalf("AdmitA2AStopLoss did not delegate: %+v %+v %q %q err=%v", stopLossFrom, stopLossTo, launcher, model, err)
	}
	gotTaint := deps.PropagateA2ATaint(ctx, from, nil, "untrusted", true)
	if gotTaint != wantTaint || propagateFrom != from || propagateText != "untrusted" || !sessionScoped {
		t.Fatalf("PropagateA2ATaint did not delegate: taint=%p from=%+v text=%q scoped=%v",
			gotTaint, propagateFrom, propagateText, sessionScoped)
	}
	deps.RecordSessionContentTaint("machine-1", "session-1", wantTaint)
	if recordMachine != "machine-1" || recordSession != "session-1" || recordedTaint != wantTaint {
		t.Fatalf("RecordSessionContentTaint did not delegate: %q/%q %p", recordMachine, recordSession, recordedTaint)
	}

	// Construction must fail fast if a required admission port is nil.
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("NewA2AHop with missing required ports must panic at construction time")
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, "missing required port") {
			t.Fatalf("unexpected panic value: %v", r)
		}
	}()
	NewA2AHop(platform.Base(nil), platform.SessionLookup(nil), &a2ahop.WakeBook{}, &inturn.Book[a2ahop.Note]{}, A2AHopPorts{})
}

// Verify NewNotifyLog validates every required platform and collaborator port at construction time and delegates
// every notifylog.Host method cleanly without borrowing external lock or slice pointers.
func TestNotifyLogExplicitPorts(t *testing.T) {
	ctx := t.Context()
	sched := &schedule.Schedule{Loaded: true}
	var changed bool
	var followUpID, followUpSoonID assistantwire.NotificationID
	var h notifylog.Host = notifyLogHost{notifyLogPorts: notifyLogPorts{
		NotificationsChanged: func(context.Context) { changed = true },
		DeliveryFollowUp:     func(_ context.Context, id assistantwire.NotificationID) { followUpID = id },
		DeliveryFollowUpSoon: func(_ context.Context, id assistantwire.NotificationID) { followUpSoonID = id },
		SessionTodo: func(_ context.Context, machine, session string) (string, bool) {
			return "todo-1", machine == "mac" && session == "sess-1"
		},
		MainConversation: func(context.Context) string { return "conv-main" },
		LockedSchedule: func(context.Context) (*schedule.Schedule, error) {
			return sched, nil
		},
	}}

	h.NotificationsChanged(ctx)
	h.DeliveryFollowUp(ctx, "ntf_1")
	h.DeliveryFollowUpSoon(ctx, "ntf_2")
	todoID, todoOK := h.SessionTodo(ctx, "mac", "sess-1")
	gotSched, err := h.LockedSchedule(ctx)
	if !changed || followUpID != "ntf_1" || followUpSoonID != "ntf_2" || !todoOK || todoID != "todo-1" ||
		h.MainConversation(ctx) != "conv-main" || err != nil || gotSched != sched {
		t.Fatalf("notifyLogHost did not delegate cleanly: changed=%v followUp=%q/%q todo=%q/%v main=%q sched=%p err=%v",
			changed, followUpID, followUpSoonID, todoID, todoOK, h.MainConversation(ctx), gotSched, err)
	}

	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func() NotifyLogPorts {
		return NotifyLogPorts{
			NotificationsChanged: func(context.Context) {},
			DeliveryFollowUp:     func(context.Context, assistantwire.NotificationID) {},
			DeliveryFollowUpSoon: func(context.Context, assistantwire.NotificationID) {},
			SessionTodo:          func(context.Context, string, string) (string, bool) { return "", false },
			MainConversation:     func(context.Context) string { return "" },
			LockedSchedule:       func(context.Context) (*schedule.Schedule, error) { return nil, nil },
		}
	}

	expectPanic("NewNotifyLog missing Base", "missing required port Base", func() {
		NewNotifyLog(nil, nonNilRoutes, fullPorts())
	})
	expectPanic("NewNotifyLog missing Routes", "missing required port Routes", func() {
		NewNotifyLog(nonNilBase, nil, fullPorts())
	})
	for _, tc := range []struct {
		name   string
		mutate func(*NotifyLogPorts)
	}{
		{"NotificationsChanged", func(p *NotifyLogPorts) { p.NotificationsChanged = nil }},
		{"DeliveryFollowUp", func(p *NotifyLogPorts) { p.DeliveryFollowUp = nil }},
		{"DeliveryFollowUpSoon", func(p *NotifyLogPorts) { p.DeliveryFollowUpSoon = nil }},
		{"SessionTodo", func(p *NotifyLogPorts) { p.SessionTodo = nil }},
		{"MainConversation", func(p *NotifyLogPorts) { p.MainConversation = nil }},
		{"LockedSchedule", func(p *NotifyLogPorts) { p.LockedSchedule = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewNotifyLog(nonNilBase, nonNilRoutes, p)
			})
		})
	}
	if NewNotifyLog(nonNilBase, nonNilRoutes, fullPorts()) == nil {
		t.Fatal("NewNotifyLog returned nil with all required ports")
	}
}

type stubClaimHost struct{ healthtell.ClaimHost }

// Verify NewHealthTell wires HealthDisabled explicitly through healthtell.WithHealthDisabled and fails fast when any
// required platform, claim, or delivery port is omitted at construction time.
func TestHealthTellExplicitPorts(t *testing.T) {
	ctx := t.Context()
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	var nonNilClaim healthtell.ClaimHost = stubClaimHost{}
	fullPorts := func(disabled bool) HealthTellPorts {
		return HealthTellPorts{
			AnswerOnly:        func(*http.Request) bool { return false },
			ClaudeHealthStart: func(context.Context, string) bool { return false },
			HealthDisabled:    func() bool { return disabled },
			MachineID:         func(context.Context) string { return "mac" },
			NoteReportTurn:    func(string) {},
			SendText:          func(context.Context, assistantwire.SessionRef, string, string) error { return nil },
			SendUnknown:       func(error) bool { return false },
			StartUserSignedIn: func(context.Context, assistantwire.StartParams) (proto.Session, error) { return proto.Session{}, nil },
			TrainingChatOpen:  func(context.Context, string, string, bool) bool { return false },
			UserSpoke:         func(context.Context, assistantwire.SessionRef) {},
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewHealthTell(nil, nonNilRoutes, nonNilClaim, fullPorts(false))
	})
	expectPanic("missing Routes", "missing required port Routes", func() {
		NewHealthTell(nonNilBase, nil, nonNilClaim, fullPorts(false))
	})
	expectPanic("missing ClaimHost", "missing required port ClaimHost", func() {
		NewHealthTell(nonNilBase, nonNilRoutes, nil, fullPorts(false))
	})
	for _, tc := range []struct {
		name   string
		mutate func(*HealthTellPorts)
	}{
		{"AnswerOnly", func(p *HealthTellPorts) { p.AnswerOnly = nil }},
		{"ClaudeHealthStart", func(p *HealthTellPorts) { p.ClaudeHealthStart = nil }},
		{"HealthDisabled", func(p *HealthTellPorts) { p.HealthDisabled = nil }},
		{"MachineID", func(p *HealthTellPorts) { p.MachineID = nil }},
		{"NoteReportTurn", func(p *HealthTellPorts) { p.NoteReportTurn = nil }},
		{"SendText", func(p *HealthTellPorts) { p.SendText = nil }},
		{"SendUnknown", func(p *HealthTellPorts) { p.SendUnknown = nil }},
		{"StartUserSignedIn", func(p *HealthTellPorts) { p.StartUserSignedIn = nil }},
		{"TrainingChatOpen", func(p *HealthTellPorts) { p.TrainingChatOpen = nil }},
		{"UserSpoke", func(p *HealthTellPorts) { p.UserSpoke = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts(false)
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewHealthTell(nonNilBase, nonNilRoutes, nonNilClaim, p)
			})
		})
	}

	c := NewHealthTell(nonNilBase, nonNilRoutes, nonNilClaim, fullPorts(true))
	if c == nil {
		t.Fatal("NewHealthTell returned nil with all required ports")
	}
	if _, err := c.DeliverClaimed(ctx, "tell-1", "hello", "key-1"); err != healthtell.ErrHealthDisabled {
		t.Fatalf("DeliverClaimed with disabled gate = %v, want ErrHealthDisabled", err)
	}
}

type stubClaimedWorkoutExt struct {
	receiptFound bool
	commitDup    bool
}

func (s stubClaimedWorkoutExt) ClaimedWorkoutReceipt(context.Context, string) (bool, error) {
	return s.receiptFound, nil
}
func (s stubClaimedWorkoutExt) CommitClaimedWorkout(context.Context, []byte, string) (bool, error) {
	return s.commitDup, nil
}

// Verify NewWorkouts wires workouts.AuthorityPort explicitly and fails fast when any required platform, schedule, or
// Health authority port is omitted at construction time.
func TestWorkoutsExplicitPorts(t *testing.T) {
	ctx := t.Context()
	ext := stubClaimedWorkoutExt{receiptFound: true, commitDup: true}
	var authority workouts.AuthorityPort = workoutsHost{workoutsPorts: workoutsPorts{
		HealthClaimed:         func(context.Context) bool { return true },
		HealthWorkoutsBlocked: func(context.Context) bool { return true },
		HealthExtensions:      ext,
	}}
	if !authority.HealthClaimed(ctx) || !authority.HealthWorkoutsBlocked(ctx) {
		t.Fatal("workoutsHost did not delegate authority booleans")
	}
	if found, err := authority.ClaimedWorkoutReceipt(ctx, "w-1"); err != nil || !found {
		t.Fatalf("ClaimedWorkoutReceipt = (%v, %v), want (true, nil)", found, err)
	}
	if dup, err := authority.CommitClaimedWorkout(ctx, []byte(`{}`), "workout-w-1"); err != nil || !dup {
		t.Fatalf("CommitClaimedWorkout = (%v, %v), want (true, nil)", dup, err)
	}

	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func(blocked bool) WorkoutsPorts {
		return WorkoutsPorts{
			HealthWorkoutReceived: func(context.Context, assistantwire.StrengthWorkout) error { return nil },
			HealthWorkoutReport: func(context.Context, string, string) (assistantwire.StrengthReportPrompt, bool, error) {
				return assistantwire.StrengthReportPrompt{}, false, nil
			},
			HealthClaimed:         func(context.Context) bool { return true },
			HealthWorkoutsBlocked: func(context.Context) bool { return blocked },
			HealthExtensions:      ext,
			LockedSchedule:        func(context.Context) (*schedule.Schedule, error) { return nil, nil },
			SaveLocked:            func(*schedule.Schedule, []schedule.Task) error { return nil },
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewWorkouts(nil, nonNilRoutes, fullPorts(false))
	})
	expectPanic("missing Routes", "missing required port Routes", func() {
		NewWorkouts(nonNilBase, nil, fullPorts(false))
	})
	for _, tc := range []struct {
		name   string
		mutate func(*WorkoutsPorts)
	}{
		{"HealthWorkoutReceived", func(p *WorkoutsPorts) { p.HealthWorkoutReceived = nil }},
		{"HealthWorkoutReport", func(p *WorkoutsPorts) { p.HealthWorkoutReport = nil }},
		{"HealthClaimed", func(p *WorkoutsPorts) { p.HealthClaimed = nil }},
		{"HealthWorkoutsBlocked", func(p *WorkoutsPorts) { p.HealthWorkoutsBlocked = nil }},
		{"HealthExtensions", func(p *WorkoutsPorts) { p.HealthExtensions = nil }},
		{"LockedSchedule", func(p *WorkoutsPorts) { p.LockedSchedule = nil }},
		{"SaveLocked", func(p *WorkoutsPorts) { p.SaveLocked = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts(false)
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewWorkouts(nonNilBase, nonNilRoutes, p)
			})
		})
	}

	c := NewWorkouts(nonNilBase, nonNilRoutes, fullPorts(true))
	if c == nil {
		t.Fatal("NewWorkouts returned nil with all required ports")
	}
	if _, created, err := c.EnsureClaimedTask(ctx, "workout-w1", "w1", "Run", "Running", "{}"); err == nil || created {
		t.Fatalf("EnsureClaimedTask with blocked gate = created=%v err=%v, want blocked error", created, err)
	}
}

// Verify NewSearchIndex validates all required platform and collaborator ports fail-fast at construction time and
// accepts an explicit optional PressureCheck hook without implicit host type assertions.
func TestSearchIndexExplicitPorts(t *testing.T) {
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	var mu sync.Mutex
	fullPorts := func() SearchIndexPorts {
		return SearchIndexPorts{
			ConversationAvailable: func(context.Context, string, string) error { return nil },
			ConversationDeleted:   func(context.Context, string, string) (bool, error) { return false, nil },
			Conversations:         func(context.Context) ([]proto.Session, string) { return nil, "" },
			DeletionFence:         func() sync.Locker { return &mu },
			DeletionLedger:        func(context.Context) func(string, string) bool { return nil },
			LogicalIndexCached:    func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) { return nil, nil },
			MachineID:             func(context.Context) string { return "mac" },
			OwnerLines:            func(context.Context, proto.Session, []db.SearchItemRow, []proto.Item) {},
			PhysicalAliases:       func(m string) []string { return []string{m} },
			StoreDurable:          func() bool { return false },
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewSearchIndex(nil, nonNilRoutes, fullPorts())
	})
	expectPanic("missing Routes", "missing required port Routes", func() {
		NewSearchIndex(nonNilBase, nil, fullPorts())
	})
	for _, tc := range []struct {
		name   string
		mutate func(*SearchIndexPorts)
	}{
		{"ConversationAvailable", func(p *SearchIndexPorts) { p.ConversationAvailable = nil }},
		{"ConversationDeleted", func(p *SearchIndexPorts) { p.ConversationDeleted = nil }},
		{"Conversations", func(p *SearchIndexPorts) { p.Conversations = nil }},
		{"DeletionFence", func(p *SearchIndexPorts) { p.DeletionFence = nil }},
		{"DeletionLedger", func(p *SearchIndexPorts) { p.DeletionLedger = nil }},
		{"LogicalIndexCached", func(p *SearchIndexPorts) { p.LogicalIndexCached = nil }},
		{"MachineID", func(p *SearchIndexPorts) { p.MachineID = nil }},
		{"OwnerLines", func(p *SearchIndexPorts) { p.OwnerLines = nil }},
		{"PhysicalAliases", func(p *SearchIndexPorts) { p.PhysicalAliases = nil }},
		{"StoreDurable", func(p *SearchIndexPorts) { p.StoreDurable = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewSearchIndex(nonNilBase, nonNilRoutes, p)
			})
		})
	}

	p := fullPorts()
	p.PressureCheck = func(context.Context) bool { return true }
	if NewSearchIndex(nonNilBase, nonNilRoutes, p, searchindex.WithPressureCheck(func(context.Context) bool { return false })) == nil {
		t.Fatal("NewSearchIndex returned nil with all required ports")
	}
}

// Verify NewMemoryDream validates all required platform and collaborator ports fail-fast at construction time.
func TestMemoryDreamExplicitPorts(t *testing.T) {
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func() MemoryDreamPorts {
		return MemoryDreamPorts{
			Binding:                 func(context.Context) memorydream.Binding { return memorydream.Binding{} },
			ConversationAvailable:   func(context.Context, string, string) error { return nil },
			ConversationIDAvailable: func(context.Context, string) error { return nil },
			ConversationRowSpace:    func(context.Context, proto.Session) (string, bool) { return "", true },
			HasBotInboxItem:         func(context.Context, ownerstyle.Target, []*kb.Chat, map[string]bool) bool { return false },
			HistorySession:          func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
			HoldDeletes:             func() func() { return func() {} },
			InboxConfigFresh:        func(context.Context) (assistantwire.InboxConfig, error) { return assistantwire.InboxConfig{}, nil },
			IsAssistantRow:          func(proto.Session) bool { return false },
			JustMeNow:               func(string, string) bool { return false },
			KBWriteAllowed:          func(context.Context, string, string) bool { return false },
			Knowledge:               func() *knowledge.Component { return nil },
			LogicalIndex:            func() (map[[2]string]*db.LogicalConversation, error) { return nil, nil },
			Models:                  func() *models.Component { return nil },
			OriginBlocked: func(context.Context, string, string, *assistantwire.InboxVisibilityConfig, []assistantwire.Device) bool {
				return true
			},
			OwnerStyle: func() *ownerstyle.Component { return nil },
			PhysicalLogicalIndex: func(map[[2]string]*db.LogicalConversation, string, string) (*db.LogicalConversation, error) {
				return nil, nil
			},
			QueryInboxConfig:  func(context.Context) (assistantwire.InboxConfig, error) { return assistantwire.InboxConfig{}, nil },
			ReadNotedSpaces:   func(context.Context, []string) (map[string]string, error) { return nil, nil },
			ShadowedAssistant: func(context.Context, string, string) bool { return false },
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewMemoryDream(nil, nonNilRoutes, fullPorts())
	})
	expectPanic("missing Routes", "missing required port Routes", func() {
		NewMemoryDream(nonNilBase, nil, fullPorts())
	})
	for _, tc := range []struct {
		name   string
		mutate func(*MemoryDreamPorts)
	}{
		{"Binding", func(p *MemoryDreamPorts) { p.Binding = nil }},
		{"ConversationAvailable", func(p *MemoryDreamPorts) { p.ConversationAvailable = nil }},
		{"ConversationIDAvailable", func(p *MemoryDreamPorts) { p.ConversationIDAvailable = nil }},
		{"ConversationRowSpace", func(p *MemoryDreamPorts) { p.ConversationRowSpace = nil }},
		{"HasBotInboxItem", func(p *MemoryDreamPorts) { p.HasBotInboxItem = nil }},
		{"HistorySession", func(p *MemoryDreamPorts) { p.HistorySession = nil }},
		{"HoldDeletes", func(p *MemoryDreamPorts) { p.HoldDeletes = nil }},
		{"InboxConfigFresh", func(p *MemoryDreamPorts) { p.InboxConfigFresh = nil }},
		{"IsAssistantRow", func(p *MemoryDreamPorts) { p.IsAssistantRow = nil }},
		{"JustMeNow", func(p *MemoryDreamPorts) { p.JustMeNow = nil }},
		{"KBWriteAllowed", func(p *MemoryDreamPorts) { p.KBWriteAllowed = nil }},
		{"Knowledge", func(p *MemoryDreamPorts) { p.Knowledge = nil }},
		{"LogicalIndex", func(p *MemoryDreamPorts) { p.LogicalIndex = nil }},
		{"Models", func(p *MemoryDreamPorts) { p.Models = nil }},
		{"OriginBlocked", func(p *MemoryDreamPorts) { p.OriginBlocked = nil }},
		{"OwnerStyle", func(p *MemoryDreamPorts) { p.OwnerStyle = nil }},
		{"PhysicalLogicalIndex", func(p *MemoryDreamPorts) { p.PhysicalLogicalIndex = nil }},
		{"QueryInboxConfig", func(p *MemoryDreamPorts) { p.QueryInboxConfig = nil }},
		{"ReadNotedSpaces", func(p *MemoryDreamPorts) { p.ReadNotedSpaces = nil }},
		{"ShadowedAssistant", func(p *MemoryDreamPorts) { p.ShadowedAssistant = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewMemoryDream(nonNilBase, nonNilRoutes, p)
			})
		})
	}
	if NewMemoryDream(nonNilBase, nonNilRoutes, fullPorts()) == nil {
		t.Fatal("NewMemoryDream returned nil with all required ports")
	}
}
