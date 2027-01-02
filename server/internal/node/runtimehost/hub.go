package runtimehost

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Hub contains the fixed dependencies of one logical manager. No manager is
// needed for local handshakes, supervision or the offline session inventory.
type Hub struct {
	link      *Link
	peer      *rpc.Peer
	home, dir string
	calls     Calls
	proofs    Proofs
	lists     Lists
	local     LocalServices
	flights   Flights
}

func NewHub(link *Link, peer *rpc.Peer, home, dir string, calls Calls, proofs Proofs, lists Lists, local LocalServices, flights Flights) *Hub {
	return &Hub{link: link, peer: peer, home: home, dir: dir, calls: calls, proofs: proofs, lists: lists, local: local, flights: flights}
}

type Calls interface {
	Ask(context.Context, *runtimeowner.Conn, json.RawMessage) (proto.Resolution, error)
	Tools(context.Context, *runtimeowner.Directory, *runtimeowner.Conn, json.RawMessage) ([]proto.Tool, error)
	Call(context.Context, *runtimeowner.Directory, *runtimeowner.Conn, runtimewire.ToolCall) (json.RawMessage, error)
	VisitorCheck(context.Context) (string, func(string) bool, error)
}

type Proofs interface {
	AttestOrigin(*runtimeowner.Directory, *runtimeowner.Conn, json.RawMessage) error
	AttestGuest(*runtimeowner.Directory, *runtimeowner.Conn, json.RawMessage) error
	AuthorizeToken(*runtimeowner.Conn, string) error
	WorkerBound(*runtimeowner.Conn, string) bool
	Policy() execpolicy.Snapshot
	ReadonlyOffer(*runtimeowner.Conn) ([]string, bool)
	GateReleaser() func([]string)
}

type Normalizer interface {
	Normalize(*runtimeowner.Conn, []proto.Session, map[string]bool) ([]proto.Session, runtimeowner.RowNotes)
}

// Reports interprets local records even between management connections.
type Reports interface {
	Normalizer
	Extras(*runtimeowner.Conn, runtimeowner.ListPush, json.RawMessage, int) (runtimeowner.ListPush, runtimewire.RowExtras)
}

type Lists interface {
	Normalizer
	FoundTranscripts(map[string]string) map[string]string
	Publish(*runtimeowner.Conn, json.RawMessage, []proto.Session, []string, map[string]runtimereg.Attempt, []string)
	Event(*runtimeowner.Conn, string, json.RawMessage)
	PushLive(string, *proto.SessionLive)
	NotifySessions()
	NotifySessionsSoon() <-chan struct{}
}

type LocalServices interface {
	EngineHostOff(string) bool
	EnsureDesktopMCP()
	RememberAgyRoot(string)
	ReleaseClaimedCodex()
	CursorDefaultPermissionMode() string
	CursorBridgeBindings() *cursor.AssistantBridgeBindings
}

type Flights interface {
	Invalidate(*runtimeowner.Conn)
	Purge(*runtimeowner.Conn, uint64)
}
