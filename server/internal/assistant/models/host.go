// Package models is the assistant's model configuration and execution (docs/assistant/model-config.md,
// docs/integrations/launchers.md): the providers and launchers each computer runs, the model profiles and purposes, the
// launcher health and fit that pick a candidate, the execution channels and declarations, key rotation and the launch
// catalog. It moved out of the root package as one component (#23574): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package models

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/pace"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// PlacementRecorder records machine placement diagnostics on a context carrying a placement decision.
type PlacementRecorder interface {
	PlacementCandidate(machine string, rank *int)
	PlacementHit(machine, key string, args i18n.Args)
	PlacementReason(key string)
}

type placementRecorderKey struct{}

// WithPlacementRecorder binds r to ctx so model placement helpers record candidate, filter-hit, and selection-reason
// diagnostics directly without routing through Host methods.
func WithPlacementRecorder(ctx context.Context, r PlacementRecorder) context.Context {
	return context.WithValue(ctx, placementRecorderKey{}, r)
}

// Host is what the models take from the rest of the assistant: the platform's base, and what they ask of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). kernel/assembly/models.go implements it with the root's narrow ports.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request

	AdmissionLauncherGroups(ctx context.Context) ([]LauncherGroup, bool)
	ConversationMachine(ctx context.Context, sid string, machine string) string
	RootMachine(sid, machine string) string
	ExternalScope(ctx context.Context, machine string, sid string, pick ModelPick) (allowed, starting bool)
	LogicalExecutionMachine(ctx context.Context, machine string, session string) string
	MachinePending(ctx context.Context, machine string) bool
	NewLinkedTodo(ctx context.Context, title string, notes string, machine string, sid string, cwd string, agent string) (string, error)
	NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int)
	Settings(ctx context.Context) SettingsView
	SpaceDispatchDefaults(ctx context.Context, space string) assistantwire.LaunchDefaultsInput
	StartResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error)
}

// LogicalHistoryCollaborator is the narrow logical-conversation surface models reads directly from
// *logicalhistory.Component without routing through Host.
type LogicalHistoryCollaborator interface {
	SameConversationMachine(session, a, b string) bool
	LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error
	LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error)
	LogicalLiveTarget(machine string) (target, canonical string, ok bool)
	LogicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	LogicalUpdatePick(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error)
}

// ScheduleCollaborator is the narrow schedule surface models reads directly from *schedule.Component
// without routing through Host.
type ScheduleCollaborator interface {
	TaskModelOn(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error)
	TaskTierCandidates(ctx context.Context, tier string, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error)
	TaskViews(ctx context.Context) []assistantwire.TaskView
}

// DeviceLayer is what the models read of the assistant's device layer (the root's Devices): the computers'
// identities, the account pool's capacity and usage, and their node calls.
type DeviceLayer interface {
	Has(id string) bool
	CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error)
	Summary(id string) (devices.Summary, bool)
	Canonical(id string) string
	ConnectedAt(id string) time.Time
	CapacitySnapshot(ctx context.Context) proto.CapacitySnapshot
	UsageAccounts(ctx context.Context) []proto.UsageAccount
	UsageGatewayAccounts() proto.GatewayAccounts
	UsageGatewaySourceForURL(baseURL string) (string, bool)
}

// DirectionPort supplies direction-lead membership, lead enumeration, and compatibility-checked direction-pin picks.
type DirectionPort interface {
	IsDirectionLead(ctx context.Context, sid string) bool
	DirectionLeads(ctx context.Context) []string
	DirectionPinPick(ctx context.Context, machine, sid string) (ModelPick, bool)
}

// ConversationPolicyPort supplies assistant-owned policy gates, conversation switch metadata, and pick-change
// notifications applied during purpose execution, model picking, and Switch all models.
type ConversationPolicyPort interface {
	ModelPurposeAllowed(ctx context.Context, purpose string) bool
	IsVisitorConversation(ctx context.Context, machine, sid string) bool
	ModelPickChanged(ctx context.Context, sid string)
	SwitchAllConversation(ctx context.Context, machine, sid string) (title string, role assistantwire.ModelConversationRole, purpose string)
	FollowAcrossAgents(ctx context.Context) bool
	// ReportedModelsChanged republishes fleet sessions after a launcher's configured reported_model mapping changes.
	ReportedModelsChanged(ctx context.Context, launcher string)
}

// WorkflowBudgetPort supplies the assistant's workflow-budget controller and resume wake callback wired alongside
// spending-cap routes.
type WorkflowBudgetPort interface {
	WorkflowBudgetController() *workflowbudget.Controller
	OnWorkflowBudgetResumed(ctx context.Context, workflowID assistantwire.WorkflowID)
}

// Option configures a Component at construction.
type Option func(*Component)

// WithDirections wires the direction-lead and direction-pin collaborator port.
func WithDirections(p DirectionPort) Option { return func(c *Component) { c.directions = p } }

// WithConversationPolicy wires the assistant conversation/purpose policy and switch-all collaborator port.
func WithConversationPolicy(p ConversationPolicyPort) Option {
	return func(c *Component) { c.policy = p }
}

// WithWorkflowBudget wires the assistant workflow-budget collaborator port.
func WithWorkflowBudget(p WorkflowBudgetPort) Option {
	return func(c *Component) { c.workflowBudget = p }
}

