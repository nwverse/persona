package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Live model and effort switching on running Antigravity CLI (agy) terminal sessions (#14870).
// The agy domain owns validation, ordering and screen rules; the root owns the
// session write slot, Node state reads and the terminal adapter.

// agyLauncherCatalogSource reads the launcher fingerprint cache for one launcher.
func (n *Node) agyLauncherCatalogSource(name string) agy.CatalogSource {
	key := n.home + "\x00" + name + "\x00" + agyAgent + "\x00" + n.launcherConfig().CatalogFingerprint(name)
	cached, _, ok := launchers.CachedModels(key)
	if !ok || len(cached.Models) == 0 {
		return agy.CatalogSource{}
	}
	return agy.CatalogSource{Models: cached.Models, OK: true}
}

// agyRuntimeCatalogSource reads one launcher runtime's model rows, excluding
// other vendors and normalizing the default launcher's local/built-in runtime.
func (n *Node) agyRuntimeCatalogSource(name string) agy.CatalogSource {
	if n.runtimes == nil {
		return agy.CatalogSource{}
	}
	h := n.runtimes.LauncherRuntime(name)
	res, ok := launcherModelsOf(h, name)
	if !ok || (res.Agent != "" && res.Agent != agyAgent) || len(res.Models) == 0 {
		return agy.CatalogSource{}
	}
	normalize := name == agyAgent && (n.isBuiltinAgyRuntime(h) || h.LocalAgyRuntime())
	return agy.CatalogSource{Models: res.Models, OK: true, Normalize: normalize}
}

func (n *Node) agyCatalogRows(launcher string) agy.CatalogRows {
	if n == nil {
		return agy.CatalogRows{}
	}
	name := cmp.Or(strings.TrimSpace(launcher), agyAgent)
	rows := agy.CatalogRows{Launcher: n.agyLauncherCatalogSource(name), NamedRuntime: n.agyRuntimeCatalogSource(name)}
	if name != agyAgent {
		rows.DefaultRuntime = n.agyRuntimeCatalogSource(agyAgent)
	}
	return rows
}

// agyCatalogFor looks up a model's discovered effort metadata without blocking on CLI execution.
func (n *Node) agyCatalogFor(launcher, model string) (agy.Entry, bool) {
	return agy.CatalogFor(n.agyCatalogRows(launcher), model)
}

// agyRuntimeModelEffort uses the companion's concrete rows. Older companions
// without a catalog can only resolve a model that already carries a suffix.
func (n *Node) agyRuntimeModelEffort(launcher, model, effort string) (string, string) {
	return agy.RuntimeModelEffort(n.agyCatalogRows(launcher), model, effort)
}

// agyPaneControls populates live model, effort and permission controls on a terminal agy row.
func (n *Node) agyPaneControls(s *proto.Session, id string) {
	if n == nil || s == nil {
		return
	}
	mode, hasMode := n.agyModeView(id)
	stateLauncher, stateModel := "", ""
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			stateLauncher, stateModel = st.Launcher(), st.Model()
		}
	}
	fromTranscript := s.Model
	rows := n.agyCatalogRows(cmp.Or(s.Launcher, stateLauncher))
	agy.PaneControls(s, agy.PaneControlFacts{
		ShownModel: n.shownModel(id, fromTranscript),
		StateModel: stateModel,
		Mode:       mode,
		HasMode:    hasMode,
		PendingTTL: pendingModelTTL,
		Catalog:    rows,
	})
}

func (n *Node) hasLiveAgyPane() bool {
	if n == nil {
		return false
	}
	agents := make([]host.Agent, 0, n.panes.View().AgentCount())
	for _, a := range n.panes.View().Agents() {
		agents = append(agents, a)
	}
	return agy.HasLivePane(agents, agyAgent)
}

