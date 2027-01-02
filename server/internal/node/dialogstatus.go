package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// A Claude Code dialog that is not a tool's question can hold its terminal while herdr calls the agent done or idle:
// 2026-11-05, Claude Code 2.1.309's auto mode billing notice ("We're changing auto mode… Enter to continue · Esc to
// cancel") stopped three agents for minutes, listed as "Done, unseen", and messages to them were refused as dialog_open
// (#2553). So the node looks at a resting Claude's screen now and then (paneDialogEvery, in the background: the list
// never waits for a read) and lists one with a dialog at the bottom as blocked, the dialog's first line its reason.

// paneDialogEvery is the normal interval between dialog reads. Tests doctor.Shorten it.
var paneDialogEvery = 5 * time.Second

// dialogOn is the first line of the dialog the pane showed when last read, "" when none (or not read yet). The first
// read comes once the pane has rested paneDialogEvery (a turn that just ended is not read at once), then each read
// older than that starts a new one in the background; a change it finds pushes the list again.
func (n *Node) dialogOn(id, pane string) string {
	return n.pollDialog(id, pane, 0, dialogwire.OSC7501Status{}, true, false)
}

func (n *Node) restingDialogOn(id, pane string, codex bool) string {
	return n.pollDialog(id, pane, 0, dialogwire.OSC7501Status{}, true, codex)
}

// claudeDialogOn reads promptly when a foreground Claude reports blocked. Resting panes without a usable report
// keep their normal interval. Resting reporters still get an occasional read for dialogs that emit no status.
func (n *Node) claudeDialogOn(id string, a host.Agent, resting bool) string {
	if a.OSC7501 != nil && a.OSC7501.Authoritative {
		return n.pollDialog(id, a.PaneID, a.ForegroundPID, *a.OSC7501, resting, false)
	}
	return n.pollDialog(id, a.PaneID, 0, dialogwire.OSC7501Status{}, resting, false)
}

func (n *Node) pollDialog(id, pane string, pid int, report dialogwire.OSC7501Status, resting, codex bool) string {
	return n.listPolicy.PollDialog(id, pane, pid, report, resting, paneDialogEvery, time.Now(), func(p *sessionlist.Dialog) {
		n.readDialogFor(pane, p, codex)
	})
}

func (n *Node) readDialogFor(pane string, p *sessionlist.Dialog, codex bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	before := n.books().Picks().BeforeRead(pane)
	text, err := n.DialogScreen(ctx, pane)
	cancel()
	head := ""
	if err == nil && codex {
		head = codexask.RestingDialogHead(text)
	} else if err == nil {
		n.correctMode(pane, before, text)
		n.seePluginAsk(p.Session(), pane, text) // "Turn on the plugin …?" for this build's plugin (claudeplugin_ask.go)
		if p.Report().State == dialogwire.OSC7501Blocked &&
			(p.Report().Kind == dialogwire.OSC7501Permission || p.Report().Kind == dialogwire.OSC7501Question) {
			if dialog := screen.ParseDialog(text); dialog != nil && len(dialog.Options) > 0 {
				head = dialog.Question
			}
		}
		if head == "" {
			head = screen.DialogHead(text)
		}
	}
	if !codex && err == nil && head == "" && p.Report().State != dialogwire.OSC7501Blocked {
		current := n.listPolicy.Dialog(pane) == p
		if current {
			n.seeTerminalRewind(p.Session(), pane, text, p) // a rewind done in the terminal leaves its prompt in the box
		}
	}
	changed := n.listPolicy.FinishDialog(pane, p, head, err)
	if changed && n.events != nil {
		n.events.Poke(true) // a list rebuild carries it to the hub
	}
}

// forgetDialog drops what a pane's last read showed: keys went into it (the dialog may be gone).
func (n *Node) ForgetDialog(pane string) {
	n.listPolicy.ForgetDialog(pane)
	n.ForgetAllowDialog(pane)
}

// waitsOnUser rechecks whether the host reports the Agent blocked or its terminal shows a wait the list or force-close
// can verify (unaccepted allow, lost first prompt, resting Claude picker #4941, resting Codex hooks/rate-limit #27041,
// or resting Codex composer draft + cxq_ question deadlock #47087).
func (n *Node) waitsOnUser(ctx context.Context, id string) bool {
	return n.forceCloseAllowed(ctx, id, nil)
}

func (n *Node) forceCloseAllowed(ctx context.Context, id string, params json.RawMessage) bool {
	a, ok := n.agent(id)
	if !ok {
		return false
	}
	if a.AgentStatus == proto.StatusBlocked {
		return true
	}
	if n.panes.View().OnAgentsList(id) || n.isDriving(id) {
		return false
	}
	if n.AllowDialog(id) != "" || n.lostFirstPromptDialog(id) {
		return n.dialogShown(ctx, a.PaneID)
	}
	status := a.AgentStatus
	if a.Agent == "codex" && status == proto.StatusWorking && n.codexTurnOverIn(id, time.Now(), nil) {
		status = proto.StatusDone
	}
	if n.codexForceCloseWait(ctx, id, a, status, params) {
		return true
	}
	return restingClaude(a, a.AgentStatus) && n.dialogShown(ctx, a.PaneID)
}

func (n *Node) codexForceCloseWait(ctx context.Context, id string, a host.Agent, status string, params json.RawMessage) bool {
	if !codexask.IsCodexTerminalPane(a.Agent, a.PaneID, host.ParsePane(a.PaneID).Kind == host.Botmux) {
		return false
	}
	hasCodexQID := codexask.HasCodexQuestionParams(params)
	turnWorking, hasOpenAsync := false, false
	if status == proto.StatusIdle || status == proto.StatusDone {
		turnWorking, hasOpenAsync = n.questionBook.TurnState(id, n.identityReader().Path(id))
	}
	hasRef := hasCodexQID || hasOpenAsync
	if !hasRef || status != proto.StatusIdle && status != proto.StatusDone {
		return codexask.RestingPane(host.ParsePane(a.PaneID), status) && n.codexHooksShown(ctx, a.PaneID)
	}
	_, t, err := n.codexPool.Owner(id)
	appWorking := err == nil && t.Status() == proto.StatusWorking
	if turnWorking || appWorking {
		return false
	}
	s, serr := n.composer().Screen(ctx, a.PaneID)
	return codexask.ForceCloseRestingCodex(codexask.NewForceCloseCodexInput(a.Agent, status, false, false, turnWorking, appWorking, serr == nil, s, hasRef))
}

// dialogShown reads the pane now: a forced close must not act on a dialog already gone.
func (n *Node) dialogShown(ctx context.Context, pane string) bool {
	text, err := n.DialogScreen(ctx, pane)
	return err == nil && screen.DialogHead(text) != ""
}

func (n *Node) codexHooksShown(ctx context.Context, pane string) bool {
	text, err := n.DialogScreen(ctx, pane)
	return err == nil && codexask.RestingDialogHead(text) != ""
}

// lostFirstPromptDialog: the first message was kept out by a dialog, even when the host or a transcript in
// progress has since called the Agent working. Other lost-first reasons are not dialogs and stay closed.
func (n *Node) lostFirstPromptDialog(id string) bool {
	p, ok := n.lostFirst.Get(id)
	return ok && (p.Reason() == termflow.LostDialog || p.Reason() == termflow.LostWorkDialog())
}