// WithRuntimeConfig wires construction-time runtime configuration and direct collaborator readers
// (manager id, standalone mode, atomic store accessor pointer, timeouts, secret references, Orca chat default,
// and profile launcher reads) so they leave the Host interface.
func WithRuntimeConfig(
	assistantID func() string,
	standalone func() bool,
	storeFn *atomic.Pointer[func() platform.Store],
	timeouts func() (history, taskStart, agentStartList time.Duration),
	secretRefs func() LauncherSecrets,
	orcaChatStarts func(context.Context, string) bool,
	savedLauncher func(context.Context) (string, bool),
	defaultLauncher func(context.Context) string,
) Option {
	return func(c *Component) {
		c.assistantIDFn, c.standaloneFn, c.storeFn, c.timeoutsFn = assistantID, standalone, storeFn, timeouts
		c.secretRefsFn, c.orcaChatStartsFn, c.savedLauncherFn, c.defaultLauncherFn = secretRefs, orcaChatStarts, savedLauncher, defaultLauncher
	}
}

// WithLogicalHistory wires the lazy logical-conversation collaborator (*logicalhistory.Component)
// and its physical device-layer reader so they leave the Host interface.
func WithLogicalHistory(logical func() LogicalHistoryCollaborator, physicalDevices func() DeviceLayer) Option {
	return func(c *Component) {
		c.logicalHistoryFn = logical
		c.physicalDevicesFn = physicalDevices
	}
}

// WithSchedule wires the lazy schedule collaborator (*schedule.Component) so its task model and view
// queries leave the Host interface.
func WithSchedule(sched func() ScheduleCollaborator) Option {
	return func(c *Component) { c.scheduleFn = sched }
}

// WithDevices wires the lazy device-layer reader (Service.devs) so DeviceLayer leaves the Host interface.
func WithDevices(devs func() DeviceLayer) Option {
	return func(c *Component) { c.devicesFn = devs }
}

// WithDesktopNamer wires the one-way desktop-start naming callback (*agentnaming.Component.NameDesktopStart).
func WithDesktopNamer(fn func(machine string, started assistantwire.StartedSession)) Option {
	return func(c *Component) { c.nameDesktopStartFn = fn }
}

// WithProfileChanged wires the one-way profile/model-edit reload notification callback.
func WithProfileChanged(fn func(context.Context)) Option {
	return func(c *Component) { c.profileChangedFn = fn }
}

// WithStartEventWrite wires the one-way asynchronous event-write starter callback.
func WithStartEventWrite(fn func(write func())) Option {
	return func(c *Component) { c.startEventWriteFn = fn }
}

// Component is the assistant's model configuration and execution, with the state that was the Service's.
type Component struct {
	host               Host
	directions         DirectionPort
	policy             ConversationPolicyPort
	workflowBudget     WorkflowBudgetPort
	logicalHistoryFn   func() LogicalHistoryCollaborator
	physicalDevicesFn  func() DeviceLayer
	scheduleFn         func() ScheduleCollaborator
	devicesFn          func() DeviceLayer
	nameDesktopStartFn func(machine string, started assistantwire.StartedSession)
	profileChangedFn   func(context.Context)
	startEventWriteFn  func(write func())
	assistantIDFn      func() string
	standaloneFn       func() bool
	storeFn            *atomic.Pointer[func() platform.Store]
	timeoutsFn         func() (history, taskStart, agentStartList time.Duration)
	secretRefsFn       func() LauncherSecrets
	orcaChatStartsFn   func(context.Context, string) bool
	savedLauncherFn    func(context.Context) (string, bool)
	defaultLauncherFn  func(context.Context) string
	discoveredAllowAll bool
	execChannels       execChannelBook
	health             healthBook
	nativeAuth         nativeAuthBook
	lastGood           lastGoodBook
	modelPicks         ModelPickBook
	compactWindows     compactWindowBook // per-conversation, per-model main_compact_window overrides (compact_window.go)
	follow             followBook        // conversations Switch all models made follow the defaults (models_switch_follow_book.go)
	pickPinsBook       pickPinBook       // conversations whose own model is pinned (model_pick_pins.go)
	dirPins            dirPinCache       // the direction pins as the snapshot reads them (model_pick_pins.go)
	models             modelsState
	gatewayModels      gatewayModelRefreshes
	purposeHealth      PurposeHealthBook
	terminalCooldown   terminalCooldownBook
	canary             modelCanaryBook
	ratePace           pace.Coordinator
	terminalCfgMu      sync.Mutex
	terminalCfgAt      time.Time
	terminalCfg        terminalCooldownConfig
	poolPort           PurposePoolPort
	refPrices          referencePrices
	tierRank           tierRanker
	quotaRouting       quotaRoutingState // the quota routing setting as last read and the quality holds (quota_routing.go)
	agyRunCooling      agyRunCooldowns   // Antigravity accounts a model.run found out of quota (agy_run_rotation.go)
	// cursorPushMu sends one Cursor CLI history switch to the computers at a time (discovered_cursor_history.go).
	cursorPushMu     sync.Mutex
	spendCapWindowMu sync.Mutex
	spendCapRaw      any
	spendCapWindow   spendcap.WindowStore
}

// New is the models component on h, its books empty as the Service's were.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
