package reclaim

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// samePaneDir reports whether a pane's directory matches the session's recorded directory, allowing symlink spellings
// (such as /var vs /private/var on macOS) and Windows drive/case/separator spellings to agree without relaxing distinct directories.
func samePaneDir(pane, cwd string) bool {
	return samePaneDirForOS(pane, cwd, runtime.GOOS == "windows")
}

func samePaneDirForOS(pane, cwd string, windows bool) bool {
	if pane == "" || cwd == "" {
		return false
	}
	if windows {
		cleanWin := func(p string) string {
			p = strings.ReplaceAll(p, `\`, "/")
			p = path.Clean(p)
			if len(p) > 3 {
				p = strings.TrimRight(p, "/")
			}
			return p
		}
		if strings.EqualFold(cleanWin(pane), cleanWin(cwd)) {
			return true
		}
	}
	cleanPane, cleanCwd := filepath.Clean(pane), filepath.Clean(cwd)
	return cleanPane == cleanCwd || localpath.ResolveExisting(cleanPane, filepath.EvalSymlinks) == localpath.ResolveExisting(cleanCwd, filepath.EvalSymlinks)
}

type herdrTerminal interface {
	host.Host
	Target(context.Context, string) (classic.Route, error)
	PaneShellAtRest(context.Context, host.PaneRef) (bool, error)
	PaneProcesses(context.Context, host.PaneRef) ([]int, error)
}

// CloseExited takes the write reservation under the caller's recovery reservation.
func (n Flow) CloseExited(ctx context.Context, id string, before func() error) (bool, error) {
	if !nodeclient.ValidSessionID(id) {
		return false, fmt.Errorf("invalid session id %q", id)
	}
	if err := n.switches.Refusal(id); err != nil {
		return false, err
	}
	unlock := n.directory.Writes().Take(id)
	defer unlock()
	if before != nil {
		if err := before(); err != nil {
			return false, err
		}
	}
	if _, running := n.panes.View().AgentOK(id); running {
		return false, n.sessions.Refusal("not_retirable", "the agent is running again")
	}
	st, mine := n.state.Get(id)
	if !mine {
		return false, nil // not Persona's: never closed
	}
	return n.AfterExit(ctx, id, st, before)
}

// AfterExit finishes an explicit Close or after-exit retire whose Agent exited before lookup.
// Its caller holds the session's recovery and typing locks. It returns closed true when it closed the kept terminal
// (or confirmed it vanished during close).
func (n Flow) AfterExit(ctx context.Context, id string, st record.View, beforeClose func() error) (bool, error) {
	pane := st.Pane()
	if pane == "" {
		if p, ok := n.KeptPane(id); ok {
			pane = p.PaneID // A discovery hint, never authority to close it.
		}
	}
	if pane == "" {
		return false, nil // Preserve idempotent Close for older state with no terminal identity.
	}
	kind := host.ParsePane(pane).Kind
	if kind != host.Orca && kind != host.Herdr {
		return false, nil
	}
	h, ref := n.hosts.Pane(pane)
	if h == nil {
		return false, fmt.Errorf("no %s host on this machine", ref.Kind)
	}
	unsupported := func() error {
		return host.Mark(orca.CodedError("unsupported", fmt.Sprintf("%v: %s cannot do this", host.ErrUnsupported, h.Kind()), map[string]string{"reason": "engine_unsupported", "engine": h.Kind()}), host.ErrUnsupported)
	}
	if kind == host.Orca {
		o, ok := h.(orcaTerminal)
		if !ok {
			return false, unsupported()
		}
		return n.closeStoppedOrca(ctx, o, id, ref.String(), st, beforeClose)
	}
	hh, ok := h.(herdrTerminal)
	if !ok {
		return false, unsupported()
	}
	target, err := hh.Target(ctx, ref.ID)
	if err != nil {
		return false, err
	}
	busy := orca.TerminalChangedRefusal
	// closeIt closes just this pane (herdr removes its parent tab only if it becomes empty), after quitting the agent in
	// it when quit. When herdr refuses because this pane is the workspace's only tab, it falls back to workspace.close,
	// matching classic.Host.Close. Snapshot checks and close are separate calls, not an atomic engine claim.
	closeIt := func(quit, saveTail bool, workspace string) (bool, error) {
		if saveTail {
			if err := SaveTerminalTail(ctx, hh, ref, id, n.dir, localpath.WriteAtomic); err != nil {
				if herdr.IsPaneNotFound(err) {
					return n.herdrPaneGone(ctx, id, pane)
				}
				return false, err
			}
		}
		if quit {
			driver := termhost.NewPaneDriver(hh, ref)
			if err := driver.Quit(ctx, beforeClose); err != nil {
				if herdr.IsPaneNotFound(err) {
					return n.herdrPaneGone(ctx, id, pane)
				}
				return false, err
			}
		}
		if beforeClose != nil {
			if err := beforeClose(); err != nil {
				return false, err
			}
		}
		err := target.Client().PaneClose(ctx, target.PaneID())
		if classic.IsLastTabCloseError(err) && workspace != "" {
			_, wsID := herdr.SplitID(workspace)
			if wsID != "" {
				err = target.Client().WorkspaceClose(ctx, wsID)
			}
		}
		if herdr.IsPaneNotFound(err) || herdr.IsNotFound(err) {
			return n.herdrPaneGone(ctx, id, pane)
		}
		if err != nil {
			return false, err
		}
		n.forgetFinishedPane(pane)
		return true, nil
	}
	// occupied: the pane holds something else now (close_occupant.go, #22965): said, and closed only on confirmation.
	occupied := func(look keptPaneLook) (bool, error) {
		quit, gone, err := n.confirmOccupiedHerdrPane(ctx, hh, target, id, pane, st, look)
		if err != nil {
			return false, err
		}
		if gone {
			return false, nil // the target server confirms the pane is gone, as below
		}
		return closeIt(quit, false, look.pane.WorkspaceID)
	}
	before, err := n.lookKeptHerdrPane(ctx, hh, target, id, pane, st)
	if err != nil || !before.present {
		return false, err
	}
	if before.same(id) {
		// This very conversation still runs there (its process's session file says so): the user's Stop and Close
		// of it closes it as a running Agent's does.
		return closeIt(true, true, before.pane.WorkspaceID)
	}
	if before.foreign {
		return occupied(before)
	}
	rest, err := hh.PaneShellAtRest(ctx, ref)
	if herdr.IsPaneNotFound(err) {
		return n.herdrPaneGone(ctx, id, pane)
	}
	if err != nil {
		return false, err
	}
	if !rest {
		return occupied(before) // the Agent's own shell runs something now
	}
	after, err := n.lookKeptHerdrPane(ctx, hh, target, id, pane, st)
	if err != nil || !after.present {
		return false, err
	}
	if after.foreign || after.pane.TabID != before.pane.TabID || after.pane.WorkspaceID != before.pane.WorkspaceID ||
		cmp.Or(after.pane.ForegroundCwd, after.pane.Cwd) != cmp.Or(before.pane.ForegroundCwd, before.pane.Cwd) {
		return false, busy()
	}
	return closeIt(false, true, after.pane.WorkspaceID)
}

func (n Flow) forgetFinishedPane(pane string) {
	n.mu.Lock()
	delete(n.book.finishedSince, pane)
	delete(n.book.herdrTabMarks, pane)
	delete(n.book.herdrWorktreeMarks, pane)
	n.mu.Unlock()
}

// ConfirmHerdrPaneGone reconciles pane_not_found against current discovery for moved or reused panes.
func (n Flow) ConfirmHerdrPaneGone(ctx context.Context, id, pane string) error {
	return sessionexec.ConfirmPaneGone(ctx, id, pane, n.inventory.RefreshPaneStrict,
		func(s string) bool { _, running := n.panes.View().AgentOK(s); return running },
		func(p string) bool {
			l, _ := n.panes.View().LayoutOf(host.ParsePane(p).Kind)
			for row := range l.Panes() {
				if row.PaneID == p {
					return true
				}
			}
			return false
		}, orca.TerminalChangedRefusal)
}
