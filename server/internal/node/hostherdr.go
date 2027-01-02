package node

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Node shim for the CLASSIC Herdr cluster, driven by node/agentexec/termhost/herdr/classic.
// herdrHost wraps classic.Host, keeps the legacy lowercase c client field and promotes
// every host method so the registry, call sites and white-box tests compile unchanged;
// named-session/route/cache types are aliases. Process scan, PID-ns translation and the
// Windows PowerShell guard are injected ports.

// herdrHost wraps the moved classic.Host; c preserves the legacy client field node.go reads.
type herdrHost struct {
	classic.Host
	c *herdr.Client
}

var (
	_ host.Host         = (*herdrHost)(nil)
	_ host.Watcher      = (*herdrHost)(nil)
	_ host.Launcher     = (*herdrHost)(nil)
	_ host.Streamer     = (*herdrHost)(nil)
	_ host.Controller   = (*herdrHost)(nil)
	_ host.FullClienter = (*herdrHost)(nil)
	_ host.Worktreer    = (*herdrHost)(nil)
)

// classicOptions adapts the node's package-level platform capabilities to the
// execution package's injected ports.
func classicOptions() []classic.Option {
	return []classic.Option{
		classic.WithProcLister(nodeHostProcLister),
		classic.WithClassifyPIDNS(classifyPeerPIDNS),
		classic.WithTranslatePIDs(translateHerdrPIDs),
		classic.WithTranslatePID(translateHerdrPIDChecked),
		classic.WithWindowsGuard(windowsClassicTerminalGuard),
	}
}

// wrapHerdrHost builds the node wrapper around a configured classic host,
// mirroring its client onto the legacy c field node.go reads.
func wrapHerdrHost(ch *classic.Host) *herdrHost {
	return &herdrHost{Host: *ch, c: ch.Client()}
}

// newHerdrHost is the herdr host on c, with the account's named sessions when
// c is the default server.
func newHerdrHost(c *herdr.Client, logf func(format string, args ...any)) *herdrHost {
	return wrapHerdrHost(classic.NewHost(c, classic.NewSessions(c, logf), classicOptions()...))
}

// herdrHosts is a registry holding only the herdr host on c (no named sessions,
// matching the historical constructor used by the registry and tests).
func herdrHosts(c *herdr.Client) *host.Registry {
	return host.NewRegistry(wrapHerdrHost(classic.NewHost(c, nil, classicOptions()...)))
}

// newTestHerdrHost builds a classic host for white-box tests with the node
// platform ports but no named sessions, optionally overriding the proc lister.
func newTestHerdrHost(c *herdr.Client, lister hostproc.Lister) *herdrHost {
	opts := classicOptions()
	if lister != nil {
		opts = append(opts, classic.WithProcLister(lister))
	}
	return wrapHerdrHost(classic.NewHost(c, nil, opts...))
}

// newTestHerdrHostNamed builds a classic host with an explicit named-session
// tracker (white-box tests construct the tracker directly).
func newTestHerdrHostNamed(c *herdr.Client, named *classic.Sessions) *herdrHost {
	return wrapHerdrHost(classic.NewHost(c, named, classicOptions()...))
}

// Env variable names the host and its processes use.
const (
	herdrPaneEnv    = nodeclient.HerdrPaneEnv
	herdrSessionEnv = nodeclient.HerdrSessionEnv
	herdrSocketEnv  = nodeclient.HerdrSocketEnv
)

// ownPane is a pane a hook, a CLI or a runtime sent — written as the default
// server sees it — as this node's herdr host writes it.
func (n *Node) ownPane(pane string) string {
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || pane == "" || host.ParsePane(pane).Kind != host.Herdr {
		return pane
	}
	own := h.OwnSession()
	if own == "" {
		return pane
	}
	if bare, ok := strings.CutPrefix(pane, "@"+own+":"); ok && bare != "" {
		return bare
	}
	if strings.HasPrefix(pane, "@") {
		return pane
	}
	return herdr.PaneOf(pane, "", own)
}

// envPane is the herdr pane a process's environment names as this node's host
// writes it; "" when it names none.
func (n *Node) envPane(getenv func(string) string) string {
	return n.herdrPaneIn(getenv(herdrPaneEnv), herdr.EnvSession(getenv))
}

// herdrPaneIn is herdr's pane id pane of session as this node's host writes it.
func (n *Node) herdrPaneIn(pane, session string) string {
	own := ""
	if h, ok := n.hosts.Get(host.Herdr).(*herdrHost); ok {
		own = h.OwnSession()
	}
	return herdr.PaneOf(pane, session, own)
}

// herdr host wiring for the extracted execution-domain cores in
// node/agentexec/termhost/herdr. The Herdr package must not import internal/node, so
// the node supplies its PATH/shell/quoting resolvers through package hooks and
// the small launcher Deps port. This file is the single adapter seam.

func init() {
	termherdr.Find = herdrBinary
	// Extra PATH tool directories (hub extra_path + version-manager shims).
	termherdr.ToolDirsFn = func(home string) []string { return workspace.NodePath.ToolDirs(home) }
	// Quote a program for the clean login shell (osproc.ShellQuote).
	termherdr.ShellQuoteFn = shellQuote
	// Windows PowerShell 7 verification before writing a restore script.
	termherdr.PowerShellStartShell = interactiveShell
}

// herdrBinaryDeps adapts the node's login-shell/path resolution to the binary
// resolver port. It needs no Node state: the helpers are package functions.
type herdrBinaryDeps struct{}

func (herdrBinaryDeps) LoginShellCommand(ctx context.Context, script string) osproc.OneShot {
	return oneShot(loginShell(ctx, script))
}

func (herdrBinaryDeps) LocalCommandPath(command string) string {
	return localCommandPath(command)
}

var _ termherdr.BinaryDeps = herdrBinaryDeps{}

// herdrBinary resolves the herdr command: PATH hit, else the login shell's.
func herdrBinary(ctx context.Context, bin string) string {
	return termherdr.Binary(ctx, bin, herdrBinaryDeps{})
}