func (n *Node) agyTranscriptModel(id, pane string) string {
	conversation := n.agyConversation(id, pane)
	if conversation == "" {
		return ""
	}
	runtimeModel := ""
	hasRuntime := false
	if row, _, ok := n.runtimes.RowOf(agyAgent + "-" + conversation); ok {
		runtimeModel, hasRuntime = row.Model, true
	}
	transcriptModel := ""
	if u, ok := n.agyTranscriptMeta(conversation); ok {
		transcriptModel = u.Model()
	}
	return agy.TranscriptModel(runtimeModel, hasRuntime, transcriptModel)
}

// agySwitchTerminal is the root adapter for the agy switch loop's terminal port.
type agySwitchTerminal struct{ n *Node }

func (n *Node) agySwitchTerminal() agySwitchTerminal { return agySwitchTerminal{n: n} }

func (t agySwitchTerminal) Prompt(ctx context.Context, pane, cmd string) error {
	if err := t.n.paneIO().HostPrompt(ctx, pane, cmd); err != nil {
		if r := termflow.Botmux(botmuxRejection).Refusal(err); r != nil {
			return r
		}
		return sessionexec.Uncertain(err)
	}
	t.n.execution().Input().Typed(pane, cmd)
	return nil
}

func (t agySwitchTerminal) Read(ctx context.Context, pane, source string, lines int) (string, error) {
	return t.n.readPane(ctx, pane, source, lines)
}

func (t agySwitchTerminal) Keys(ctx context.Context, pane, keys string) error {
	return t.n.paneIO().SendKeys(ctx, pane, keys)
}

func (n *Node) runAgySwitchCommand(ctx context.Context, pane, cmd, before string, check func(delta string) error) (string, error) {
	return agy.RunCommand(ctx, n.agySwitchTerminal(), pane, cmd, before, check, modelLook)
}

// agyPermissionMode is the live permission-mode override of a session, else its recorded mode.
func (n *Node) agyPermissionMode(id string) string {
	if mode, _ := n.agyModeView(id); mode.Mode != "" {
		return mode.Mode
	}
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			return st.AppMode()
		}
	}
	return ""
}

func (n *Node) agySwitchRefusal(err error, id string) error {
	var rejection *agy.SwitchRejection
	if !errors.As(err, &rejection) {
		return err
	}
	if rejection.Code != "" {
		return sessionexec.Refusal(rejection.Code, rejection.Message, nil)
	}
	switch rejection.Kind {
	case agy.SwitchRejectNoPane:
		return n.noPaneForModes(id)
	case agy.SwitchRejectBusy:
		return sessionexec.Refusal(termflow.NotDelivered, "Agent is busy; wait for the current turn to finish before switching model or effort", nil)
	case agy.SwitchRejectDraft:
		return sessionexec.Refusal(screen.InputDraft, "Terminal input box has an unsent draft; clear it before switching model or effort", nil)
	case agy.SwitchRejectModesUnsupported:
		return sessionexec.Refusal(proto.CodeModesUnsupported, i18n.T(i18n.Default, "rpc-errors.modes_unsupported"), nil)
	}
	return err
}

func (o agyPaneOwner) Modes(ctx context.Context, id string, a host.Agent, params json.RawMessage) (any, error) {
	err := o.n.agyPaneModesCall(ctx, id, a, params)
	return runtimeextras.OKResult(err), err
}

