package modelpool

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// paneDialogRefusal is the dialog_open refusal for a change pane's agent is blocked from: the dialog's first line when
// the screen shows one, the bare refusal when it cannot be read. Nothing was pressed.
func (n TerminalEdits) paneDialogRefusal(ctx context.Context, pane string) error {
	if s, err := n.panes.ReadPane(ctx, pane, "visible", 60); err == nil && screen.DialogHead(screen.Plain(s)) != "" {
		return termflow.DialogRefusal(screen.Plain(s))
	}
	return sessionexec.Refusal(screen.DialogOpen, termflow.DialogMessage, nil)
}

// SetTerminalEffort runs under the input locks also used by the queued worker.
func (n TerminalEdits) SetTerminalEffort(ctx context.Context, id, pane, effort string, pending *bool, queuedModel bool) error {
	a, live := n.panes.Agent(id)
	if live && a.Agent == "claude" && pending != nil {
		h, _, err := n.panes.PaneHost(pane)
		if err != nil {
			return err
		}
		if err := n.panes.RefreshHost(ctx, h); err != nil {
			return err
		}
		a, live = n.panes.Agent(id)
		if !live || a.Agent != "claude" || a.PaneID != pane {
			return n.modes.NoPaneForModes(id)
		}
		share := n.picks
		if q := n.switches.QueuedModel(id); q != nil && n.activeOn(q, id, pane) {
			if err := n.validateTerminalEffort(ctx, id, q.Model, effort); err != nil {
				return err
			}
			next := *q
			next.Effort, next.At = effort, time.Now().UTC()
			n.switches.QueueModel(id, &next)
			share.SetEffortChange(id, effortChange{})
			*pending = true
			return nil
		}
		if change := share.EffortChange(id); change.target != "" {
			if _, current := n.modes.ModesOf(id); current == effort {
				share.SetEffortChange(id, effortChange{})
				return nil
			}
		}
		if err := n.validateTerminalEffort(ctx, id, "", effort); err != nil {
			return err
		}
		wait := !ModelAtRest(a.AgentStatus) || n.switches.UnderWay(id)
		if !wait {
			wait, err = n.terminalDialog(ctx, id, pane)
			if err != nil {
				return err
			}
		}
		if wait {
			pid, start := n.panes.AgentProcess(id)
			share.SetEffortChange(id, effortChange{target: effort, pane: pane, pid: pid, start: start})
			*pending = true
			return nil
		}
		share.SetEffortChange(id, effortChange{})
	} else if live && a.AgentStatus == proto.StatusBlocked {
		if queuedModel {
			return n.busy() // a queued pick waits for the dialog to go
		}
		// Blocked is a dialog on the screen, not a turn: say so (a picker left open is closed, and the change goes on),
		// rather than call the agent working while sends to it are refused for the dialog.
		if closed, err := n.models.StrayPicker(ctx, pane); err != nil {
			return err
		} else if !closed {
			return n.paneDialogRefusal(ctx, pane)
		}
	} else if live && a.AgentStatus == proto.StatusWorking {
		if queuedModel {
			return n.busy()
		}
		return fmt.Errorf("Agent 正在工作，这一轮结束后再改思考强度")
	}

	if n.gate.AwaitingInput(id) {
		return n.busy()
	}
	if err := n.models.DriveEffort(ctx, id, pane, effort); err != nil {
		return err
	}
	share := n.picks
	if live && a.Agent == "claude" && a.PaneID == pane {
		share.confirmTerminalEffort(id, pane, effort)
		if n.records != nil {
			n.records.ConfirmModelEffort(id, effort)
		}
		n.gate.NotifyEffortChange(true)
	} else {
		n.modes.NoteModes(id, "", effort)
		share.SetEffortChange(id, effortChange{})
	}
	return nil
}

// Held sends use the cached pane when present, and verify a disappearance before lifting the barrier.
func (n TerminalEdits) EffortPaneStillLive(ctx context.Context, id, pane string) bool {
	if a, ok := n.panes.Agent(id); ok && a.Agent == "claude" && a.PaneID == pane {
		return true
	}
	h, _, err := n.panes.PaneHost(pane)
	if err != nil {
		return false
	}
	if err := n.panes.RefreshHost(ctx, h); err != nil {
		return true // the host could not confirm that the pane went away
	}
	a, live := n.panes.Agent(id)
	return live && a.Agent == "claude" && a.PaneID == pane
}

func (n TerminalEdits) WakeEffortChange(s *proto.Session) {
	if s.PendingEffort != nil && !s.Starting && (s.PaneID == "" ||
		!s.EffortChangeFailed && ModelAtRest(s.Status)) {
		go n.TryEffortChange(s.SessionID)
	}
}

func (n TerminalEdits) TryEffortChange(id string) {
	if n.exec == nil {
		return
	}
	unlock, ok := n.exec.Writes().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	unlockEffort, ok := n.picks.input.TryTake(id)
	if !ok {
		return
	}
	defer unlockEffort()
	ctx, cancel := context.WithTimeout(context.Background(), switchflow.ProbeWait)
	defer cancel()
	n.ApplyTerminalEffort(ctx, id)
}

