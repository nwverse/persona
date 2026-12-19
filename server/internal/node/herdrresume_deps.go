package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/launchhook"
)

// resumeBuildDeps adapts the Node's resume command construction and report
// orchestration capabilities to the execution-domain herdr.BuildDeps /
// herdr.ResumeDeps ports. Package-level shell vars that tests swap
// (herdrPaneShell, herdrRestoreShells) are read through methods so a test
// reassignment is seen at call time rather than captured at construction.
type resumeBuildDeps struct{ n *Node }

var (
	_ herdr.BuildDeps  = resumeBuildDeps{}
	_ herdr.ResumeDeps = resumeBuildDeps{}
)

func (d resumeBuildDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }

func (d resumeBuildDeps) Bin() string  { return d.n.bin }
func (d resumeBuildDeps) Home() string { return d.n.home }
func (d resumeBuildDeps) Dir() string  { return d.n.dir }

func (d resumeBuildDeps) PSQuote(s string) string { return powerShellQuote(s) }

func (d resumeBuildDeps) LauncherQ(name string, q func(string) string) string {
	return d.n.launcherCommandQ(name, q)
}
func (d resumeBuildDeps) LauncherIn(name, dir string, q func(string) string) string {
	return d.n.launcherCommandIn(name, dir, q)
}
func (d resumeBuildDeps) CommandInProfile(cmd, dir string, q func(string) string) string {
	return commandInProfile(cmd, dir, q)
}

func (d resumeBuildDeps) PluginDir() string     { return d.n.pluginDir() }
func (d resumeBuildDeps) WriteMCPConfig() error { return d.n.writeAgentMCPConfig() }
func (d resumeBuildDeps) MCPConfigPath() string { return d.n.agentMCPConfig() }
func (d resumeBuildDeps) AllowedTools(plugin string) string {
	return d.n.agentAllowedToolsWith(plugin)
}
func (d resumeBuildDeps) ReadonlyHooksPlugin() string { return d.n.readonlyHooksPlugin() }
func (d resumeBuildDeps) MCPSuffix(spec herdr.Launch, q func(string) string) string {
	return d.n.agentMCPCommandSuffix(spec, q)
}

func (d resumeBuildDeps) LocalEnvironment(name, value, command string) string {
	return localEnvironment(name, value, command)
}
func (d resumeBuildDeps) AgentCommand(cmd string, q func(string) string, shells ...string) string {
	return d.n.agentCommand(cmd, q, shells...)
}
func (d resumeBuildDeps) AgentStartCommand(cmd string, q func(string) string, shells ...string) string {
	return d.n.agentStartCommand(cmd, q, shells...)
}

func (d resumeBuildDeps) RestoreShells(home string) []string { return herdrRestoreShells(home) }
func (d resumeBuildDeps) PaneShell() string                  { return herdrPaneShell() }
func (d resumeBuildDeps) PSPane(shells ...string) bool       { return powerShellPane(shells...) }

func (d resumeBuildDeps) ValidModes(mode, effort string) error { return validModes(mode, effort) }
func (d resumeBuildDeps) ModeFlags(mode, effort string) string { return modeFlags(mode, effort) }
func (d resumeBuildDeps) PlanThenFlags(mode, then string) string {
	return planThenFlags(mode, then)
}

