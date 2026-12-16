package turnresume

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ledger is the durable turn execution store. *db.DB implements it.
type Ledger interface {
	RecordOwnerTurnInput(context.Context, string, string, string, int64, []byte, []byte) error
	RecordTurnStop(context.Context, string, string) error
	RecoverableTurns(context.Context, string, string, int) ([]db.TurnExecution, error)
	ConversationTurnControls(context.Context, string, string) (int64, int64, string, error)
	MarkTurnCheckpoint(context.Context, db.TurnExecution, int64, string, string, string) (bool, error)
	ClaimTurnResume(context.Context, db.TurnResumeFence, string, time.Duration) (*db.TurnResumeClaim, error)
	TurnResumeDispatchCurrent(context.Context, db.TurnResumeFence, string) (bool, error)
	TurnResumeCheckByToken(context.Context, string, string, string, string) (bool, error)
	FinishTurnExecution(context.Context, string, string, string, string, string, string) (bool, error)
}

// LogicalStore is the logical-conversation subset the recovery reads.
type LogicalStore interface {
	LogicalConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	LogicalConversations(ctx context.Context) ([]db.LogicalConversation, error)
}

// ConfigStore persists execution identity captured at the owner send.
type ConfigStore interface {
	SetConversationPick(context.Context, string, string, int64, db.ConversationPick) error
	SetConversationSegmentModes(context.Context, string, string, int64, string, *string, *string, *string) error
}

// Host is what the component takes from the assistant root. platform.Base supplies
// Store/Lang/Call/Logf/Hello; the root adapter adds the narrow edges below.
type Host interface {
	platform.Base
	ReadOnlyPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error)
	SameMachine(a, b string) bool
	PhysicalLogicalConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	HistorySession(ctx context.Context, machine, sid string) (proto.Session, bool)
	IsAssistantRow(row proto.Session) bool
	AdoptOrdinary(ctx context.Context, machine, id string, row proto.Session) (*db.LogicalConversation, error)
	LogicalChanged()
	MainRoute(ctx context.Context) (mainChat, machine string)
	DefaultLauncher(ctx context.Context) string
	LauncherAgent(ctx context.Context, machine, launcher string) string
}

// Edges are the root-only capabilities the recovery needs beyond platform.Base.
// The root injects existing Service method values directly, so the root package
// declares one compact constructor rather than one wrapper method per edge.
type Edges struct {
	ReadOnlyPhysical            func(ctx context.Context, machine, method string, params any) (json.RawMessage, error)
	SameMachine                 func(a, b string) bool
	PhysicalLogicalConversation func(ctx context.Context, st ports.LogicalConversationStore, machine, session string) (*db.LogicalConversation, error)
	HistorySession              func(ctx context.Context, machine, sid string) (proto.Session, bool)
	IsAssistantRow              func(row proto.Session) bool
	AdoptOrdinary               func(ctx context.Context, st ports.LogicalConversationStore, machine, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error)
	LogicalChanged              func()
	MainRoute                   func(ctx context.Context) (mainChat, machine string)
	DefaultLauncher             func(ctx context.Context) string
	LauncherAgent               func(ctx context.Context, machine, launcher string) string
}

type funcHost struct {
	platform.Base
	e Edges
}

func (h funcHost) ReadOnlyPhysical(ctx context.Context, m, method string, p any) (json.RawMessage, error) {
	return h.e.ReadOnlyPhysical(ctx, m, method, p)
}
func (h funcHost) SameMachine(a, b string) bool { return h.e.SameMachine(a, b) }
func (h funcHost) PhysicalLogicalConversation(ctx context.Context, m, s string) (*db.LogicalConversation, error) {
	st, _ := h.Store().(ports.LogicalConversationStore)
	return h.e.PhysicalLogicalConversation(ctx, st, m, s)
}
func (h funcHost) HistorySession(ctx context.Context, m, s string) (proto.Session, bool) {
	return h.e.HistorySession(ctx, m, s)
}
func (h funcHost) IsAssistantRow(r proto.Session) bool { return h.e.IsAssistantRow(r) }
func (h funcHost) AdoptOrdinary(ctx context.Context, m, id string, r proto.Session) (*db.LogicalConversation, error) {
	st, _ := h.Store().(ports.LogicalConversationStore)
	return h.e.AdoptOrdinary(ctx, st, m, id, r, true, false)
}
func (h funcHost) LogicalChanged()                                { h.e.LogicalChanged() }
func (h funcHost) MainRoute(ctx context.Context) (string, string) { return h.e.MainRoute(ctx) }
func (h funcHost) DefaultLauncher(ctx context.Context) string     { return h.e.DefaultLauncher(ctx) }
func (h funcHost) LauncherAgent(ctx context.Context, m, l string) string {
	return h.e.LauncherAgent(ctx, m, l)
}

// NewHost builds a Host from the shared platform base and injected root edges.
func NewHost(base platform.Base, e Edges) Host { return funcHost{Base: base, e: e} }

// Component is the turn-resume recovery; it holds no mutable state.
type Component struct{ host Host }

// New builds the component on h.
func New(h Host) *Component { return &Component{host: h} }

func (c *Component) ledger() Ledger             { l, _ := c.host.Store().(Ledger); return l }
func (c *Component) logicalStore() LogicalStore { st, _ := c.host.Store().(LogicalStore); return st }
func (c *Component) configStore() ConfigStore   { st, _ := c.host.Store().(ConfigStore); return st }
