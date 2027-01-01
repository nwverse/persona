package archive

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the archive ledger, HTTP routes and guarded close take from the assistant. The root adapter implements
// it; a component test supplies only these methods over platform.Base. Its width is held by
// TestAssistantHostWidthOnlyShrinks.
type Host interface {
	platform.Base
	platform.SessionLookup

	Call(ctx context.Context, machine, method string, params, out any) error
	NodeCall(ctx context.Context, machine, method string, params, out any) error
	PhysicalSession(machine, id string) (proto.Session, bool)
	MarkSeen(ctx context.Context, machine, id string, at time.Time)
	Late()

	Machine(id string) (string, bool)
	Machines() []string
	Unarchived(machine string) ([]proto.Session, error)
	Fold(machine string, rows []proto.Session)
	ReadNodeSession(machine, id string) (proto.Session, bool, error)
	Visible(machine string, rows []proto.Session) []proto.Session

	PublishList(machine string) []proto.Session
	PublishListAtArchiveMark(machine string, mark ...uint64) ([]proto.Session, bool)
	RefreshDirectionTree(bool)
	MarkRead(ctx context.Context, row proto.Session)
	Reclaim(ctx context.Context, machine, id, dir string)
	EndDepartedCodexQuestions(machine string)
	WithdrawScreenCards(row proto.Session, keep func(proto.Interaction) bool) int

	PendingInteractions() []proto.Interaction
	Resolve(id string, resolution proto.Resolution) error

	TodosHidden(ctx context.Context, ids []string) map[string]bool
	Manager() string
	ExtensionHides(ctx context.Context, space string) bool
	Restricted(ctx context.Context) bool
}

// TodoLinks is the one task-book read session links need.
type TodoLinks interface {
	TodoInputs() ([]archiveread.TodoLinkInput, map[[2]string]bool)
}

// AutoHost is what automatic closed-session archiving takes at the call. The owner supplies its ledger operations.
type AutoHost interface {
	TodoLinks
	platform.Base

	AutoArchivePolicy(ctx context.Context) archiveread.AutoArchivePolicy
	FiledSessions(ctx context.Context) (map[[2]string]bool, error)
	PinnedSessions(machine string) func(string) bool
	SnoozedSession(machine string, row proto.Session, now time.Time) bool
	TodosLoaded() bool
	Canonical(machine string) string
	PublishList(machine string) []proto.Session
}

// ToolHost is the custody and language side of the agent_archive tools. The owner supplies archive writes and native
// status.
type ToolHost interface {
	Logf(format string, args ...any)
	Lang(ctx context.Context) i18n.Lang
	FindAgentFor(ctx context.Context, machine, self, wantedMachine, session string, action custody.Action) (assistantwire.Device, proto.Session, error)
	Release(ctx context.Context, machine, self string, target assistantwire.Device, row proto.Session, mode custody.Release, args json.RawMessage) (CloseResult, string, error)
	DismissAgentSendReplyTarget(self string, ref todobook.SessionRef, at time.Time)
}

// SupersededHost is the task facts behind archiving agents a later agent took over from.
type SupersededHost interface {
	platform.Base

	TodosLoaded() bool
	SupersededAgents() []todobook.AgentLink
	SupersededCurrent(link todobook.AgentLink) bool
	DoneTaskAgentRow(ctx context.Context, lists map[string]map[string]proto.Session, link todobook.AgentLink) (proto.Session, bool)
	RetireSuperseded(ctx context.Context, link todobook.AgentLink, row proto.Session)
	FiledSessions(ctx context.Context) (map[[2]string]bool, error)
	Canonical(machine string) string
	SessionActivityReason(ctx context.Context, machine, session string, now time.Time) string
}

// EndedHost closes terminals whose session ended, only under the owner's explicit setting. Call, DeviceList and Logf
// come from platform.Base.
type EndedHost interface {
	platform.Base

	ClosesEnded(ctx context.Context) bool
	ListedSessions(ctx context.Context, machine string) ([]proto.Session, error)
	EnsureTodosLoaded(ctx context.Context) error
	TodoActive(key [2]string) bool
}