func (d resumeBuildDeps) OmpKnownFile(id string) string { return d.n.ompKnownFile(id) }
func (d resumeBuildDeps) LocalInvocation(program string, q func(string) string) string {
	return localInvocation(program, q)
}
func (d resumeBuildDeps) CodexLauncher(name string, q func(string) string) string {
	return d.n.herdrCodexLauncher(name, q)
}
func (d resumeBuildDeps) CodexTaskFlags(text string, q func(string) string) string {
	return codexTaskFlags(text, q)
}
func (d resumeBuildDeps) WorkAgent(kind string) (string, string, bool) {
	return workAgent(kind)
}
func (d resumeBuildDeps) WorkAgentCommand(launcher, program, model, effort, mode string) string {
	return workAgentCommand(launcher, program, model, effort, mode)
}
func (d resumeBuildDeps) WorkAgentResume(kind, cmd, id string) string {
	return workAgentResume(kind, cmd, id)
}
func (d resumeBuildDeps) AgyPaneLauncherQ(launcher string, q func(string) string) string {
	return d.n.agyPaneLauncherQ(launcher, q)
}
func (d resumeBuildDeps) AgyRuntimeModelEffort(launcher, model, effort string) (string, string) {
	return d.n.agyRuntimeModelEffort(launcher, model, effort)
}
func (d resumeBuildDeps) HerdrAgentName(kind string) string { return herdrAgentName(kind) }
func (d resumeBuildDeps) WithHerdrAgent(agent, cmd string) string {
	return withHerdrAgent(agent, cmd)
}
func (d resumeBuildDeps) TakesAssign(shells ...string) bool { return takesAssign(shells...) }

func (d resumeBuildDeps) RuntimeIDMatch(id string) bool { return runtimeIDRe.MatchString(id) }

// --- ResumeDeps: shared node state and host seams -------------------------

func (d resumeBuildDeps) LockNode()   { d.n.mu.Lock() }
func (d resumeBuildDeps) UnlockNode() { d.n.mu.Unlock() }

func (d resumeBuildDeps) Launches() map[string]herdr.Launch { return d.n.launches }

func (d resumeBuildDeps) EnsureLaunches() {
	if d.n.launches == nil {
		d.n.launches = map[string]claudeLaunch{}
	}
}

func (d resumeBuildDeps) ResumeLock(pane string) func() { return d.n.resumes.Lock(pane) }

func (d resumeBuildDeps) AgyConversation(id, pane string) string {
	return d.n.agyConversation(id, pane)
}
func (d resumeBuildDeps) NoteAgyConversationMode(id, conversation, mode string) {
	d.n.noteAgyConversationMode(id, conversation, mode)
}
func (d resumeBuildDeps) EnsureAgyHooksForLaunch() { d.n.ensureAgyHooksForLaunch() }

func (d resumeBuildDeps) HookConfigured() bool { return launchhook.Configured(nil) }
func (d resumeBuildDeps) HookEnvVar() string   { return launchhook.EnvVar }
func (d resumeBuildDeps) RefuseBareResumeArgv() []string {
	return launchhook.RefuseBareResumeArgv()
}
func (d resumeBuildDeps) IsManagedLauncher(name string) bool {
	_, ok := d.n.managedLauncher(name)
	return ok
}

func (d resumeBuildDeps) WaitAdd(delta int) { d.n.resumeWait.Add(delta) }
func (d resumeBuildDeps) WaitDone()         { d.n.resumeWait.Done() }

func (d resumeBuildDeps) HerdrPaneReporter(pane string) (herdr.ResumeReporter, bool) {
	h, ok := d.n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil || host.ParsePane(pane).Kind != host.Herdr {
		return nil, false
	}
	return h, true
}

func (d resumeBuildDeps) UpdatePersonaTabMove(ctx context.Context, r herdr.ResumeReporter, pane, prevID, newID string) {
	d.n.updatePersonaTabOnSessionMove(ctx, r.(*herdrHost), pane, prevID, newID)
}

// DroppedResumeSeen / MarkDroppedResume operate on n.droppedResume; the H
// caller holds LockNode, matching the original warnDroppedResume critical
// section.
func (d resumeBuildDeps) DroppedResumeSeen(server string) bool {
	return d.n.droppedResume[server]
}
func (d resumeBuildDeps) MarkDroppedResume(server string) {
	if d.n.droppedResume == nil {
		d.n.droppedResume = map[string]bool{}
	}
	d.n.droppedResume[server] = true
}
