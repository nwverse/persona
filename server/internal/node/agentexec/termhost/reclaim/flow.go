package reclaim

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Inventory refreshes the shared host view. A strict read goes to the server of the named pane.
type Inventory interface {
	RefreshHostInventory(ctx context.Context, strict bool, only ...host.Host) error
	RefreshPaneStrict(ctx context.Context, pane string) error
	RestartBoundaryForPane(pane string) time.Time
	StartingSession(id string) bool
}

// Sessions supplies the connection's observations and the durable stop acknowledgement.
type Sessions interface {
	TerminalAssistant(id string, includeRuntime bool) bool
	TerminalConversation(pids []int) (int, string)
	SaveStopCause(ctx context.Context, id string, cause proto.StopCause, wrote ...func(int64, proto.StopCause)) error
	Refusal(code, reason string) error
}

type Switches interface {
	UnderWay(string) bool
	Refusal(string) error
}
type Announcer interface{ NotifySessions() }
type Driving interface{ Driving(id string) bool }
type Starts interface{ Starting(id string) bool }
type KeptStarts interface{ Kept(pane string) bool }

// local holds the observations protected by the connection lock. The lock comes before
// the record, pane and stream locks. Host calls never run under it.
type local struct {
	mu       *sync.Mutex
	book     *Book
	panes    *panes.PaneBook
	state    *record.Store
	terms    *termhost.Streams
	starts   Starts
	kept     KeptStarts
	settings Driving
	prefix   string
}

func NewLocal(mu *sync.Mutex, book *Book, p *panes.PaneBook, state *record.Store, streams *termhost.Streams, starts Starts, kept KeptStarts, settings Driving, prefix string) local {
	return local{mu, book, p, state, streams, starts, kept, settings, prefix}
}

// Flow borrows the session's existing reservations. A close can outlast the
// local lock, but cannot overtake a Resume holding the recovery reservation.
type Flow struct {
	local
	hosts     *host.Registry
	directory *sessionexec.Directory
	switches  Switches
	grants    panes.GrantStore
	inventory Inventory
	sessions  Sessions
	announce  Announcer
	peer      *rpc.Peer
	dir       string
	boot      time.Time
}

func New(view local, hosts *host.Registry, directory *sessionexec.Directory, switches Switches, grants panes.GrantStore, inventory Inventory, sessions Sessions, announce Announcer, peer *rpc.Peer, dir string, boot time.Time) Flow {
	return Flow{view, hosts, directory, switches, grants, inventory, sessions, announce, peer, dir, boot}
}

// Automatic applies the configured grace and the manager's per-session policy.
// Explicit user closes and start receipts do not consume these settings.
type Automatic struct {
	flow     Flow
	grace    time.Duration
	override bool
}

func (n Flow) Automatic(grace time.Duration, override bool) Automatic {
	return Automatic{n, grace, override}
}
