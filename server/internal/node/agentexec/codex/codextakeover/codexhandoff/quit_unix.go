//go:build linux || darwin

package codexhandoff

import (
	"context"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

type platformChecks interface {
	WriterProcess(int) (codexdiscovery.Process, bool)
	Foreground(int, int, string) bool
}

// Ctrl+D enters Codex's shutdown-first TUI path. Process signals do not: never
// replace this with SIGTERM/SIGKILL, or treat a timeout as a released writer.
func (n Driver) Stop(ctx context.Context, writer Writer) error {
	return codextakeover.StopWriter(ctx, n.quitPorts(writer))
}

func (n Driver) PrepareQuit(ctx context.Context, writer Writer) (func() error, error) {
	return codextakeover.PrepareQuit(ctx, n.quitPorts(writer))
}

// quitPorts adapts the node host registry, Orca table and writer observations to the
// leaf's narrow quit-dispatch ports.
func (n Driver) quitPorts(writer Writer) codextakeover.QuitPorts {
	w := codextakeover.NewWriter(writer.PID, writer.Start)
	alive := func(p codextakeover.Writer) bool { return sameProcess(p.PID(), p.Start()) }
	orcaPane := func(pid int) (string, bool) {
		procs, err := orca.Scan()
		if err != nil {
			return "", false
		}
		for key, ps := range procs {
			for _, p := range ps {
				if p.Pid() == pid {
					return key, true
				}
			}
		}
		return "", false
	}
	quitOrca := func(ctx context.Context, qw codextakeover.Writer, pane string) (func() error, error) {
		return codexQuitTerminal(ctx, Writer{PID: qw.PID(), Start: qw.Start()}, pane)
	}
	quitTmux := func(ctx context.Context, qw codextakeover.Writer, p codexdiscovery.Process) (func() error, bool, error) {
		return n.codexQuitTmux(ctx, Writer{PID: qw.PID(), Start: qw.Start()}, p.TmuxPane, p.TmuxSocket)
	}
	quitHost := func(ctx context.Context, qw codextakeover.Writer, kind string, ref host.PaneRef) (func() error, bool, error) {
		return n.codexQuitHostPane(ctx, n.Screen.Host(kind), ref, Writer{PID: qw.PID(), Start: qw.Start()})
	}
	resolveHerdr := func(p codexdiscovery.Process) host.PaneRef {
		h := n.Screen.Host(host.Herdr)
		paneID := p.Pane
		if hh, ok := h.(interface{ OwnSession() string }); ok {
			paneID = herdr.PaneOf(p.Pane, p.HerdrSession, hh.OwnSession())
		} else if n.HasHosts {
			paneID = n.Screen.ObservedPane(p.Pane, p.HerdrSession)
		} else if p.HerdrSession != "" {
			paneID = herdr.PaneOf(p.Pane, p.HerdrSession, "")
		}
		return host.ParsePane(paneID)
	}
	return codextakeover.NewQuitPorts(w, alive, codexdaemon.TakeoverRefusal, n.Verify.WriterProcess, orcaPane, quitOrca, quitTmux, quitHost, resolveHerdr)
}

func (NativeChecks) WriterProcess(pid int) (codexdiscovery.Process, bool) {
	p, ok := codextakeover.ReadWriterProcess(pid)
	return p, ok
}

func (NativeChecks) Foreground(writerPID, panePID int, paneTTY string) bool {
	return codextakeover.SameTmuxForeground(writerPID, panePID, paneTTY)
}

func (n Driver) codexQuitTmux(ctx context.Context, writer Writer, pane, socket string) (func() error, bool, error) {
	paneStr := termhost.TmuxPaneOf(pane, socket)
	if paneStr == "" {
		return nil, false, codexdaemon.TakeoverRefusal("unavailable")
	}
	inspector, ok := n.Screen.(interface {
		TmuxInspector(host.Host, host.PaneRef) codextakeover.TmuxInspector
	})
	if !ok {
		return nil, false, codexdaemon.TakeoverRefusal("unavailable")
	}
	ref := host.ParsePane(paneStr)
	h := n.Screen.Host(host.Tmux)
	if h == nil {
		return nil, false, codexdaemon.TakeoverRefusal("unavailable")
	}
	inspect := inspector.TmuxInspector(h, ref)
	w := codextakeover.NewWriter(writer.PID, writer.Start)
	alive := func(qw codextakeover.Writer) bool { return sameProcess(qw.PID(), qw.Start()) }
	return codextakeover.PlanTmuxCtrlD(ctx, w, h, ref, inspect, n.Verify.Foreground, alive, codexdaemon.TakeoverRefusal)
}

func (n Driver) codexQuitHostPane(ctx context.Context, h host.Host, ref host.PaneRef, writer Writer) (func() error, bool, error) {
	w := codextakeover.NewWriter(writer.PID, writer.Start)
	alive := func(qw codextakeover.Writer) bool { return sameProcess(qw.PID(), qw.Start()) }
	return codextakeover.PlanTerminalCtrlD(ctx, w, h, ref, "", alive, codexdaemon.TakeoverRefusal)
}

func codexQuitTerminal(ctx context.Context, writer Writer, pane string) (func() error, error) {
	return orcahost.PrepareCodexQuit(ctx, writer.PID, pane, codexQuitComposer, func() bool {
		return sameProcess(writer.PID, writer.Start)
	}, codexdaemon.TakeoverRefusal)
}

func codexQuitComposer(text string) bool {
	return codextakeover.ComposerQuitReady(text)
}

func sameProcess(pid int, start string) bool {
	return hooks.ProcessAlive(pid, start, procinfo.StartMark, osproc.AliveMine)
}
