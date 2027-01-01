package terminal

import (
	"context"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// close quits any Claude running in the machine's engine (started by Persona or by hand) and closes its pane: herdr
// closes its tab, or in a split tab only its own pane, so the other panes survive; herdr-core ends its terminal.
// Its user-action callers hold the recovery and typing locks, including retire's already-checked turn.
func (n Stops) Close(ctx context.Context, id string, cause proto.StopCause, before func() error) (err error) {
	if err := n.input.switches.Refusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return err
	}
	a, live := n.input.pane.view.Agent(id)
	st, mine := n.local.state.Get(id)
	if refreshed, err := n.reclaim.RefreshBeforeClose(ctx, st.Pane()); err != nil {
		return err
	} else if refreshed {
		a, live = n.input.pane.view.Agent(id)
		st, mine = n.local.state.Get(id)
	}
	if route, routed := sessionexec.RouteFrom(ctx); routed && route.Kind == proto.SessionRouteTerminal &&
		(!live || a.PaneID == "" || a.AgentStatus == proto.StatusOffline || sessionexec.TerminalRouteID(a.PaneID) != route.ID) {
		return sessionexec.RouteUnavailable(route)
	}
	paneGone := false
	if cause == proto.StopUser {
		if err := n.local.sessions.SaveStopCause(ctx, id, proto.StopUser); err != nil {
			return err
		}
		defer n.local.state.Stopped(id, proto.StopUser)
	} else {
		n.local.state.Stopped(id, proto.StopUnknown) // an automatic close that fails grants no recovery
		defer func() {
			if err == nil && !paneGone {
				n.local.state.Stopped(id, cause)
			}
		}()
	}
	if !live {
		if before == nil {
			if handled, err := n.driver.CloseOutsideClaudeCLI(ctx, id); handled {
				return err
			}
		}
		if mine {
			_, err := n.reclaim.AfterExit(ctx, id, st, before)
			if err == nil {
				n.local.grants.RevokeSession(id)
			}
			return err
		}
		return &rpc.Error{Code: "close_not_in_terminal", Message: i18n.T(i18n.From(ctx), "rpc-errors.close_not_in_terminal")}
	}
	h, ref, err := n.input.pane.view.PaneHost(a.PaneID) // a host that cannot close it is not interrupted first
	if err != nil {
		return err
	}
	confirmGone := func() error {
		paneGone = true
		if err := n.reclaim.ConfirmHerdrPaneGone(ctx, id, a.PaneID); err != nil {
			return err
		}
		n.local.grants.RevokeSession(id)
		return nil
	}
	err = n.reclaim.CloseLive(ctx, id, h, ref, a, before)
	if herdr.IsPaneNotFound(err) {
		return confirmGone()
	}
	if err == nil {
		n.local.grants.RevokeSession(id)
	}
	return err
}

// exitAgent is a message that only says to quit: a running agent is stopped as session.stop does (its tab stays with
// the shell, retire.go), and one already stopped is left as it is rather than resumed in a new tab just to quit there.
// It runs inside send's turn for the session, so it does not take the typing lock again as stop does.
func (n Stops) Exit(ctx context.Context, id string) error {
	// Recorded as an exit, not the user's Stop: the session ended (the owner's close-on-end setting, #10355, closes
	// its terminal; a Stop keeps it). Neither permits a supervisor resume.
	if err := n.local.sessions.SaveStopCause(ctx, id, proto.StopExit); err != nil {
		return err
	}
	defer n.local.state.Stopped(id, proto.StopExit)
	a, ok := n.input.pane.view.Agent(id)
	if !ok {
		n.local.grants.RevokeSession(id)
		return nil
	}
	_, err := n.Quit(ctx, id, a.PaneID, nil, nil)
	if err == nil {
		n.local.grants.RevokeSession(id)
	}
	return err
}
