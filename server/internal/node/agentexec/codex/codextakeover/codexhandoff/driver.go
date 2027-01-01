package codexhandoff

import (
	"context"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

type System interface {
	Writers(codexdaemon.Source) ([]Writer, error)
	Held(codexdaemon.Source, Inspection) bool
	PrepareQuit(context.Context, Writer) (func() error, error)
	Stop(context.Context, Writer) error
	Shared(context.Context, codexdaemon.Source) ([]string, error)
	CLIClosed(codexdaemon.Source) bool
}

type turn struct {
	Cwd, Failure string
	Open         bool
}

type Turn = turn

type resumeRecord struct{ Launcher, Cwd, Mode string }

type ResumeRecord = resumeRecord
type Files interface {
	DirectoryEntries(string) ([]string, error)
	Origin(string) codexdesktop.Origin
	RealPath(string) string
	Resolve(string) (string, error)
	Stat(string) (os.FileInfo, error)
}

type Sidebar interface {
	Origin(codexdaemon.Source) codexdesktop.Origin
	Cwd(codexdaemon.Source) (string, bool)
	History(codexdaemon.Source) string
	Listed(codexdaemon.Source) bool
	Bus(string) bool
	Running(string) bool
	Available(string) bool
}

type Ownership interface {
	Reserved(session, thread string) bool
}

type inspection struct {
	Files     Files
	App       Sidebar
	Ownership Ownership
	History   *codexhistory.Pass
	Locks     *LockCache
}

type Inspection = inspection

type Sessions interface {
	Turn(string, os.FileInfo) Turn
	RefreshHistory(string) error
	Restore(context.Context, string) error
	List() []proto.Session
	OpenFiles([]codexdiscovery.Process) (map[int][]string, bool)
}

type Hosts interface {
	Select(context.Context) (context.Context, error)
	Check(string) error
	Launcher(string) (host.Launcher, error)
	Resumable(context.Context, string) bool
}

type Tabs interface {
	Workspace(context.Context, host.Launcher, string) (string, error)
	Open(context.Context, host.Launcher, string, string, []string, string) error
	WaitBox(context.Context, string, time.Duration) error
	Bundled() string
}

type ResumeIO interface {
	Pane(string) string
	Start(context.Context, string, record.View, ResumeRecord, string, []proto.Image) error
	ReadonlyError() error
	Choose(context.Context, string) context.Context
	External(string) bool
}

type Screen interface {
	Host(string) host.Host
	ObservedPane(string, string) string
}

type driver struct {
	Verify                Verification
	Commands              codexterminal.Commands
	Plans                 *codextakeover.Book[Plan]
	Pool                  *codexdaemon.Registry
	Identity              codexterminal.Identity
	Rows                  codexterminal.Rows
	Exec                  *sessionexec.Directory
	State                 *record.Store
	Home, Bin             string
	HasHosts, HasRuntimes bool
	Now                   Inspection
	Sessions              Sessions
	Hosts                 Hosts
	Tabs                  Tabs
	ResumeIO              ResumeIO
	OS                    System
	Screen                Screen
}

type Driver = driver

func (n Driver) canonical(home, base string) string {
	return codexhome.CanonicalHome(home, base, n.Now.Files.RealPath)
}
