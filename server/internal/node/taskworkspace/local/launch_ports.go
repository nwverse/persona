package local

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// RuntimeSession is the read-only launch view of one runtime connection. The
// root runtime registry owns the connection; this port only returns the facts
// the workspace stop decision needs.
type RuntimeSession interface {
	StopFacts(id string) (row proto.Session, rowOK, listed, closed bool, cause proto.StopCause, hasCause bool)
	ConfirmClosed(ctx context.Context, id string) (closed, notFound, sameOwner, listed bool, row proto.Session, held bool, err error)
}

// RuntimeLaunchSource supplies the runtime registry and local process facts
// produced by other owners. It decides nothing about a workspace launch.
type RuntimeLaunchSource interface {
	OwnersByPrefix(prefix string) []RuntimeSession
	Route(id string) (rt RuntimeSession, known, runtimeID bool)
	Held(id string) bool
	AgentLive(id string) bool
	CompanionStarting(id string) bool
	PendingByPrefix(prefix string) bool
}

// LaunchRecordSource supplies session record, start-window and transcript file
// observations. The stop evaluation itself stays in this package.
type LaunchRecordSource interface {
	RefreshForLaunch(ctx context.Context) error
	SwitchingUnderWay(id string) bool
	StateStamp(id string) LaunchStateStamp
	StartingHoldAfter(id string, stopAt int64) bool
	WithinStartWindow(id string, stopAt int64) bool
	UnlistedSession(id string) (recordsLoaded, starting bool, transcript string, desktop bool)
	SessionFileCwd(id string) (string, error)
	NotFoundReason(id string, err error) string
}

// CodexStopSource supplies the Codex rollout and app-server evidence that the
// terminal stop evaluation combines. The Codex registry owns these probes.
type CodexStopSource interface {
	CodexLoaded(id string) bool
	AppServerActive(id string) bool
	StopProof(ctx context.Context, id string, idleDaemon bool, stopAt int64, inWindow bool) bool
	UnlistedCodex(id string) (exists bool, cwd string, freshOpen bool)
}

// launchPorts binds the read-only evidence sources for launch-stop checks and
// the wire reason the root stop writer stores.
type launchPorts struct {
	reason  string
	runtime RuntimeLaunchSource
	records LaunchRecordSource
	codex   CodexStopSource
}
