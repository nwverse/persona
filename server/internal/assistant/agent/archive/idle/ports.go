// Package idle owns idle archive observation, its audit history and the guarded idle close's five-step protection.
// The archive ledger stays in agent/archive; this package asks it for narrow generation operations and never sees its
// locks or records map.
//
//persona:layer application
package idle

import (
	"context"
	"time"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// MachineStatus is the live connection and inventory evidence for a guarded close.
type MachineStatus interface {
	ConnectedAt(string) time.Time
	Summary(string) (devices.Summary, bool)
	Shown(string) (devices.Shown, bool)
}

// Host is the assistant facts and effects idle close takes at its call. The root adapter implements it; its width is
// held by TestAssistantHostWidthOnlyShrinks. Task writing and the todo book's lock are deliberately absent: the root
// owns the reservation bridge and returns only a release function.
type Host interface {
	platform.Base

	Canonical(machine string) string
	Connection() MachineStatus
	Machine(id string) (string, bool)
	ReadNodeSession(machine, id string) (proto.Session, bool, error)

	PublishList(machine string) []proto.Session
	PublishListAtArchiveMark(machine string, mark ...uint64) ([]proto.Session, bool)
	MarkRead(ctx context.Context, row proto.Session)

	PendingInteractions() []proto.Interaction
	Directions(ctx context.Context) (map[string]direction.Direction, bool)
	MainConversationID(ctx context.Context) string
	Leader(ctx context.Context, id string) bool

	EnsureTodosLoaded(ctx context.Context) error
	TodoInputs() ([]archiveread.TodoLinkInput, map[[2]string]bool)
	ResponsibleSessions() []todobook.SessionRef
	ReserveIdleClose(mid string, ids []string) (func(), string, bool)
	CheckOpen(mid string, ids []string) string

	WithExtensionReader(ctx context.Context, ext string) context.Context
	ExtensionHides(ctx context.Context, space string) bool
}

// Archives is the ledger side idle close uses. *archive.Owner implements it; it is not part of Host and does not widen
// the assistant-facing surface. Stage tokens are opaque outside the archive package.
type Archives interface {
	Inventory(ctx context.Context, machine string) ([]proto.Session, bool, error)
	Records(ctx context.Context) (map[string]archiveread.Record, error)
	StageIdle(ctx context.Context, row proto.Session, provisionalClose bool) (agentarchive.Stage, error)
	StageCurrent(ctx context.Context, st agentarchive.Stage) (bool, error)
	RollbackStage(ctx context.Context, st agentarchive.Stage) error
	CompleteClose(ctx context.Context, row proto.Session, at time.Time, retryNative bool) (uint64, error)
	RetryNativeArchiveClosed(ctx context.Context, row proto.Session)
	RetireGuarded(ctx context.Context, row proto.Session, guards ...agentarchive.Guard) agentarchive.CloseResult
	NativeWanted(row proto.Session, archived bool)
}
