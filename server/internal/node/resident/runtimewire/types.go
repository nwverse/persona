package runtimewire

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// HelloPackage identifies the self-updatable runtime package advertised in runtime.hello.
type HelloPackage struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

// CodexClaim is one entry of runtime.hello's codex_claims: a Codex home, an
// app-server endpoint, or both.
type CodexClaim struct {
	Home     string `json:"home,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
}

// Launcher is one of a runtime's entries for the new-session form (runtime.hello's launchers
// and runtime.launchers updates).
type Launcher struct {
	Name            string                  `json:"name"`
	Model           string                  `json:"model,omitempty"`
	Agent           string                  `json:"agent,omitempty"`
	Models          []proto.AgentModel      `json:"models,omitempty"`
	PromptOptional  bool                    `json:"prompt_optional,omitempty"`
	AutoAccept      bool                    `json:"auto_accept,omitempty"`
	DisplayName     string                  `json:"display_name,omitempty"`
	PermissionModes proto.PermissionModeSet `json:"permission_modes,omitempty"`
	AssistantFor    string                  `json:"assistant_for,omitempty"`
}

// Clone returns an isolated copy of l whose mutable slices cannot alias l.
func (l Launcher) Clone() Launcher {
	if l.Models != nil {
		models := make([]proto.AgentModel, len(l.Models))
		for i, m := range l.Models {
			m.Efforts = slices.Clone(m.Efforts)
			m.ServiceTiers = slices.Clone(m.ServiceTiers)
			m.Aliases = slices.Clone(m.Aliases)
			m.EffortOptions = slices.Clone(m.EffortOptions)
			m.EffortModels = maps.Clone(m.EffortModels)
			if m.Price != nil {
				price := *m.Price
				if price.CacheRead != nil {
					price.CacheRead = new(*price.CacheRead)
				}
				if price.CacheWrite != nil {
					price.CacheWrite = new(*price.CacheWrite)
				}
				if price.CacheWrite1h != nil {
					price.CacheWrite1h = new(*price.CacheWrite1h)
				}
				m.Price = &price
			}
			if m.Orchestrator != nil {
				m.Orchestrator = new(*m.Orchestrator)
			}
			models[i] = m
		}
		l.Models = models
	}
	return l
}

// HelloCaps are the boolean capabilities advertised in runtime.hello.
type HelloCaps struct {
	CheckIdle                bool `json:"check_idle"`
	Start                    bool `json:"start"`
	Send                     bool `json:"send"`
	Steer                    bool `json:"steer"`
	Interrupt                bool `json:"interrupt"`
	Rename                   bool `json:"rename"`
	Close                    bool `json:"close"`
	ReversibleClose          bool `json:"reversible_close,omitempty"`
	Rewind                   bool `json:"rewind"`
	Fork                     bool `json:"fork"`
	Input                    bool `json:"input"`
	QueueEdit                bool `json:"queue_edit"`
	QueueSendNow             bool `json:"queue_send_now"`
	Assistant                bool `json:"assistant"`
	RemoteAgent              bool `json:"remote_agent"`
	StandingMemory           bool `json:"standing_memory,omitempty"`
	TaskInstructions         bool `json:"task_instructions,omitempty"`
	SupervisionPolicy        bool `json:"supervision_policy"`
	SupervisionPolicyRotates bool `json:"supervision_policy_rotates,omitempty"`
	OpeningRecord            bool `json:"opening_record,omitempty"`
	InboxPolicy              bool `json:"inbox_policy,omitempty"`
	GuestIsolation           bool `json:"guest_isolation,omitempty"`
	RouterIsolation          bool `json:"router_isolation,omitempty"`
	AssistantEnvironment     bool `json:"assistant_environment"`
	AssistantWriteBoundary   bool `json:"assistant_write_boundary,omitempty"`
	AssistantWriteProfiles   bool `json:"assistant_write_profiles,omitempty"`
	EnforceReadonly          bool `json:"enforce_readonly,omitempty"`
	ChannelScope             bool `json:"channel_scope,omitempty"`
	Execution                bool `json:"execution"`
	Modes                    bool `json:"modes"`
	Model                    bool `json:"model"`
	Models                   bool `json:"models"`
	Check                    bool `json:"check"`
	Resume                   bool `json:"resume"`
	KeepAlways               bool `json:"keep_always"`
	Seen                     bool `json:"seen"`
	Archive                  bool `json:"archive"`
	Readonly                 bool `json:"readonly"`
	BackendWorkspaceRoot     bool `json:"backend_workspace_root"`
	SameKind                 bool `json:"same_kind"`
	Workspaces               bool `json:"workspaces"`
	History                  bool `json:"history"`
	BinaryUpdate             bool `json:"binary_update,omitempty"`
	VerifySession            bool `json:"verify_session,omitempty"`
	ProbeOwner               bool `json:"probe_owner,omitempty"`
	ResolveCall              bool `json:"resolve_call,omitempty"`
	DriverSPI                bool `json:"driver_spi,omitempty"`
}

// Hello is the wire payload a runtime sends in runtime.hello.
type Hello struct {
	Runtime          string                      `json:"runtime"`
	Name             string                      `json:"name,omitempty"`
	Agent            string                      `json:"agent,omitempty"`
	Version          string                      `json:"version,omitempty"`
	Instance         string                      `json:"instance,omitempty"`
	CompanionSource  string                      `json:"companion_source,omitempty"`
	CompanionHash    string                      `json:"companion_hash,omitempty"`
	CompanionVersion string                      `json:"companion_version,omitempty"`
	DataDir          string                      `json:"data_dir,omitempty"`
	Launcher         string                      `json:"launcher,omitempty"`
	LauncherModel    string                      `json:"launcher_model,omitempty"`
	Launchers        []Launcher                  `json:"launchers,omitempty"`
	HostPIDs         []int                       `json:"host_pids,omitempty"`
	Package          *HelloPackage               `json:"package,omitempty"`
	Caps             HelloCaps                   `json:"caps"`
	CodexClaims      []CodexClaim                `json:"codex_claims,omitempty"`
	Driver           *proto.DriverDescriptorWire `json:"driver,omitempty"`
}

// Clone returns a deep copy of h so mutating slices or pointers on the result
// cannot affect the original Hello.
func (h Hello) Clone() Hello {
	if h.Launchers != nil {
		out := make([]Launcher, len(h.Launchers))
		for i, l := range h.Launchers {
			out[i] = l.Clone()
		}
		h.Launchers = out
	}
	if h.HostPIDs != nil {
		h.HostPIDs = slices.Clone(h.HostPIDs)
	}
	if h.Package != nil {
		pkg := *h.Package
		h.Package = &pkg
	}
	if h.CodexClaims != nil {
		h.CodexClaims = slices.Clone(h.CodexClaims)
	}
	if h.Driver != nil {
		if raw, err := json.Marshal(h.Driver); err == nil {
			var cp proto.DriverDescriptorWire
			if json.Unmarshal(raw, &cp) == nil {
				h.Driver = &cp
			}
		}
	}
	return h
}

// HostNotices is the sequenced hub/keep notice state sent to runtimes.
type HostNotices struct {
	HubSeq    uint64
	HubEpoch  uint64
	Connected bool
	KeepSeq   uint64
	Keep      []string
}

// RowExtras is what a runtime.sessions push reports beyond the session rows.
type RowExtras struct {
	Resume           map[string][]string
	Transcripts      map[string]string
	Earlier          map[string][]string
	Threads          map[string]string
	AgyConversations map[string]string
	Unlisted         map[string]bool
	UnlistedSaid     bool
	Held             map[string][]string
}

// AgyRowExtras is what the Antigravity companion reports alongside its rows.
type AgyRowExtras struct {
	Background map[string][]proto.BackgroundTask
	Native     map[string]bool
	ACPActive  map[string]bool
	ACPPIDs    map[string]int
}

// InputKey identifies one waiting command input on a session.
type InputKey struct {
	Session string
	Task    string
}

const (
	PolicyPlain int = iota
	PolicyAgy
	PolicyCursor
)

// Traits are the agent-level facts derived from a runtime's hello.
type Traits struct {
	Policy           int
	ColdCall         time.Duration
	ReadonlySandbox  bool
	IsolatesVisitors bool
	AutoMayBypass    bool
	LocalStore       bool
	CompanionHost    string
	CompanionSteer   bool
	Orchestrator     bool
	IdleCompacts     bool
	ConfirmsModes    bool
	PlansHere        bool
	MCPAhead         bool
	StopMarks        bool
	SendNowUnmarks   bool
	WriteProfile     bool
}

// PendingPlanMode records an approved plan target mode awaiting runtime confirmation.
type PendingPlanMode struct {
	Requested string
	Actor     *proto.ModeActor
	At        time.Time
}

// AgyClaim is the runtime session that claims an Antigravity conversation.
type AgyClaim struct {
	Session string
	Live    bool
}

// CodexThreadClaim is the runtime session that claims a Codex thread.
type CodexThreadClaim struct {
	Session string
	Live    bool
}

// AgyCompanionRow reports a local Antigravity companion row's provenance and activity.
type AgyCompanionRow struct {
	Native         bool
	ACPActive      bool
	ACPKnown       bool
	PaneBackground []proto.BackgroundTask
}
