package node

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (n *Node) ClearDriver(engine string) (startflow.ClearOwner[modelswitch.Execution], bool) {
	driver, ok := n.cli(engine).(startflow.ClearOwner[modelswitch.Execution])
	return driver, ok
}
func (n *Node) ForgetSettings(id string) {
	n.mu.Lock()
	n.settings.Delete(id)
	n.mu.Unlock()
	n.ultracodeBook.Forget(id)
}

// ---- Claude Code ----

func (c claudeCLI) ClearBusy(id string, _ host.Agent) bool {
	n := c.n
	return n.backgroundWork(id) != "" || n.questionBook.HasOutsideAsk(id)
}

func (c claudeCLI) PrepareClear(ctx context.Context, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) error {
	n := c.n
	p.Settings().Cwd = n.switchCwd(p.ID(), site.Agent())
	r := n.resumeWith(p.ID(), inputwire.SendOptions{})
	p.Settings().Mode, p.Settings().Effort = r.mode, cmp.Or(r.effort, p.Previous().ModelEffort())
	p.Execution().ConfigDir = r.execution.ConfigDir
	_, _, err := n.checkSwitchLauncher(ctx, p.ID(), p.Launcher(), p.Execution().Model)
	if p.Execution().ConfigDir != "" {
		if pinErr := n.checkPinnedClaudeProfile(ctx, p.Launcher(), p.Execution().ConfigDir); pinErr != nil {
			return sessionexec.Refusal(proto.CodeSwitchConfigDir, pinErr.Error(), nil)
		}
		var coded *rpc.Error
		if errors.As(err, &coded) && coded.Code == proto.CodeSwitchConfigDir {
			err = n.checkSwitchConfigDir(p.ID(), p.Launcher(), p.Execution().ConfigDir, true)
		}
	}
	if err != nil {
		return switchflow.AsSwitchError(err, startflow.ClearUnsupported)
	}
	if err := validModes(p.Settings().Mode, p.Settings().Effort); err != nil {
		return startflow.ClearUnsupported(err.Error())
	}
	if m := n.metaOf(p.ID()).Tail(); m.TitleManual && p.Settings().Title == "" {
		p.Settings().Title = m.Title
	}
	return nil
}

func (c claudeCLI) CheckComposer(ctx context.Context, site switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution]) error {
	if err := c.n.terminalInput().Check(ctx, site.Agent().PaneID, c.n.cli(c.n.switching().EngineOf(site.Agent())), inputwire.SendOptions{ReadBox: true}); err != nil {
		return err
	}
	return nil
}

func (c claudeCLI) ReleaseForClear(site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) string {
	n := c.n
	n.mu.Lock()
	n.panes.ClearPane(readonlyreport.NewPaneGrants(&n.reportGrants), site.Agent().PaneID, p.ID())
	mark := n.terminals.Owner(n.state, n.panes.View(), site.Agent())
	n.mu.Unlock()
	return mark
}

func (c claudeCLI) OpenEmpty(ctx context.Context, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) (*proto.Session, error) {
	p.Settings().FreshID = wireids.SessionID(newUUID())
	return c.n.startOnce(ctx, p.Settings().Cwd, p.Launcher(), "", "", site.Agent().WorkspaceID, p.Settings().Mode, p.Settings().Effort, "", string(p.Settings().FreshID), p.Engine(), modelExecution{Execution: *p.Execution()})
}

func (c claudeCLI) RestoreClear(ctx context.Context, terminal *switchflow.Terminal, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) error {
	start, cancel := terminal.Starting(ctx, p.Settings().Cwd)
	defer cancel()
	_, err := c.n.startOnce(start, p.Settings().Cwd, p.Launcher(), "", p.ID(), site.Agent().WorkspaceID, p.Settings().Mode, p.Settings().Effort, "", "", p.Engine(), modelExecution{Execution: *p.Execution()})
	c.n.state.UndoEngineSwitch(p.Before(), p.Previous().Launcher() != "", startflow.RetryStartFrom(ctx))
	return err
}

func (c claudeCLI) ClearOldIdentity(_ switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution], _ string) {
}

func (c claudeCLI) FinishSameID(_ switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution]) {
}

