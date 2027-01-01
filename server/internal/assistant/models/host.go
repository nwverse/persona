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
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/pace"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// Host is what the models take from the rest of the assistant: the platform's base, and what they ask of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). kernel/assembly/models.go implements it with the root's narrow ports.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request

	// AdmissionLauncherGroups is Service.admissionLauncherGroups.
	AdmissionLauncherGroups(ctx context.Context) ([]LauncherGroup, bool)
	// AssistantDefaultLauncher is Service.assistantDefaultLauncher.
	AssistantDefaultLauncher(ctx context.Context) string
	// AssistantID is Service.id.
	AssistantID() string
	// ConversationMachine is Service.conversationMachine.
	ConversationMachine(ctx context.Context, sid string, machine string) string
	// RootMachine is Service.rootMachine.
	RootMachine(sid, machine string) string
	// SameConversationMachine is Service.sameConversationMachine.
	SameConversationMachine(sid, a, b string) bool
	// DeviceLayer is Service.devs.
	DeviceLayer() DeviceLayer
	// ExternalScope is Service.externalScope.
	ExternalScope(ctx context.Context, machine string, sid string) bool
	// ExternalStartScope is Service.externalStartScope.
	ExternalStartScope(ctx context.Context, machine string, sid string, pick ModelPick) bool
	// GatewayPool is Service.gatewayPool.
	GatewayPool(ctx context.Context, launcher string) (GatewayQuotaPool, bool)
	// LogicalAdapterPick is Service.logicalAdapterPick.
	LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error
	// LogicalExecutionMachine is Service.logicalExecutionMachine.
	LogicalExecutionMachine(ctx context.Context, machine string, session string) string
	// LogicalIndex is Service.logicalIndex.
	LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error)
	// LogicalLiveTarget is Service.logicalLiveTarget.
	LogicalLiveTarget(machine string) (string, string, bool)
	// LogicalPickConversation is Service.logicalPickConversation.
	LogicalPickConversation(ctx context.Context, machine string, session string) (*db.LogicalConversation, error)
	// LogicalUpdatePick is Service.logicalUpdatePick.
	LogicalUpdatePick(ctx context.Context, session string, change func(ModelPick, bool) (*ModelPick, bool)) (bool, error)
	// MachinePending is Service.machinePending.
	MachinePending(ctx context.Context, machine string) bool
	// NameDesktopStart is the naming component's (agentnaming.Component.NameDesktopStart).
	NameDesktopStart(machine string, started assistantwire.StartedSession)
	// NewLinkedTodo is Service.newLinkedTodo.
	NewLinkedTodo(ctx context.Context, title string, notes string, machine string, sid string, cwd string, agent string) (string, error)
	// NodeSessionsWhere is Service.nodeSessionsWhere.
	NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int)
	// OrcaChatStarts is Service.orcaChats' (the devices'): machine starts a person's New Agents as Orca chats
	// (orca_chat_default.go); false when the Service has none.
	OrcaChatStarts(ctx context.Context, machine string) bool
	// PhysicalDeviceLayer is Service.physicalDevices.
	PhysicalDeviceLayer() DeviceLayer
	// PlacementCandidate is Service.placementCandidate.
	PlacementCandidate(ctx context.Context, machine string, rank *int)
	// PlacementHit is Service.placementHit.
	PlacementHit(ctx context.Context, machine string, key string, args i18n.Args)
	// PlacementReason is Service.placementReason.
	PlacementReason(ctx context.Context, key string)
	// ProfileChanged is Service.ProfileChanged.
	ProfileChanged(p0 context.Context)
	// SavedLauncher is Service.savedLauncher.
	SavedLauncher(ctx context.Context) (string, bool)
	// SecretRefs is Service.refs.
	SecretRefs() LauncherSecrets
	// Settings is Service.modelSettings.
	Settings(ctx context.Context) SettingsView
	// SpaceDispatchDefaults is Service.spaceDispatchDefaults.
	SpaceDispatchDefaults(ctx context.Context, space string) assistantwire.LaunchDefaultsInput
	// Standalone is Service.standalone.
	Standalone() bool
	// StartResolvedFrom is Service.startResolvedFrom.
	StartResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error)
	// StartEventWrite is Service.startEventWrite.
	StartEventWrite(write func())
	// StoreInstalled is Service.storeInstalled.
	StoreInstalled() bool
	// TaskModelOn projects an inherited conversation binding onto the task's execution machine.
	TaskModelOn(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error)
	// TaskTierCandidates is Service.taskTierCandidates.
	TaskTierCandidates(ctx context.Context, tier string, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error)
	// TaskViews is Service.taskViews.
	TaskViews(ctx context.Context) []assistantwire.TaskView

	// Timeouts shortened by tests on the root package.

	// HistoryTimeout is the root's historyTimeout now (tests shorten it).
	HistoryTimeout() time.Duration
	// TaskStartTimeout is the root's taskStartTimeout now (tests shorten it).
	TaskStartTimeout() time.Duration
	// AgentStartListTimeout is the root's agentStartListTimeout now (tests shorten it).
	AgentStartListTimeout() time.Duration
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

// DirectionIdentity maps a wire direction id (a leading conversation or the fixed id) to the stable storage key and
// back to the conversation that leads it. The root supplies the seat-backed mapping; unit fakes that lack it keep the
// pre-handoff identity mapping.
type DirectionIdentity interface {
	DirectionKey(ctx context.Context, id string) (string, error)
	DirectionLead(ctx context.Context, key string) (string, bool)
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

// Component is the assistant's model configuration and execution, with the state that was the Service's.
type Component struct {
	host               Host
	directions         DirectionPort
	policy             ConversationPolicyPort
	workflowBudget     WorkflowBudgetPort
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
	cursorPushMu sync.Mutex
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
