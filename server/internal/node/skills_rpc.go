package node

import (
	"cmp"
	"context"
	"encoding/json"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func (n *Node) skillMachineID() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.machineID
}

func skillRuntimeView(h *runtimeowner.Conn) localext.SkillRuntime {
	if h == nil {
		return localext.NewRuntimeView("", "", false, false)
	}
	view := localext.NewRuntimeView(h.ID(), h.Agent(), h.Assistant(), true)
	view.Serial = h.Serial()
	return view
}

// skillBaseFacts reads identity and session state. The owner picks a branch
// before profile selection, settings reads or a CLI probe.
func (n *Node) skillBaseFacts(in localext.SkillRequest) localext.SkillFacts {
	id := in.SessionID
	var f localext.SkillFacts
	f.Machine = in.Machine
	isGuest, _, _, _, _ := n.guests(nil).Resolve(id, in.Cwd)
	f.Guest = isGuest
	f.RuntimeAssistant = n.runtimeAssistant(id)
	f.RuntimeSessionID = runtimeowner.SessionID(id)
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			f.Launcher, f.HasLauncher = st.Launcher(), true
		}
	}
	if id != "" && n.runtimes != nil {
		if h, _, _ := n.runtimes.Belongs(id); h != nil {
			f.OwnerRuntime = skillRuntimeView(h)
		}
	}
	f.Home = n.home
	return f
}

// fillSkillBranch resolves the effective target from plain facts and then
// reads only that branch's external facts. The decision stays in localext;
// the root performs the owner reads (profile selection, settings, shell and
// live process) the resolved branch needs.
func (n *Node) fillSkillBranch(ctx context.Context, in localext.SkillRequest, f localext.SkillFacts) (localext.SkillRequest, localext.SkillFacts, error) {
	// These descriptors belong to the requested launcher or the saved
	// candidate. Only the owner decides whether that candidate is usable.
	candidate := cmp.Or(in.Launcher, f.Launcher)
	f.AssistantRuntime = skillRuntimeView(n.assistantRuntime(candidate))
	f.RuntimeOf = skillRuntimeView(n.runtimeOf(candidate))
	if m, ok := n.managed.Launcher(candidate); ok {
		f.ManagedAgent, f.ManagedFound = m.AgentType(), true
	}
	target, err := localext.ResolveTarget(in, f)
	if err != nil {
		return in, f, err
	}
	// Keep an omitted launcher distinct from an explicit one. A runtime
	// known only by its session can supply the former but cannot vouch for
	// the latter when the recorded launcher has been cleared.
	f.Fingerprint = n.launcherConfig().CatalogFingerprint(target.Launcher)
	if target.Agy {
		// The sync is a filesystem side effect that must happen before
		// discovery; inspection is read-only and never syncs.
		f.PreparedDirectory = n.preparations.Prepared(in.Cwd)
		if localext.ShouldSyncRuntimeSkills(in.ReadOnly, f.PreparedDirectory) {
			nodeassistant.AssistantRuntimeSkills(runtimeSkillDeps{n}, in.Cwd)
		}
		return in, f, nil
	}
	f.AgentFamily, f.AgentError = n.assistantAgent(ctx, target.Launcher)
	plan := localext.PlanKind(f.AgentFamily)
	if f.AgentError == nil && plan.Claude {
		selected, perr := n.selectProfile(ctx, in.SessionID, target.Launcher, in.ConfigDir, in.SessionID != "")
		if perr != nil {
			return in, f, perr
		}
		// The normalized profile selection is part of the historical scope
		// identity, so it is written back to the request before Catalog binds
		// skill IDs.
		in.ConfigDir = selected
		f.ProfileDir = n.profiles().ConfigDir(target.Launcher, selected)
		f.OwnSettings = n.launcherConfig(ctx).LauncherOwnSettings(ctx, target.Launcher)
		f.ManagedPaths = localext.NewManagedSettingsPaths(
			secgate.ClaudeManagedSettings, secgate.ClaudeManagedSettingsDirs,
			secgate.ClaudeLinuxManagedSettings, secgate.ClaudeLinuxManagedSettingsDirs)
		f.UserOverrides = n.profiles().UserSkillsOff(f.ProfileDir, in.Cwd)
	} else if f.AgentError == nil && plan.Codex {
		n.fillCodexSkillFacts(in.SessionID, in.Cwd, target.Launcher, &f)
	}
	return in, f, nil
}

func (n *Node) fillCodexSkillFacts(id, cwd, launcher string, f *localext.SkillFacts) {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.Alive() && p.Codex() != nil {
		start := p.StartedWith()
		f.CodexLive, f.CodexLauncher, f.CodexCwd, f.CodexCaller = true, start.Launcher, start.Cwd, p.Codex()
	}
	f.RealCwd = n.realDir(cwd)
	if f.HasLiveCodex(launcher, cwd) {
		return
	}
	f.Shell, f.ShellError = interactiveShell()
	if f.ShellError == nil {
		f.ShellFlag = shellFlag(f.Shell)
		f.LauncherCommand = n.launcherConfig().LauncherCommand(launcher)
	}
}

// skillCatalogFor builds the request's base facts and fills the resolved
// branch. It is the two-phase entry used by assistant selection and the
// explicit skills.list/inspect catalog reads.
func (n *Node) skillCatalogFor(ctx context.Context, in localext.SkillRequest) (localext.SkillRequest, localext.SkillFacts, error) {
	f := n.skillBaseFacts(in)
	return n.fillSkillBranch(ctx, in, f)
}