func (n TerminalEdits) ApplyTerminalEffort(ctx context.Context, id string) {
	share := n.picks
	change := share.EffortChange(id)
	if change.target == "" || n.switches.InFlight(id) {
		return
	}
	h, _, err := n.panes.PaneHost(change.pane)
	if err != nil {
		share.SetEffortChange(id, effortChange{})
		n.gate.NotifyEffortChange(false)
		return
	}
	if err := n.panes.RefreshHost(ctx, h); err != nil {
		return // a failed refresh is not evidence that the turn ended
	}
	a, live := n.panes.Agent(id)
	switch {
	case !live || a.PaneID != change.pane || a.Agent != "claude" || !n.sameTerminalProcess(id, change.pid, change.start):
		share.SetEffortChange(id, effortChange{})
		n.gate.NotifyEffortChange(false)
		return
	case change.failed || !ModelAtRest(a.AgentStatus) || n.gate.AwaitingInput(id) || n.gate.AgentsListRefusal(id) != nil:
		return
	default:
		err = n.models.CheckEffortPane(ctx, change.pane)
		if err == nil {
			err = n.validateTerminalEffort(ctx, id, "", change.target)
		}
		if err == nil {
			err = n.SetTerminalEffort(ctx, id, change.pane, change.target, nil, true)
		}
		if editErrorCode(err) == screen.DialogOpen || editErrorCode(err) == "agent_busy" {
			return
		}
	}
	if err != nil {
		n.panes.Logf("session %s: queued effort change failed: %v", id, err)
		change.failed = true
		share.SetEffortChange(id, change)
	}
	n.gate.NotifyEffortChange(false)
}

// The target model (not the one still running) determines the permitted levels.
// A CLI without a catalog is checked against the picker it actually opens.
func (n TerminalEdits) validateTerminalEffort(ctx context.Context, id, model, effort string) error {
	if effort == "" {
		return nil
	}
	unsupported := func(runtime string, levels []string) error {
		return sessionexec.Refusal("bad_request", i18n.T(i18n.From(ctx), "assistant-execution.refusal_effort_unsupported", i18n.Args{
			"runtime": runtime, "effort": effort, "supported": strings.Join(levels, ", "),
		}), nil)
	}
	if pid, _ := n.panes.AgentProcess(id); pid > 0 {
		const key = "CLAUDE_CODE_EFFORT_LEVEL"
		if forced := n.models.ProcessEffort(pid); forced != "" && forced != effort {
			if !slices.Contains(proto.EffortLevels, forced) {
				return unsupported(key, nil)
			}
			return unsupported(key, []string{forced})
		}
	}
	var launcher string
	if model == "" {
		launcher, model = n.models.CurrentModel(id)
	} else {
		st, _ := n.records.Get(id)
		launcher = st.Launcher()
	}
	launcher = cmp.Or(launcher, "claude")
	trim := func(id string) string { return strings.TrimSuffix(id, "[1m]") }
	model = trim(n.models.ModelArg(launcher, model))
	missing := func(levels []string) bool {
		return effort != EffortAuto && len(levels) != 0 && !slices.Contains(levels, effort)
	}
	if l, ok := n.models.ManagedLauncher(launcher); ok {
		model = cmp.Or(model, trim(l.Model))
		for _, m := range l.Models {
			if trim(m.ID) == model && (m.NoEffort || missing(m.Efforts)) {
				return unsupported(model, m.Efforts)
			}
		}
	}
	// Claude Code 2.1.347 lists and acknowledges xhigh on Sonnet 4.6 but
	// actually sends high. Neither an empty catalog nor that acknowledgement
	// establishes support. Check the resolved id as well as literal picks.
	checkCLI := func(id string) error {
		if effort == EffortAuto {
			return nil
		}
		switch trim(id) {
		case "claude-sonnet-4-6", "claude-opus-4-6":
			if effort == "xhigh" {
				return unsupported(model, []string{"low", "medium", "high", "max"})
			}
		case "claude-opus-4-5":
			if effort == "xhigh" || effort == "max" {
				return unsupported(model, []string{"low", "medium", "high"})
			}
		case "claude-haiku-4-5":
			return unsupported(model, nil)
		}
		return nil
	}
	if err := checkCLI(model); err != nil {
		return err
	}
	// Never launch a catalog probe while holding the terminal input lock.
	if catalog, ok := n.models.CachedModels(launcher); ok && model != "" {
		for _, m := range catalog.Models {
			if trim(m.ID) != model && trim(m.Resolved) != model {
				continue
			}
			if err := checkCLI(m.Resolved); err != nil {
				return err
			}
			if missing(m.Efforts) {
				return unsupported(model, m.Efforts)
			}
		}
	}
	return nil
}

// EffortBarrier protects sends that opted into waiting for a confirmed effort.
func (n TerminalEdits) EffortBarrier(ctx context.Context, id string) error {
	change := n.picks.EffortChange(id)
	if change.target == "" {
		return nil
	}
	if n.EffortPaneStillLive(ctx, id, change.pane) {
		return sessionexec.Refusal(proto.CodeEffortChangePending, i18n.T(i18n.Default, "rpc-errors.effort_change_pending"), struct {
			Effort string `json:"effort"`
		}{change.target})
	}
	n.picks.SetEffortChange(id, effortChange{})
	n.gate.NotifySoon()
	return nil
}
