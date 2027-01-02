package modelpool

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func (n TerminalEdits) DropPermission(id, mode string) bool {
	pick := n.picks.Permission(id)
	if pick.mode == "" {
		return false
	}
	n.picks.setPermission(id, terminalPermission{})
	if !pick.failed {
		reason := proto.ModeRestartReasonReplaced
		if current, _ := n.modes.ModesOf(id); current == mode {
			reason = proto.ModeRestartReasonCancelled
		}
		n.modes.ReportModeRestart(id, pick.mode, proto.ModeRestartDropped, reason)
	}
	n.gate.NotifySoon()
	return true
}

// A screen can already be asking a question before either the host status or
// a hook catches up. Inspect it before even probing a plain-text input box.
func (n TerminalEdits) terminalDialog(ctx context.Context, id, pane string) (bool, error) {
	if n.gate.AwaitingInput(id) {
		return true, nil
	}
	text, err := n.panes.ReadPane(ctx, pane, "visible", 60)
	if err != nil {
		if terminalPaneGone(err) {
			return false, n.modes.NoPaneForModes(id)
		}
		return false, err
	}
	// The phrase-only predicate also matches a working session whose transcript
	// merely quotes the trust wording. A live shift+tab must not be refused on
	// that: require the rendered grant choice with a locatable cursor (the same
	// evidence TrustKeys uses to answer the dialog) before calling this a real
	// trust prompt. Startup dialog matching keeps the broader TrustDialogShown
	// predicate in the start-dialog table, where a half-drawn frame is polled.
	if claude.TrustKeys(text) != nil {
		return false, termflow.DialogRefusal(text) // startup, not an existing Agent awaiting approval
	}
	return n.gate.AwaitingInput(id) || screen.Choosing(text) || screen.ParseDialog(text) != nil, nil
}

// DeferTerminalMode runs after the original authorization, bypass and stopped
// session checks, under both input locks. Shift+Tab can change the footer even
// during a turn, but must never reach a question or a permission request.
func (n TerminalEdits) DeferTerminalMode(ctx context.Context, id, pane, mode string, cancelled bool) (string, error) {
	a, live := n.panes.Agent(id)
	if !live || !n.gate.ModelQueuePane(id, pane, a.Agent) {
		return "", nil
	}
	if a.PaneID != pane {
		return "", n.modes.NoPaneForModes(id)
	}
	if err := n.gate.AgentsListRefusal(id); err != nil {
		return "", err
	}
	if n.DropPermission(id, mode) || cancelled {
		if current, _ := n.modes.ModesOf(id); current == mode {
			return "now", nil
		}
	}
	if a.AgentStatus != proto.StatusBlocked {
		if held, err := n.terminalDialog(ctx, id, pane); err != nil || !held {
			return "", err
		}
	}
	pid, start := n.panes.AgentProcess(id)
	if mode == proto.ModeBypass && pid <= 0 {
		return "", ErrRestartProcessUnknown
	}
	n.picks.setPermission(id, terminalPermission{mode: mode, pane: pane, pid: pid, start: start, at: time.Now()})
	return "queued", nil
}

// A message must not run with the previous permissions after a requested
// reduction failed or could not be confirmed. The caller retains its draft.
func (n TerminalEdits) PermissionBarrier(ctx context.Context, id string) error {
	pick := n.picks.Permission(id)
	if pick.mode == "" || pick.mode == proto.ModeBypass {
		return nil
	}
	if !pick.failed && n.gate.AwaitingInput(id) {
		return sessionexec.Refusal(screen.DialogOpen, i18n.T(i18n.From(ctx), "rpc-errors.dialog_open"), nil)
	}
	return sessionexec.Refusal(proto.CodeModesTUIFailed, i18n.T(i18n.From(ctx), "rpc-errors.modes_tui_failed"), struct {
		Retryable bool `json:"retryable"`
	}{!pick.failed})
}

