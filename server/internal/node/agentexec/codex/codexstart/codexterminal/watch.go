package codexterminal

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type Watch struct {
	mu      sync.Mutex
	running atomic.Bool
	looks   map[*panes.Wait]*codexLook
}

type RolloutFiles interface {
	OpenFiles([]codexdiscovery.Process) (map[int][]string, bool)
	ObservedPane(string, string) string
	SessionBlocked(string) bool
	KeepThread(string, string) bool
	RecentThreads(string) iter.Seq[codexask.LazyThread]
	RealPath(string) string
}

type WaitBinding interface {
	PromoteWaiting(*panes.Wait, string) bool
	TerminalOwner(string) string
	NormalizedThread(string, string) string
	MarkWaitingTab(context.Context, string, string)
	NameTab(context.Context, string, string)
}

type Rows interface {
	Agent(string) (host.Agent, bool)
	PaneAgent(context.Context, string) (*host.Agent, error)
	SessionRow(string, host.Agent) *proto.Session
	Changed()
	Refresh(context.Context) error
}

type waitDriver struct {
	WaitGrants panes.GrantStore
	codexdialog.Composer
	Home, DefaultHome string
	Peer              *rpc.Peer
	State             *record.Store
	Panes             *panes.PaneBook
	Exec              *sessionexec.Directory
	Pool              *codexdaemon.Registry
	Scan              *Watch
	Files             RolloutFiles
	Binding           WaitBinding
	Rows              Rows
}

type WaitDriver = waitDriver