func (n *Node) agyPaneModesCall(ctx context.Context, id string, a host.Agent, params json.RawMessage) error {
	req, err := agy.PrepareSwitch(params, n.agyPermissionMode(id))
	if err != nil {
		return n.agySwitchRefusal(err, id)
	}
	req.ID = id
	if req.Model == "" && req.Mode == "" && req.Effort == "" {
		return nil
	}
	if err := n.switching().Refusal(id); err != nil {
		return err
	}
	defer n.execution().Writes().Take(id)()

	live, ok := n.agent(id)
	facts := agy.SwitchFacts{
		AgentID:    agyAgent,
		Live:       live,
		LiveOK:     ok,
		WorkRecent: ok && n.workSent.Recent(live.PaneID, time.Now()),
	}
	if err := agy.SwitchLiveAllowed(req, facts); err != nil {
		return n.agySwitchRefusal(err, id)
	}
	if err := n.terminalInput().Check(ctx, live.PaneID, n.cli(agyAgent), inputwire.SendOptions{}); err != nil {
		return err
	}
	if facts.Screen, err = n.readPane(ctx, live.PaneID, "visible", 60); err != nil {
		return termflow.UnreadBoxRefusal()
	}
	n.fillAgySwitchFacts(&facts, id)

	plan, err := agy.PlanSwitch(req, facts)
	if err != nil {
		return n.agySwitchRefusal(err, id)
	}

	var runErr error
	for change, changeErr := range agy.RunSwitch(ctx, n.agySwitchTerminal(), live.PaneID, plan, modelLook) {
		if changeErr != nil {
			runErr = changeErr
			break
		}
		switch change.Kind {
		case agy.SwitchChangeNote:
			n.noteAgySwitch(change.ID, change.Model, change.From, change.EffortModel, change.Effort, change.SetEffort)
		case agy.SwitchChangeMode:
			n.noteModes(change.ID, change.Mode, "")
		case agy.SwitchChangeNotify:
			n.notifySessions()
		}
	}
	return runErr
}

// fillAgySwitchFacts reads the models, the settings and the catalogs a switch of id is planned with.
func (n *Node) fillAgySwitchFacts(facts *agy.SwitchFacts, id string) {
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			facts.StateLauncher, facts.StateModel = st.Launcher(), st.Model()
		}
	}
	facts.PrevEffort = n.agyPrevEffort(id)
	if conversation := n.agyConversation(id, facts.Live.PaneID); conversation != "" {
		if row, _, found := n.runtimes.RowOf(agyAgent + "-" + conversation); found {
			facts.RuntimeModel, facts.HasRuntimeModel = row.Model, true
		}
		if u, found := n.agyTranscriptMeta(conversation); found {
			facts.TranscriptModel = u.Model()
		}
	}
	facts.ShownModel = n.shownModel(id, agy.TranscriptModel(facts.RuntimeModel, facts.HasRuntimeModel, facts.TranscriptModel))
	facts.Catalog = n.agyCatalogRows(facts.StateLauncher)
}

// Antigravity's own part of a switch to or from another CLI (sessionexec/switchflow).

func (agyCLI) rowsNamedByPane() {}

func (c agyCLI) Own(id string) (string, bool) { return c.recorded(id, agyAgent) }

func (c agyCLI) Folder(id string, a host.Agent) string {
	st, _ := c.n.state.Get(id)
	return firstNonEmpty(st.Cwd(), a.Cwd)
}

func (c agyCLI) runsInTerminal(ctx context.Context, launcher string) bool {
	return agy.TerminalLauncher(c.n.launcherConfig().AgentKind(launcher, ""), launcher, func() ([]proto.Launcher, error) { return c.n.launchers(ctx) })
}

func (c agyCLI) VerifyOwn(ctx context.Context, own string) error {
	if !c.runsInTerminal(ctx, own) {
		return fmt.Errorf("its launcher %s no longer runs Antigravity in a terminal, so it could not be brought back on it", own)
	}
	return nil
}

func (c agyCLI) Busy(ctx context.Context, id string) string {
	a, live, starting := c.n.terminalNow(ctx, id)
	if !live {
		return ""
	}
	return modelswitch.AgyBusy(a.AgentStatus, c.n.workSent.Recent(a.PaneID, time.Now()), starting)
}

func (c agyCLI) StillOpen(id string) error {
	if conv := c.n.AgyHandoffConversation(id); conv != "" && agyPresenceHeld(c.n.agyRootFor(conv), conv) {
		return errors.New("an Antigravity process still has the conversation open")
	}
	return nil
}

// Departure names the durable agy-<uuid> transcript of the pane's conversation, which ComeBack can resume.
func (c agyCLI) Departure(id, pane string) (leg, native string) {
	if native = c.n.agyConversation(id, pane); native == "" {
		return id, ""
	}
	return agyAgent + "-" + native, native
}