func (n TerminalEdits) ProjectPermission(s *proto.Session) {
	id := s.SessionID
	pick := n.picks.Permission(id)
	if pick.mode == "" {
		return
	}
	s.SetPendingPermission(pick.mode, pick.failed)
	if s.Starting {
		return
	}
	if pick.failed {
		if s.PaneID == pick.pane && s.Status != proto.StatusOffline && n.sameTerminalProcess(id, pick.pid, pick.start) {
			return
		}
	} else if s.Status == proto.StatusBlocked && time.Since(pick.at) <= switchflow.RestartMaxAge {
		return
	}
	if n.exec == nil {
		return
	}
	unlock, ok := n.exec.Writes().TryTake(id)
	if !ok {
		return
	}
	go func() {
		defer unlock()
		ctx, cancel := context.WithTimeout(context.Background(), switchflow.ProbeWait)
		defer cancel()
		defer n.picks.input.Take(id)()
		n.applyTerminalPermission(ctx, id)
	}()
}

// applyTerminalPermission is called under Writes and modesInput, including
// before the first message after approval. Always look up the latest pick.
func (n TerminalEdits) applyTerminalPermission(ctx context.Context, id string) {
	share := n.picks
	pick := share.Permission(id)
	if pick.mode == "" || n.switches.UnderWay(id) {
		return
	}
	if pick.failed {
		if !n.sameTerminalProcess(id, pick.pid, pick.start) || !n.EffortPaneStillLive(ctx, id, pick.pane) {
			share.setPermission(id, terminalPermission{})
			n.gate.NotifySoon()
		}
		return
	}
	settle := func(outcome, reason string) {
		if outcome == proto.ModeRestartFailed {
			pick.failed = true
			share.setPermission(id, pick)
		} else {
			share.setPermission(id, terminalPermission{})
		}
		n.modes.ReportModeRestart(id, pick.mode, outcome, reason)
		n.gate.NotifySoon()
	}
	if time.Since(pick.at) > switchflow.RestartMaxAge {
		settle(proto.ModeRestartDropped, proto.ModeRestartReasonExpired)
		return
	}
	a, err := n.RefreshAgent(ctx, id, pick.pane)
	if err == ErrQueuedModelGone || pick.pid > 0 && !n.panes.ProcessAlive(pick.pid, pick.start) {
		settle(proto.ModeRestartDropped, proto.ModeRestartReasonProcessExited)
		return
	}
	if err != nil || a.AgentStatus == proto.StatusBlocked || n.gate.AwaitingInput(id) || n.gate.AgentsListRefusal(id) != nil {
		return
	}
	if pid, start := n.panes.AgentProcess(id); pick.pid > 0 && (pick.pid != pid || pick.start != "" && start != "" && pick.start != start) {
		settle(proto.ModeRestartDropped, proto.ModeRestartReasonProcessReplaced)
		return
	}
	guest := n.gate.IsGuest(id)
	if guest || n.gate.IsDispatchReadonly(id) || !n.gate.ModelQueuePane(id, a.PaneID, a.Agent) || pick.mode == proto.ModeBypass && n.modes.NeedsRestart(id, pick.mode) {
		settle(proto.ModeRestartFailed, "")
		return
	}
	prev, _ := n.modes.ModesOf(id)
	defer n.modes.DriveModes(id)()
	changed, err := n.modes.TuiSetMode(ctx, id, pick.pane, pick.mode)
	if err != nil {
		if !changed && editErrorCode(err) == screen.DialogOpen {
			return
		}
		n.panes.Logf("session %s: queued permission change failed: %v", id, err)
		settle(proto.ModeRestartFailed, "")
		return
	}
	n.records.PreservePlanThen(id, prev, pick.mode)
	n.modes.NoteModes(id, pick.mode, "")
	n.modes.FollowResumeMode(id, pick.mode)
	settle(proto.ModeRestartDone, "")
}
