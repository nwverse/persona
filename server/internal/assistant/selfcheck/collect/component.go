// Package collect gathers the assistant's read-only daily self-check: intervention and card-ledger counts, model
// purpose failures, stalled and unassigned todos, repeated bot-rule candidates, blocked auto reviews, 24h/7d
// throughput and instruction bloat. Every fact comes from the ports below; the package never reaches the Service or
// its store types, and it writes nothing.
//
//persona:layer application
package collect

import (
	"context"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// SettingsFacts is the slice of the owner's settings the self-check reads. The root's adapter supplies the resolved
// Settings; no root Settings type crosses this package boundary.
type SettingsFacts interface {
	Main() string
	MainMachineID() string
	BackgroundSupervisor() string
	BackgroundSupervisorMachineID() string
	MachineID() string
	QuietHours() string
	// Location is the owner's time zone as configured.
	Location() *time.Location
	// NotesValue is the explicit assistant notes override; nil when the owner never set it.
	NotesValue() *string
	// InstructionMode is how extension instructions are merged into the assistant's instructions.
	InstructionMode() string
}

// Host is the runtime and owner settings the report reads: the shared platform base carries the store, language,
// location, calls and log, and these are the few additional questions about the running manager.
type Host interface {
	platform.Base

	// HubPresent distinguishes a manager running against the hub from a local/test Service without one.
	HubPresent() bool
	Settings(ctx context.Context) SettingsFacts
	SettingsLastGood(ctx context.Context) SettingsFacts

	// NodeCall calls a machine's node through the manager's own connection.
	NodeCall(ctx context.Context, machine, method string, params, out any) error
	// OutboundOptions prepares the verified outbound identities for a channel target.
	OutboundOptions(ctx context.Context, channel, target string) []assistantwire.InboxOutboundOption
	AutopullStatus(ctx context.Context, until time.Time) *assistantwire.SelfCheckAutopullStatus

	ReviewTarget(ctx context.Context) assistantwire.AutoReviewTarget
	ReviewConfig(ctx context.Context) assistantwire.ReviewConfig
	AssistantNotes(ctx context.Context) string
	// KnowledgeEngine is the open knowledge base, or nil when it is unavailable.
	KnowledgeEngine(ctx context.Context) (*kb.Engine, error)
}

// Fleet is the computers and their sessions as the manager's device layer sees them.
type Fleet interface {
	// FleetSummaries is the reachable and unreachable fleet roster; present is false when no fleet source is configured.
	FleetSummaries() (list []devices.Summary, present bool)
	// DeviceShown is whether the machine's list is its node's and whether the fleet knows it.
	DeviceShown(id string) (listed, known bool)
	ListedSessions(ctx context.Context, machine string) ([]proto.Session, error)
	CanonicalMachine(id string) string
	HasNode(id string) bool
	FleetMachineName(id string) (string, bool)
}

// Reports is the already-collected model, rule and card-ledger read surface.
type Reports interface {
	CardsOnChecked(ctx context.Context, day string) ([]assistantwire.CardLedgerCount, bool)
	PurposeHealthSnapshots() []assistantwire.PurposeModelHealth
	// ModelUsageByPurpose is the stored per-purpose usage; available is false when no usage store exists.
	ModelUsageByPurpose(ctx context.Context, until time.Time, days int) (usage map[string]db.ModelUsage, available bool, err error)
	RuleAudit(ctx context.Context, since, until time.Time) *assistantwire.RuleAuditSummary
}

// Directions is the current direction leadership and the machine each direction lives on.
type Directions interface {
	CurrentLeaders(ctx context.Context, cfg SettingsFacts) ([]string, map[string]string)
	CurrentLeadersNamed(ctx context.Context, cfg SettingsFacts, projectNames map[string]string, namesOK bool) ([]string, map[string]string)
	InactiveDirectionLeaders(ctx context.Context, ids []string) ([]string, error)
	DirectionSnapshot(ctx context.Context, id string) (directionowner.Direction, bool, bool)
	DirectionMachine(ctx context.Context, cfg SettingsFacts, id string) string
	EffectiveBoardMachine(id string) string
}

// Todos is the task ledger's read surface. Load runs the same startup refresh the other self-check callers use.
type Todos interface {
	Load(ctx context.Context) error
	Stalled() []StalledTodo
	ReviewsEndedIn(since, until time.Time) []todobook.AutoReview
	EfficiencySamples(since, until time.Time) []EfficiencyEntry
	// UnattendedCounts returns how many handed-out tasks exist and how many no supervisor, main conversation or
	// current direction leader will pick up. The partition is the card ledger's existing shared rule.
	UnattendedCounts(ctx context.Context) (total, unassigned int)
}

// StalledTodo is one task waiting in parked, needs-user or pending-review state.
type StalledTodo struct {
	id, title, state string
	since            time.Time
}

// NewStalledTodo names one stalled task as the ledger reported it.
func NewStalledTodo(id, title, state string, since time.Time) StalledTodo {
	return StalledTodo{id: id, title: title, state: state, since: since}
}

func (t StalledTodo) ID() string       { return t.id }
func (t StalledTodo) Title() string    { return t.title }
func (t StalledTodo) State() string    { return t.state }
func (t StalledTodo) Since() time.Time { return t.since }

// EfficiencyEntry is one task's efficiency sample plus whether its repository links count in this window.
type EfficiencyEntry struct {
	todoID  string
	sample  selfcheck.TodoSample
	readPRs bool
}

// NewEfficiencyEntry packages one efficiency sample.
func NewEfficiencyEntry(todoID string, sample selfcheck.TodoSample, readPRs bool) EfficiencyEntry {
	return EfficiencyEntry{todoID: todoID, sample: sample, readPRs: readPRs}
}

func (e EfficiencyEntry) TodoID() string               { return e.todoID }
func (e EfficiencyEntry) Sample() selfcheck.TodoSample { return e.sample }
func (e EfficiencyEntry) ReadPRs() bool                { return e.readPRs }

// Component collects reports through the narrow ports above. It holds no mutable state.
type Component struct {
	host       Host
	fleet      Fleet
	reports    Reports
	directions Directions
	todos      Todos
}

// New makes a collector over the runtime, fleet, report, direction and task ports. The root adapter implements the
// first four; tests supply their own narrow fakes.
func New(h Host, f Fleet, r Reports, d Directions, t Todos) *Component {
	return &Component{host: h, fleet: f, reports: r, directions: d, todos: t}
}