func (c claudeCLI) WithdrawExclusions(_ switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution]) {
}

// ---- Codex ----

func (c codexCLI) ClearBusy(id string, current host.Agent) bool {
	n := c.n
	_, t, err := n.codexPool.Owner(id)
	return err == nil && t.Turn() != "" || n.questionBook.HasApproval(id) || n.questionBook.HasBlockingAsk(id, n.identityReader().Path(id))
}

func (c codexCLI) PrepareClear(ctx context.Context, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) error {
	n := c.n
	p.Settings().Cwd = cmp.Or(p.Previous().Cwd(), c.Folder(p.ID(), site.Agent()), site.Agent().ForegroundCwd, site.Agent().Cwd)
	p.Settings().Mode = n.codexPermissionMode(p.ID())
	p.Execution().Effort = p.Previous().ModelEffort()
	if !codexask.IsWaitID(p.ID()) {
		codexPath := n.identityReader().Path(p.ID())
		if codexPath == "" {
			return startflow.ClearUnsupported("the original Codex thread could not be located for recovery")
		}
		n.forgetMeta(codexPath)
		m := n.metaOf(p.ID()).Tail()
		rolloutModel := m.Model
		if m.Speed.Model != "" && !m.Speed.At.Before(m.ModelAt) {
			rolloutModel = m.Speed.Model
		}
		if rolloutModel != "" {
			p.Execution().Model = rolloutModel
		}
		if m.Effort != "" {
			p.Execution().Effort = m.Effort
		}
		if p.Settings().Mode == "" && m.Mode == "never" && m.Sandbox == "danger-full-access" {
			p.Settings().Mode = proto.ModeBypass
		}
		var pendingModel, pendingEffort, threadModel, threadEffort string
		var levels []string
		haveLevels := false
		if co, t, err := n.codexPool.Owner(p.ID()); err == nil {
			// Clearing starts a new thread, so carry forward the next turn's settings.
			pendingModel, pendingEffort = n.codexPool.PendingSettings(p.ID(), co, t, nil).Values()
			threadModel, threadEffort = t.Model(), t.Effort()
			levels = co.Efforts(cmp.Or(pendingModel, t.Model(), p.Execution().Model))
			haveLevels = true
		} else if p.Execution().Model != "" {
			if entry, listed := codexterminal.ModelEffortsIn(codexmodel.HomeOf(codexPath), p.Execution().Model); listed {
				levels, haveLevels = entry.Levels, true
			}
		}
		newModel, newEffort, resetFingerprint := codex.ClearModelEffort(
			p.Execution().Model, p.Execution().Effort, pendingModel, pendingEffort,
			threadModel, threadEffort, p.Previous().Model(), levels, haveLevels)
		p.Execution().Model, p.Execution().Effort = newModel, newEffort
		if resetFingerprint {
			p.Execution().Fingerprint = ""
		}
		if p.Settings().Title == "" && m.TitleManual {
			p.Settings().Title = m.Title
		}
	}
	if err := n.cli(p.Engine()).(switchflow.Target).CheckLauncher(ctx, p.Launcher(), p.Execution().Model); err != nil {
		return switchflow.AsSwitchError(err, startflow.ClearUnsupported)
	}
	if argv, _ := n.codexCommands().Launcher(ctx, p.Launcher()); !codexask.IsWaitID(p.ID()) {
		if _, err := n.reportLaunch().CodexArgs(p.Launcher(), argv, p.Settings().Mode); err != nil {
			return startflow.ClearUnsupported(err.Error())
		}
	}
	return nil
}

func (c codexCLI) CheckComposer(ctx context.Context, site switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution]) error {
	// Reading the screen here does not dismiss a pager or a pending question.
	s, err := c.n.composer().Screen(ctx, site.Agent().PaneID)
	if err != nil {
		return termflow.UnreadBoxRefusal()
	}
	if s.View != screen.CodexComposer {
		return sessionexec.Refusal(screen.DialogOpen, "the Codex composer is not available", nil)
	}
	if s.Draft != "" {
		return sessionexec.Refusal(screen.InputDraft, codexask.DraftMessage(s.Draft), nil)
	}
	return nil
}

