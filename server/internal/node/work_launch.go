package node

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// workPlan describes the exact path session.start.work will take. A runtime
// advertising a launcher or a model list does not promise to apply a model override.
type workPlan struct {
	inputwire.WorkOptions

	runtime      *runtimeowner.Conn
	runtimeModel string
	host         string
}

func (w workPlan) validate(agent, model, prompt string, async bool) error {
	o := w.WorkOptions
	if agent != string(o.AgentType) {
		return sessionexec.Refusal("work_harness_changed", "The selected launcher no longer starts that harness.", nil)
	}
	if model != "" && (o.ModelMode != "selectable" || !slices.ContainsFunc(o.Models, func(m proto.AgentModel) bool { return m.ID == model })) {
		return sessionexec.Refusal("work_model_unavailable", "The selected launcher cannot start that model.", nil)
	}
	if o.PromptRequired && strings.TrimSpace(prompt) == "" {
		if async && o.AgentType == "codex" {
			return sessionexec.Refusal("codex_needs_prompt", "Codex needs the first message to start a session.", nil)
		}
		return sessionexec.Refusal("work_prompt_required", "This harness needs a first message.", nil)
	}
	return nil
}

const modelCheckProbe = "persona-model-override-check"

func (n *Node) workPlan(ctx context.Context, name, configuredAgent, host string, configured, readCatalog bool) (workPlan, error) {
	opts := workPlan{WorkOptions: inputwire.WorkOptions{ModelMode: "default"}}
	if !launchers.ValidName(name) && n.runtimeOf(name) == nil {
		return opts, sessionexec.Refusal("work_launcher_unavailable", "Choose an available launcher on this computer.", nil)
	}
	ctx = startflow.WithHost(ctx, host)
	if strings.HasPrefix(name, profile.Prefix) {
		if _, err := n.agyChannelFor(ctx, name); err != nil || n.runtimeOf(name) == nil {
			return opts, sessionexec.Refusal("work_launcher_unavailable", "Choose an available Antigravity profile on this computer.", nil)
		}
		configuredAgent = "agy"
	}
	// A runtime's launcher as a start in that host runs it: where the host's engine runs only its own launchers, its
	// provider of the name, whatever launcher of the shell's or of Persona's has it too (#8140).
	if runtime, model := n.startRuntimeIn(ctx, name); runtime != nil {
		opts.runtime, opts.runtimeModel = runtime, model
		agent := configuredAgent
		l, own := runtime.LauncherNamed(name)
		if own && agent == "" {
			agent = l.Agent
		}
		if m, ok := n.managed.Launcher(name); ok && agent == "" {
			agent = m.AgentType()
		}
		if agent == "" {
			agent = string(agentexec.FamilyForName(name))
		}
		opts.AgentType = assistantwire.AgentRuntime(agent)
		// A Codex the runtime creates with no first message (Paseo's) does not need one.
		runtimeFamily := agentexec.Family(agent)
		runtimePolicy := agentexec.WorkStartPolicyFor(runtimeFamily, l.PromptOptional, own, true)
		opts.PromptRequired = runtimePolicy.PromptRequired
		opts.InlinePrompt = runtimePolicy.InlinePrompt
		return opts, nil
	}
	kind := n.StartKind(ctx)
	opts.host = kind
	if err := n.checkStartHost(kind); err != nil {
		return opts, sessionexec.Refusal("work_launcher_unavailable", "The session host cannot start this launcher.", nil)
	}
	if isRuntime := runtimeowner.IsEngine(kind); isRuntime {
		// A launcher the engine does not have would run on another of its providers (one of the same kind, said on the
		// answer, or its default): not the selected harness.
		return opts, sessionexec.Refusal("work_launcher_unavailable", "Choose a launcher offered by the active runtime.", nil)
	}
	if _, err := n.launcherFor(kind); err != nil {
		return opts, sessionexec.Refusal("work_launcher_unavailable", "No session host can start this launcher.", nil)
	}
	managed, isManaged := n.managed.Launcher(name)
	if isManaged && managed.AgentType() == "agy" {
		return opts, sessionexec.Refusal("work_launcher_unavailable", "The launcher runtime is offline.", nil)
	}
	list, err := n.launchers(ctx)
	found := slices.IndexFunc(list, func(l proto.Launcher) bool { return l.Name == name })
	// Plain claude is offered wherever the shell runs it, listed or not: the list leaves it out when the shell has
	// another Claude launcher (mergeLaunchers), yet the pickers add it back (assistant machineLaunchers, #5908), an
	// Agent start runs it, and the other launcher methods know it (knownLauncher). The command check below says whether
	// this shell has it (#7425).
	plainClaude := name == "claude"
	if !configured && !isManaged && !plainClaude && (err != nil || found < 0) {
		return opts, sessionexec.Refusal("work_launcher_unavailable", "This computer does not offer that launcher.", nil)
	}

	agent, codex, remote := n.workLauncher(ctx, name, configuredAgent, list, found, managed, isManaged)
	opts.AgentType = assistantwire.AgentRuntime(agent)
	family := agentexec.Family(agent)
	if !agentexec.WorkStartSupported(family, name, codex) {
		return opts, sessionexec.Refusal("work_launcher_unavailable", "This harness cannot start through the selected launcher.", nil)
	}
	command := name
	if isManaged {
		command = agent
	}
	check := hostproc.LocalCallableCommand(command)
	if isManaged && managed.Local {
		check = hostproc.LocalProgramCommand(proto.ExpandHome(cmp.Or(managed.Program, "claude"), n.home))
	}
	if err := (herdrBinaryDeps{}).LoginShellCommand(ctx, check).Run(); err != nil {
		return opts, sessionexec.Refusal("work_launcher_unavailable", "The launcher command is missing on this computer.", nil)
	}
	// A Codex in a terminal starts with no first message too: it waits in its box for one (codex_waiting.go).
	policy := agentexec.WorkStartPolicyFor(family, false, false, false)
	opts.PromptRequired = policy.PromptRequired
	opts.InlinePrompt = policy.InlinePrompt
	opts.Attachments = policy.Attachments
	if !codex && opts.AgentType != "claude" {
		return opts, nil
	}
	if remote {
		// The launcher-specific model probe starts a local app-server; it does
		// not certify the remote server's catalog.
		return opts, nil
	}
	if !codex && !isManaged {
		probe, err := n.launcherConfig().Probe(ctx, name, "--model", modelCheckProbe)
		if err != nil {
			if !nativeClaudeFile(name, probe.File) {
				return opts, nil // no positive proof this launcher forwards the flag
			}
			probe = mprobe.Probe{Agent: "claude", Args: []string{"--model", modelCheckProbe}}
		}
		if probe.Agent != "claude" {
			return opts, sessionexec.Refusal("work_launcher_unavailable", "The launcher does not start the advertised harness.", nil)
		}
		if fixed := fixedWorkModel(probe.Args); fixed != "" {
			opts.ModelMode, opts.FixedModel = "fixed", fixed
			return opts, nil
		}
		if modelswitch.ForwardedModel(probe.Agent, probe.Args, modelCheckProbe) != nil {
			return opts, nil
		}
	}
	if !readCatalog {
		return opts, nil
	}
	catalog, err := n.launcherModels(ctx, name, agent, false)
	if err == nil && catalog.Agent == agent && catalog.Locked == "" {
		opts.Models = slices.DeleteFunc(slices.Clone(catalog.Models), func(m proto.AgentModel) bool {
			// Claude's "default" is a menu action, not an explicit model ID.
			return m.Custom || m.ID == "default" || !proto.ValidModelID(m.ID)
		})
		if len(opts.Models) != 0 {
			opts.ModelMode = "selectable"
		}
	}
	return opts, nil
}