func (c agyCLI) ComeBack(ctx context.Context, m *switchflow.Move) error {
	launch, err := c.n.launcherFor(c.n.StartKind(ctx))
	if err != nil {
		return err
	}
	prev := m.Before()
	_, err = c.n.startWorkAgentWithResume(ctx, launch, m.Folder(), m.Own(), agyAgent, prev.Model(), prev.ModelEffort(), prev.AppMode(), "", m.Site().Agent().WorkspaceID, "", m.Native())
	m.RestoreRecord(c.n.state)
	return err
}

func (c agyCLI) Left(m *switchflow.Move) {
	legID := agyAgent + "-" + m.Native()
	if _, exists := c.n.state.Get(legID); m.Native() != "" && !exists {
		prev := m.Before()
		c.n.state.RememberAgySwitchLeg(legID, recordwire.SwitchLeg{Launcher: m.Own(), Cwd: m.Folder(), Model: prev.Model(), Effort: prev.ModelEffort(), Mode: prev.AppMode(),
			Readonly: prev.DispatchReadonly(), Boundary: prev.BoundaryConstraints(), StartedAt: prev.StartedAt()})
	}
}

func (agyCLI) CheckEffort(effort string) error {
	return modelswitch.ValidEngineEffort(agyAgent, effort)
}

func (c agyCLI) CheckLauncher(ctx context.Context, launcher, _ string) error {
	if err := c.n.launcherRuns(ctx, launcher, agyAgent); err != nil {
		return err
	}
	if desktopLauncher(launcher) {
		return sessionexec.Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s does not run Antigravity in a terminal", launcher), nil)
	}
	return nil // fresh checks the model
}

func (c agyCLI) Fresh(ctx context.Context, ps proto.PendingSwitch) (model, effort string, err error) {
	effort = modelswitch.PickedEffort(ps.Effort)
	if model, err = c.n.agyPaneStartModel(ctx, ps.Launcher, ps.Model, effort); err != nil {
		return "", "", sessionexec.Refusal(proto.CodeSwitchModelLocked, fmt.Sprintf("launcher %s would not run model %s: %v", ps.Launcher, ps.Model, err), nil)
	}
	return model, effort, nil
}

// Parked: an Antigravity conversation (agy-<uuid>) needs its files, and no process or other pane having it open.
func (c agyCLI) Parked(_ context.Context, p *switchflow.Plan, id string) (cwd, model, why string) {
	conv, ok := modelswitch.AgySessionConversation(id)
	if c.n.launcherConfig().LauncherRemoteAgent(p.Launcher()) {
		return "", p.Model(), "the launcher runs Antigravity on remote agents"
	} else if !ok {
		return "", p.Model(), "not an Antigravity conversation"
	}
	dir := c.n.agyRootFor(conv)
	root, err := agyBrain(dir, conv)
	if err != nil {
		return "", p.Model(), "its Antigravity conversation is gone"
	}
	root.Close()
	if c.n.panes.View().AgyClaimedElsewhere("", conv) || agyPresenceHeld(dir, conv) {
		return "", p.Model(), "an Antigravity process has it open"
	}
	st, _ := c.n.state.Get(id)
	cwd, why = modelswitch.ParkedFolder(st.Cwd(), p.Folder())
	return cwd, p.Model(), why
}

func (c agyCLI) StartLeg(ctx context.Context, m *switchflow.Move, h *recordwire.Handoff, cwd, prompt string) (string, error) {
	launch, err := c.n.launcherFor(c.n.StartKind(ctx))
	if err != nil {
		return "", err
	}
	conv, model := "", m.FreshModel()
	if h.Resumed {
		conv, model = modelswitch.AgyResumeConversation(m.Parked()), m.ResumeModel()
	}
	s, err := c.n.startWorkAgentWithResume(ctx, launch, cwd, m.Pick().Launcher, agyAgent, model, m.Effort(), m.Mode(), prompt, m.Site().Agent().WorkspaceID, "", conv)
	if s == nil {
		return "", err
	}
	return s.SessionID, err
}

// RecordIn: a pane's agent is recorded by its pane, whichever conversation it runs.
func (agyCLI) RecordIn(pane, _ string) string {
	return otherSession(host.Agent{Agent: agyAgent, PaneID: pane})
}