func (c codexCLI) ReleaseForClear(site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) string {
	n := c.n
	n.mu.Lock()
	n.panes.ClearPane(readonlyreport.NewPaneGrants(&n.reportGrants), site.Agent().PaneID, p.ID())
	mark := n.terminals.Owner(n.state, n.panes.View(), site.Agent())
	n.mu.Unlock()
	return mark
}

func (c codexCLI) OpenEmpty(ctx context.Context, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) (*proto.Session, error) {
	fresh, err := c.n.startOnce(ctx, p.Settings().Cwd, p.Launcher(), "", "", site.Agent().WorkspaceID, p.Settings().Mode, p.Settings().Effort, "", "", p.Engine(), modelExecution{Execution: *p.Execution()})
	return fresh, err
}

func (c codexCLI) RestoreClear(ctx context.Context, terminal *switchflow.Terminal, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) error {
	n := c.n
	start, cancel := terminal.Starting(ctx, p.Settings().Cwd)
	defer cancel()
	if codexask.IsWaitID(p.ID()) {
		// An empty Codex without a native thread has nothing to resume. Recreate its empty waiting row.
		start = context.WithValue(start, clearRestoreWaitKey{}, p.ID())
		_, err := n.startOnce(start, p.Settings().Cwd, p.Launcher(), "", "", site.Agent().WorkspaceID, p.Settings().Mode, "", "", "", p.Engine(), modelExecution{Execution: *p.Execution()})
		return err
	}
	launch, argv, err := n.codexResumeArgv(start, p.Launcher(), p.Settings().Mode, p.Settings().Cwd, modelExecution{Execution: *p.Execution()})
	if err != nil {
		return err
	}
	argv = codexTaskArgs(argv, codexKeptTaskInstructions(p.Previous()))
	st := codexResumeOf(p.Previous())
	st.cwd = p.Settings().Cwd
	return n.resumeCodex(start, launch, p.ID(), st, argv, "", site.Agent().WorkspaceID, "")
}

func (c codexCLI) ClearOldIdentity(_ switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution], _ string) {
	c.n.codexPool.ForgetJoin(p.ID())
	c.n.codexPool.SetPending(p.ID(), nil)
}

func (c codexCLI) FinishSameID(_ switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution]) {
}

func (c codexCLI) WithdrawExclusions(_ switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution]) {
}

// ---- Antigravity ----

func (c agyCLI) ClearBusy(string, host.Agent) bool { return false }

func (c agyCLI) clearAgyEffort(launcher, model, prevEffort string, modes agy.SwitchOrchMode) string {
	found, efforts := false, []string(nil)
	if entry, ok := c.n.agyCatalogFor(launcher, model); ok {
		found, efforts = true, entry.efforts
	}
	return agy.ClearEffort(model, prevEffort, modes.Effort, modes.EffortModel, modes.Model != nil, found, efforts)
}

func (c agyCLI) PrepareClear(ctx context.Context, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) error {
	n := c.n
	p.Settings().Cwd = c.Folder(p.ID(), site.Agent())
	n.mu.Lock()
	view, _ := n.settings.View(p.ID())
	n.mu.Unlock()
	modes := view.Agy()
	p.Settings().Mode = cmp.Or(modes.Mode, p.Previous().AppMode(), proto.ModeDefault)
	if p.Settings().Mode == "auto" && n.agyAutoModeUnavailable(p.Launcher()) {
		return startflow.ClearUnsupported("the launcher cannot restart Antigravity in its current permission mode")
	}
	p.Settings().Conversation = n.agyConversation(p.ID(), site.Agent().PaneID)
	if p.Settings().Conversation == "" {
		return startflow.ClearUnsupported("the original Antigravity conversation could not be identified for recovery")
	}
	p.Settings().SameID = true
	p.Settings().Excluded = []string{p.Settings().Conversation}
	if raw := panebind.ReportedConversation(site.Agent()); raw != "" && raw != p.Settings().Conversation {
		p.Settings().Excluded = append(p.Settings().Excluded, raw)
	}
	if p.Execution().Model == "" {
		p.Execution().Model = n.agyTranscriptModel(p.ID(), site.Agent().PaneID)
	}
	p.Execution().Effort = c.clearAgyEffort(p.Launcher(), p.Execution().Model, p.Previous().ModelEffort(), modes)
	if err := n.cli(p.Engine()).(switchflow.Target).CheckLauncher(ctx, p.Launcher(), ""); err != nil {
		return switchflow.AsSwitchError(err, startflow.ClearUnsupported)
	}
	if _, err := n.agyPaneStartModel(ctx, p.Launcher(), p.Execution().Model, p.Execution().Effort); err != nil {
		return startflow.ClearUnsupported(err.Error())
	}
	return nil
}

