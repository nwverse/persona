package codexdialog

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

const pasteStart, pasteEnd = "\x1b[200~", "\x1b[201~"

var DialogPause = time.Second

type Text interface {
	Inert(string) string
	Command(string) string
}

type Terminal interface {
	ReadPane(context.Context, string, string, int) (string, error)
	ReadPaneANSI(context.Context, string, string, int) (string, error)
	PlainScreen(string) bool
	SendText(context.Context, string, string) error
	SendKeys(context.Context, string, ...string) error
	CanTypeText(string) bool
	HostPrompt(context.Context, string, string) error
	RefreshFinishedHerdrPane(string)
	Logf(string, ...any)
}

type composer struct {
	Text            Text
	IO              Terminal
	Input           Input
	DialogMessage   string
	DeliveryRefusal func(error) error
}

type Composer = composer

// MainConnection identifies one live assistant process, even if the same
// conversation has since been reopened on a different connection.
type MainConnection interface {
	Cwd() string
	Live() bool
	Busy() bool
	Turn() string
	Send(context.Context, string, string) error
	Question(transcript.CodexAsk, string, string, time.Time) (proto.Interaction, bool)
	Deliver(context.Context, proto.Interaction, proto.Resolution, time.Duration, func(func(*transcript.CodexAsks)) bool, func(context.Context, string) error) error
}

type MainSession interface {
	MainQuestions(string) map[string]MainConnection
	CurrentMain(string) MainConnection
	MainTitle(string, string) string
	MainPath(string) string
	MainSteerBlocked(string) bool
}

type Inventory interface {
	Visibility() func(proto.Session) bool
	ReportedCwd(context.Context, string, host.Agent) string
	Conversation(string, string) (string, string)
	Path(string) string
	HistoryFile(codexdaemon.Source) string
	RefreshHistory(string) error
	Agent(string) (host.Agent, bool)
	CompactBusy(string) (bool, bool)
	Chat(codexdaemon.Source) bool
}

type Feed interface {
	OtherCards(context.Context) []proto.Interaction
	Blocked(string, string) bool
	RefreshOutside(context.Context)
}

type questions struct {
	Composer
	Book    *Cards
	Panes   *panes.PaneBook
	Tracker *codexhome.PaneTracker
	Pool    *codexdaemon.Registry
	Peer    *rpc.Peer
	Exec    *sessionexec.Directory
	Main    MainSession
	Rows    Inventory
	Feed    Feed
}

type Questions = questions

func (c *Cards) TurnState(id, path string) (working, async bool) {
	if tail := c.tail(id, path); tail != nil {
		tail.mu.Lock()
		defer tail.mu.Unlock()
		if tail.read() {
			return tail.asks.TurnWorking(), slices.ContainsFunc(tail.asks.Open(), func(q transcript.CodexAsk) bool { return q.Async })
		}
	}
	return false, false
}

// contentRows are rows without the blank ones they end in.
func contentRows(rows []string) []string {
	n := len(rows)
	for n > 0 && strings.TrimSpace(screen.Plain(rows[n-1])) == "" {
		n--
	}
	return rows[:n]
}

// screenRows are a read's rows (\r\n or \n ends a row).
func screenRows(s string) []string {
	return strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}
