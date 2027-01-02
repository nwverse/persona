package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The pure Claude-ready screen classification and key selection live in
// node/agentexec/claude/readyscreen.go; the polling state machine (waitReady's
// look/count/retry/transition loop) lives in node/agentexec/claude/readyflow.go.
// This file keeps the node-owned timing knobs and Port/Probe/Exit adapters.

// claudeStartWait is how long a new tab's shell may take to run claude: on a machine busy with a dozen agents,
// loading ~/.zshrc took most of a minute (#1396). claudeReadyWait is how long claude then has to show its input box.
// A node's claudeStart and claudeReady replace them when set (tests doctor.Shorten both): fields, not package variables a
// test reassigns, since a start's goroutine reads them after the request that began it has returned (#4800).
const claudeStartWait, claudeReadyWait = 3 * time.Minute, time.Minute

// claudeGoneWait is how long herdr may go without naming the claude it saw in a starting pane, with only a shell in
// front, before the start fails as claude having exited (#1447): a wrapper that runs claude twice is back in it sooner.
const claudeGoneWait = 3 * time.Second

// bypassConfirmTries is how many times a start presses "Yes, I accept"; a confirmation still on screen after that is
// reported (bypassNotAccepted) instead of pressed again. The value is owned by the sink state machine.
const bypassConfirmTries = claude.BypassConfirmTries

const bypassNotAccepted = claude.BypassNotAccepted

// claudeWaits is how long this node's starts wait for the shell to run claude, then for claude's input box.
func (n *Node) claudeWaits() (start, ready time.Duration) {
	start, ready = claudeStartWait, claudeReadyWait
	if n.claudeStart > 0 {
		start = n.claudeStart
	}
	if n.claudeReady > 0 {
		ready = n.claudeReady
	}
	return start, ready
}

// readinessPoll keeps normal terminal starts at their existing cadence. Scripted
// hosts produce their frames and rollouts synchronously and can be observed sooner.
func (n *Node) readinessPoll() time.Duration {
	if n.readyPoll > 0 {
		return n.readyPoll
	}
	return 500 * time.Millisecond
}

// startWait bounds a whole start: the shell, claude, and the first message after.
func (n *Node) startWait() time.Duration {
	start, ready := n.claudeWaits()
	return start + ready + 30*time.Second
}

// readyPanePort adapts Node/host pane operations to claude.ReadyPanePort.
type readyPanePort struct{ n *Node }

func (p readyPanePort) PaneHostFlags(pane string) (herdr, needsEvidence bool) {
	h, _, _ := p.n.paneHost(pane)
	_, herdr = h.(*herdrHost)
	return herdr, startNeedsEvidence(h)
}

func (p readyPanePort) ReadPane(ctx context.Context, pane, source string, lines int) (string, error) {
	return p.n.readPane(ctx, pane, source, lines)
}

func (p readyPanePort) PaneGone(err error) bool { return errors.Is(err, errNoOrcaTerminal) }

func (p readyPanePort) SendKeys(ctx context.Context, pane string, keys ...string) {
	_ = p.n.paneIO().SendKeys(ctx, pane, keys...)
}

func (p readyPanePort) PaneAgent(ctx context.Context, pane string) (*host.Agent, error) {
	return p.n.paneIO().PaneAgent(ctx, pane)
}

func (p readyPanePort) ShellBackOrUnknown(ctx context.Context, pane string) bool {
	return p.n.shellBackOrUnknown(ctx, pane)
}

func (p readyPanePort) ForegroundNames(ctx context.Context, pane string) []string {
	h, ref, err := p.n.paneHost(pane)
	if err != nil {
		return nil
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return nil
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil {
		return nil
	}
	return names
}

func (p readyPanePort) OnboardingBlockHint(ctx context.Context) string {
	return p.n.onboardingBlockHint(ctx)
}

// readyExitAdapter keeps the stateful paneStartExit sample progress.
type readyExitAdapter struct {
	e *paneStartExit
	n *Node
}

func (a *readyExitAdapter) Check(ctx context.Context, pane, engine, screenText string) error {
	return a.e.check(ctx, a.n, pane, engine, screenText)
}

// waitReady polls until claude's input box is on screen, accepting the folder-trust dialog on the way. The state
// machine lives in claude.WaitReady; this shell supplies the node timing knobs and adapters.
func (n *Node) waitReady(ctx context.Context, pane string, probe *startProbe) (*host.Agent, error) {
	start, ready := n.claudeWaits()
	timing := claude.NewReadyTiming(start, ready, n.readinessPoll(), claudeGoneWait)
	var rp claude.ReadyProbe
	if probe != nil {
		rp = probe
	}
	exit := &readyExitAdapter{e: &paneStartExit{}, n: n}
	if probe != nil {
		exit.e.file = probe.File()
	}
	return claude.WaitReady(ctx, pane, rp, exit, timing, readyPanePort{n})
}

func lastLines(s string, n int) string { return osproc.LastLines(s, n) }