func (c agyCLI) CheckComposer(ctx context.Context, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) error {
	n := c.n
	if err := n.terminalInput().Check(ctx, site.Agent().PaneID, n.cli(p.Engine()), inputwire.SendOptions{ReadBox: true}); err != nil {
		return err
	}
	shown, err := n.readPane(ctx, site.Agent().PaneID, "visible", 60)
	if err != nil {
		return termflow.UnreadBoxRefusal()
	}
	shownMode := agyPanePermissionMode(shown)
	if agyHasDraft(shown) && shownMode == "" {
		return sessionexec.Refusal(screen.InputDraft, "the Antigravity composer has an unsent draft", nil)
	}
	if shownMode == proto.ModePlan {
		p.Settings().Mode = shownMode
	}
	return nil
}

func (c agyCLI) ReleaseForClear(site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) string {
	n := c.n
	n.mu.Lock()
	known := append(slices.Clone(p.Settings().Excluded), p.Settings().Conversation, panebind.ReportedConversation(site.Agent()))
	p.Settings().Excluded = n.panes.ClearAgyPane(readonlyreport.NewPaneGrants(&n.reportGrants), site.Agent().PaneID, p.ID(), known...)
	delete(n.agyShown, p.ID())
	mark := n.terminals.Owner(n.state, n.panes.View(), site.Agent())
	n.mu.Unlock()
	return mark
}

func (c agyCLI) OpenEmpty(ctx context.Context, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) (*proto.Session, error) {
	launch, err := c.n.launcherFor(site.Host().Kind())
	if err != nil {
		return nil, err
	}
	return c.n.startWorkAgent(ctx, launch, p.Settings().Cwd, p.Launcher(), p.Engine(), p.Execution().Model,
		p.Execution().Effort, p.Settings().Mode, "", site.Agent().WorkspaceID, "")
}

func (c agyCLI) RestoreClear(ctx context.Context, terminal *switchflow.Terminal, site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) error {
	n := c.n
	start, cancel := terminal.Starting(ctx, p.Settings().Cwd)
	defer cancel()
	n.panes.UnclearAgy(site.Agent().PaneID, p.Settings().Excluded...) // rollback deliberately resumes the conversation that was excluded
	launch, err := n.launcherFor(site.Host().Kind())
	if err != nil {
		return err
	}
	_, err = n.startWorkAgentWithResume(start, launch, p.Settings().Cwd, p.Launcher(), agyAgent, p.Execution().Model,
		p.Execution().Effort, p.Settings().Mode, "", site.Agent().WorkspaceID, "", p.Settings().Conversation)
	n.state.UndoEngineSwitch(p.Before(), p.Previous().Launcher() != "", startflow.RetryStartFrom(ctx))
	return err
}

func (c agyCLI) ClearOldIdentity(_ switchflow.Site, _ *startflow.ClearPlan[modelswitch.Execution], _ string) {
}

func (c agyCLI) FinishSameID(site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) {
	if p.Execution().Effort == "" {
		return
	}
	n := c.n
	st, _ := n.state.Get(p.ID())
	n.noteAgySwitch(p.ID(), "", "", cmp.Or(st.Model(), p.Execution().Model), p.Execution().Effort, true)
}

func (c agyCLI) WithdrawExclusions(site switchflow.Site, p *startflow.ClearPlan[modelswitch.Execution]) {
	if len(p.Settings().Excluded) == 0 {
		return
	}
	c.n.panes.UnclearAgy(site.Agent().PaneID, p.Settings().Excluded...)
}

type clearRestoreWaitKey struct{}

func (n *Node) ClearExecution(id string, previous record.View) modelswitch.Execution {
	execution := n.ranExecution(id, previous.LaunchRestore())
	execution.TaskInstructions = previous.TaskInstructions()
	return execution
}