// launcherProbe cannot stub a native executable. A plain Claude Code
// executable (or its npm entrypoint) has the native CLI argument contract;
// an arbitrary shell wrapper that could not be inspected does not.
func nativeClaudeFile(name, path string) bool {
	if name != "claude" || path == "" {
		return false
	}
	head, err := launchers.ScriptHead(path)
	if err != nil {
		return err.Error() == "not a script"
	}
	line, _, _ := strings.Cut(head, "\n")
	return strings.HasSuffix(line, "/node") || strings.HasSuffix(line, " node")
}

func fixedWorkModel(args []string) string {
	for i, arg := range args {
		var model string
		if (arg == "-m" || arg == "--model") && i+1 < len(args) {
			model = args[i+1]
		} else if v, ok := strings.CutPrefix(arg, "--model="); ok {
			model = v
		}
		if model != modelCheckProbe && model != "" {
			return model
		}
	}
	return ""
}

// prepareRuntimeWorkspace checks the actual runtime's capability before the intent is recorded.
func prepareRuntimeWorkspace(ctx context.Context, h *runtimeowner.Conn, id string, params map[string]any) error {
	b := localws.LaunchFrom(ctx)
	if b != nil {
		supported := h.Facts().Hello().Caps.BackendWorkspaceRoot
		if !supported && !b.TaskDispatch() {
			return sessionexec.Refusal("backend_workspace_unsupported", "This runtime cannot start in a prepared task directory.", nil)
		}
		if supported {
			params["backend_workspace_root"] = true
		}

	}
	return sessionexec.BeforeWorkspaceDispatch(b, id)
}

// workLauncher resolves catalog and managed entries before assigning
// terminal capabilities. A remote launcher has no local model catalog.
func (n *Node) workLauncher(ctx context.Context, name, agent string, list []proto.Launcher, found int, managed proto.ManagedLauncher, isManaged bool) (string, bool, bool) {
	if agent == "" && found >= 0 {
		agent = list[found].Agent
	}
	if agent == "" {
		agent = string(agentexec.FamilyForName(name))
	}
	if isManaged {
		agent = managed.AgentType()
	}
	if argv, ok := n.codexCommands().Launcher(ctx, name); ok {
		return "codex", true, codexstart.OnRemote(argv)
	}
	return agent, false, false
}