func (n *Node) selectedSkills(ctx context.Context, id, cwd, launcher, text string, execution modelExecution) ([]assistantskills.Entry, error) {
	hasMentions, err := localext.HasMentions(text)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	if !hasMentions {
		return nil, nil
	}
	owner := localext.OwnerFromContext(ctx)
	in := localext.NewRequest(owner, n.skillMachineID(), id, cwd, launcher, execution.ConfigDir)
	in, f, err := n.skillCatalogFor(ctx, in)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	return localext.SelectMentionsRequest(ctx, in, f, text)
}

func (n *Node) sessionSkillCatalog(ctx context.Context, owner, id string) (assistantskills.Catalog, error) {
	f, err := n.prepareSessionFacts(ctx, owner, id)
	if err != nil {
		return assistantskills.Catalog{}, localext.SelectionError(err)
	}
	return localext.SessionCatalog(ctx, owner, id, f)
}

func (n *Node) Skills(ctx context.Context, id, text string) ([]assistantskills.Entry, error) {
	hasMentions, err := localext.HasMentions(text)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	if !hasMentions {
		return nil, nil
	}
	owner := localext.OwnerFromContext(ctx)
	f, err := n.prepareSessionFacts(ctx, owner, id)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	return localext.SelectSessionMentions(ctx, id, text, f)
}

// sessionBaseFacts reads the session/pane/thread identity facts without any
// profile, settings or process probe.
func (n *Node) sessionBaseFacts(ctx context.Context, owner, id string) localext.SkillFacts {
	in := localext.NewRequest(owner, n.skillMachineID(), id, "", "", "")
	f := n.skillBaseFacts(in)
	f.AssistantSession = n.isAssistantSession(id)
	if c, t, err := n.codexPool.OwnerCtx(ctx, id); err == nil && c != nil {
		f.ThreadOK, f.ThreadCwd, f.ThreadHome, f.ThreadGen, f.ThreadCaller =
			true, t.Cwd(), c.Spec().Home, c.Generation(), c
		return f
	}
	if a, ok := n.agent(id); ok {
		f.PaneLive, f.PaneAgent, f.PaneCwd, f.PaneID = true, a.Agent, a.Cwd, a.PaneID
	}
	f.PendingSwitch = n.switching().Pending(id) != nil
	if h, _, err := n.paneHost(f.PaneID); err == nil && h != nil {
		f.PaneKind, f.PaneKindOK = h.Kind(), true
	}
	if f.PaneLive && f.Launcher == "" {
		f.InferredLauncher = n.inferLauncher(id)
	}
	return f
}

// prepareSessionFacts decides the session source in memory and fills branch
// facts only for the live Claude pane that asks for a catalog.
func (n *Node) prepareSessionFacts(ctx context.Context, owner, id string) (localext.SkillFacts, error) {
	f := n.sessionBaseFacts(ctx, owner, id)
	plan := localext.PlanSession(owner, id, f)
	if !plan.Pane {
		return f, nil
	}
	// A live pane can be in a guest directory even when the saved row is not.
	f.Guest, _, _, _, _ = n.guests(nil).Resolve(id, f.PaneCwd)
	in := localext.NewRequest(owner, f.Machine, id, f.PaneCwd, plan.Launcher, "")
	in, f, err := n.fillSkillBranch(ctx, in, f)
	f.SelectedConfigDir = in.ConfigDir
	return f, err
}

func (n *Node) skillsList(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		localext.SkillRequest
		Catalog bool `json:"catalog"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Catalog {
		in, f, err := n.skillCatalogFor(ctx, req.SkillRequest)
		if err != nil {
			return nil, err
		}
		return localext.Catalog(ctx, in, f)
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")
		cwd = n.preparations.DefaultDir(cwd)
	}
	return localext.ListSkills(n.preparations.Selection(cwd)), nil
}

func (n *Node) inspectSkillRPC(ctx context.Context, in assistantwire.SkillInspectRequest) (assistantwire.SkillInspection, error) {
	req, refusal := localext.PlanInspection(in)
	if refusal != nil {
		return *refusal, nil
	}
	var f localext.SkillFacts
	switch in.Scope {
	case assistantwire.SkillInspectCLI:
		var err error
		req, f, err = n.skillCatalogFor(ctx, req)
		if err != nil {
			return localext.EmptyInspection(assistantwire.SkillInspectUnavailable), nil
		}
	case assistantwire.SkillInspectShared:
		f.Selection = n.preparations.Selection(in.Cwd)
	}
	return localext.Inspect(ctx, in, req, f), nil
}

func (n *Node) applyAgentSkills(_ context.Context, p nodeproto.AgentSkillsApply) (nodeproto.AgentSkillsApplied, error) {
	applied, skipped, err := localext.ApplyAgentSkills(p, n.pluginRoot())
	if err != nil {
		return nodeproto.AgentSkillsApplied{}, err
	}
	if skipped != nil {
		n.logger.Printf("agent skills: %v", skipped)
	}
	return applied, nil
}

func init() {
	nodeRequest("skills.list", (*Node).skillsList)
	nodeRPC(assistantwire.DeviceSkillInspect, (*Node).inspectSkillRPC)
	nodeRPC(nodeproto.MethodAgentSkillsApply, (*Node).applyAgentSkills)
}

func (n *Node) SelectedInstructions(ctx context.Context, id, text string) (string, error) {
	selected, err := n.Skills(ctx, id, text)
	if err != nil || len(selected) == 0 {
		return "", err
	}
	return localext.Instructions(selected), nil
}
