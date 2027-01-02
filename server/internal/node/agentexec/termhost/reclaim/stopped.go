package reclaim

import (
	"context"
	"log"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// AllShells reports whether every program in front of a pane is a shell.
func AllShells(names []string) bool {
	return allShellsForOS(names, runtime.GOOS == "windows")
}

func allShellsForOS(names []string, windows bool) bool {
	for _, name := range names {
		if windows {
			if !termhost.IsWindowsPromptShell(name) {
				return false
			}
			continue
		}
		if !host.ShellProgram(name) {
			return false
		}
	}
	return true
}

// finishedTerminal is a terminal a stopped agent left, as panes.close_finished lists it.
type finishedTerminal struct {
	Pane        string `json:"pane"`
	SessionID   string `json:"session_id"`
	TabID       string `json:"tab_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	Why         string `json:"why,omitempty"` // a kept one: why it was not closed
}

// CloseFinished is the user's "Close finished terminals" (#4754): it closes the terminals stopped agents left — panes
// Persona opened for a session (TabToken, or the node's record on Orca: Owner) with no agent in them
// and only shells in front, looked at again now — only those in only (comma-separated pane ids, what the user
// confirmed) when given. preview lists them and closes nothing. Nothing calls it on a timer.
func (n Flow) CloseFinished(ctx context.Context, only string, preview bool) ([]finishedTerminal, []finishedTerminal) {
	want := map[string]bool{}
	for _, p := range strings.Split(only, ",") {
		if p = strings.TrimSpace(p); p != "" {
			want[p] = true
		}
	}
	var cands []finishedPane
	n.mu.Lock()
	v := n.panes.View()
	inUse := map[string]bool{}
	for _, a := range v.Agents() {
		inUse[a.PaneID] = true
	}
	for _, h := range n.hosts.All() {
		l, _ := v.LayoutOf(h.Kind())
		for p := range l.Panes() {
			id := n.book.Owner(n.state, v, p)
			if p.PaneID == "" || !nodeclient.ValidSessionID(id) || p.Agent != "" || inUse[p.PaneID] || len(want) > 0 && !want[p.PaneID] {
				continue
			}
			cands = append(cands, finishedPane{p, h, id})
		}
	}
	n.mu.Unlock()
	closed, kept := []finishedTerminal{}, []finishedTerminal{}
	for _, c := range cands {
		func() {
			t := finishedTerminal{Pane: c.p.PaneID, SessionID: c.id, TabID: c.p.TabID, WorkspaceID: c.p.WorkspaceID}
			if !preview {
				release := n.directory.Recovery().Take(t.SessionID)
				defer release()
			}
			st, _ := n.state.Get(t.SessionID)
			if h, ok := c.h.(orcaTerminal); ok && st.OrcaTerminal() != nil {
				var closedOrVerified bool
				var err error
				if preview {
					target, _, checkErr := n.orcaStoppedTarget(ctx, h, t.SessionID, t.Pane, st)
					closedOrVerified, err = target.Handle != "", checkErr
				} else {
					unlock := n.directory.Writes().Take(t.SessionID)
					defer unlock()
					closedOrVerified, err = n.closeStoppedOrca(ctx, h, t.SessionID, t.Pane, st, func() error {
						return n.sessions.SaveStopCause(ctx, t.SessionID, proto.StopUser)
					})
				}
				if closedOrVerified {
					closed = append(closed, t)
					return
				}
				if err == nil {
					err = orca.TerminalChangedRefusal()
				}
				t.Why = err.Error()
				kept = append(kept, t)
				return
			}
			org, ok2 := c.h.(host.Organizer)
			if !ok2 {
				t.Why = "this engine cannot close it from here"
				kept = append(kept, t)
				return
			}
			ref := n.hosts.Ref(c.p.PaneID)
			var idle bool
			switch h := c.h.(type) {
			case restingShell:
				rest, err := h.PaneShellAtRest(ctx, ref)
				idle = err == nil && rest
			case host.ForegroundNamer:
				names, err := h.PaneForeground(ctx, ref)
				idle = err == nil && len(names) > 0 && AllShells(names)
			default:
				t.Why = "this engine cannot close it from here"
				kept = append(kept, t)
				return
			}
			if !idle {
				t.Why = "something runs in it" // the user is using it
				kept = append(kept, t)
				return
			}
			if !preview {
				if err := n.sessions.SaveStopCause(ctx, t.SessionID, proto.StopUser); err != nil {
					t.Why = err.Error()
					kept = append(kept, t)
					return
				}
				defer n.state.Stopped(t.SessionID, proto.StopUser)
				if err := org.Close(ctx, ref, c.p.WorkspaceID, c.p.TabID); err != nil {
					t.Why = err.Error()
					kept = append(kept, t)
					return
				}
				log.Printf("finished terminal %s (session %s): closed by the user", c.p.PaneID, t.SessionID)
			}
			closed = append(closed, t)
		}()
	}
	if !preview && len(closed) > 0 {
		_ = n.inventory.RefreshHostInventory(ctx, false)
		n.announce.NotifySessions()
	}
	return closed, kept
}
