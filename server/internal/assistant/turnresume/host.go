package turnresume

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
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
	PhysicalLogicalConversation(ctx context.Context, st LogicalStore, machine, session string) (*db.LogicalConversation, error)
	HistorySession(ctx context.Context, machine, sid string) (proto.Session, bool)
	IsAssistantRow(row proto.Session) bool
	SessionEngineAgent(row proto.Session) string
	AdoptOrdinary(ctx context.Context, st LogicalStore, machine, id string, row proto.Session) (*db.LogicalConversation, error)
	LogicalChanged()
	MainRoute(ctx context.Context) (mainChat, machine string)
	DefaultLauncher(ctx context.Context) string
	LauncherAgent(ctx context.Context, machine, launcher string) string
}

// Component is the turn-resume recovery; it holds no mutable state.
type Component struct{ host Host }

// New builds the component on h.
func New(h Host) *Component { return &Component{host: h} }

func (c *Component) ledger() Ledger             { l, _ := c.host.Store().(Ledger); return l }
func (c *Component) logicalStore() LogicalStore { st, _ := c.host.Store().(LogicalStore); return st }
func (c *Component) configStore() ConfigStore   { st, _ := c.host.Store().(ConfigStore); return st }
