package readonlyreport

import (
	"context"
	"os/exec"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

// Programs resolves the executable and shell wrappers discovered on this machine.
type Programs interface {
	CodexCanonicalBin() string
	CodexScriptRemote(string, []string) bool
	CodexScriptProgram(string) (string, string, bool)
	CodexWrapperDoubt(string, []string, bool) (string, string)
}
type Launch struct {
	managed   *machineops.ManagedLaunchers
	home, bin string
	programs  Programs
}

func NewLaunch(managed *machineops.ManagedLaunchers, home, bin string, programs Programs) Launch {
	return Launch{managed, home, bin, programs}
}

func (n Launch) UnavailableReason(goos, launcher string, argv []string, mode string, enforced bool) string {
	managed, _ := n.managed.Launcher(launcher)
	return UnavailableReason(goos, codex.ModeIsReadOnly(mode) || enforced, n.bin,
		codexstart.OnRemote(argv) || n.programs.CodexScriptRemote(launcher, argv), codexstart.OnRemote(managed.Args), launchhook.Configured(nil))
}

type AgyDiscovery interface {
	EnsureLaunchersLoaded(context.Context)
	AgyLaunchCommand(context.Context, string) string
}

func agyCanonicalShellOverridden(ctx context.Context, discovery AgyDiscovery) bool {
	discovery.EnsureLaunchersLoaded(ctx)
	failed, shellTaken, agyBin := mprobe.DefaultDiscovery.AgyCanonicalState("agy")
	if failed || shellTaken || launchers.AgyPathPlanUnsupported(agyBin) {
		return true
	}
	if p, err := exec.LookPath("agy"); err == nil && p != agyBin && launchers.AgyPathPlanUnsupported(p) {
		return true
	}
	return false
}

// AgyPlanStartAllowed reports whether a new terminal Antigravity start on launcher can safely run with --mode plan.
// Launchers carrying conflicting permission flags or opaque custom scripts/aliases are refused fail-closed.
func (n Launch) AgyPlanStartAllowed(ctx context.Context, launcher string, argv []string, discovery AgyDiscovery) bool {
	if panebind.AgyPlanArgvConflict(argv) {
		return false
	}
	if panebind.AgyPlanArgvConflict(strings.Fields(discovery.AgyLaunchCommand(ctx, launcher))) {
		return false
	}
	if l, ok := n.managed.Launcher(launcher); ok {
		return !panebind.AgyPlanArgvConflict(l.Args) && !agyCanonicalShellOverridden(ctx, discovery)
	}
	if launcher == "" || launcher == "agy" || strings.HasPrefix(launcher, profile.Prefix) {
		return mprobe.DefaultDiscovery.ScriptPath(launcher) == "" && !agyCanonicalShellOverridden(ctx, discovery)
	}
	return false
}

func (n Launch) codexArgvScriptReadonlyUnsupported(launcher string, argv []string) bool {
	if _, managed := n.managed.Launcher(launcher); managed {
		return false
	}
	return codexwrapper.CodexArgvScriptReadonlyUnsupported(launcher, codexwrapper.CodexShimArgv(argv, mprobe.DefaultDiscovery.ScriptPath("codex")), n.bin, codexdiscovery.IsCLIExecutable, launchers.CodexPathReadonlyUnsupported,
		func(p string) (bool, bool, bool, bool) { return launchers.CodexScriptStaticAudit(p, n.home) },
		n.programs.CodexScriptProgram, mprobe.DefaultDiscovery.ScriptPath(launcher), n.cachedCodexReadonlyUnsupported("codex"), n.programs.CodexCanonicalBin())
}

// CodexArgs constrains a terminal Codex without changing other modes or the launcher's own arguments.
func (n Launch) CodexArgs(launcher string, argv []string, mode string) ([]string, error) {
	if !codex.ModeIsReadOnly(mode) {
		return argv, nil
	}
	if l, ok := n.managed.Launcher(launcher); ok {
		// Managed arguments are prepended later by `personad launch`; checking its wrapper argv alone misses them.
		if codexwrapper.CodexReadonlyConflict(l.Args) {
			return nil, n.codexReadonlyRefusal(launcher, "", "")
		}
	}
	if codexwrapper.CodexReadonlyConflict(argv) {
		return nil, n.codexReadonlyRefusal(launcher, "", "")
	}
	if n.codexArgvScriptReadonlyUnsupported(launcher, argv) {
		reason, script := n.programs.CodexWrapperDoubt(launcher, argv, true)
		return nil, n.codexReadonlyRefusal(launcher, reason, script)
	}
	// Codex 0.167 no longer accepts the thread API's legacy "untrusted" CLI policy.
	// "never" disallows approval-based escalation out of the read-only sandbox.
	return append(slices.Clone(codexwrapper.CodexShimArgv(argv, mprobe.DefaultDiscovery.ScriptPath("codex"))), codex.SpecFor(codex.CapabilityReadOnly).CLIReadOnlyArgs()...), nil
}

// codexReadonlyRefusal lists alternatives whose discovered arguments can accept the same read-only constraint.
func (n Launch) codexReadonlyRefusal(launcher, reason, script string) error {
	discovered := mprobe.DefaultDiscovery.CodexMap()
	var names []string
	plain := false
	for name, argv := range discovered {
		if name == launcher || len(argv) == 0 || codexwrapper.CodexReadonlyConflict(argv) {
			continue
		}
		if l, ok := n.managed.Launcher(name); ok && (l.Withheld || l.AgentType() != "codex" || codexwrapper.CodexReadonlyConflict(l.Args)) {
			continue
		}
		if n.codexArgvScriptReadonlyUnsupported(name, argv) {
			continue
		}
		if name == "codex" {
			plain = true
		} else {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if plain {
		names = append([]string{"codex"}, names...)
	}
	return codexwrapper.CodexWrapperError("readonly_unsupported", reason, script, strings.Join(names, ","))
}

// WithManagedCodexReadonly reports managed conflicts from the node's catalog without pulling credentials.
func (n Launch) WithManagedCodexReadonly(list []proto.Launcher) []proto.Launcher {
	var blocked []string
	for _, l := range n.managed.CatalogEntries() {
		if l.AgentType() == "codex" && codexwrapper.CodexReadonlyConflict(l.Args) {
			blocked = append(blocked, l.Name)
		}
	}
	if len(blocked) == 0 {
		return list
	}
	list = slices.Clone(list)
	slices.Sort(blocked)
	for _, name := range blocked {
		if i := slices.IndexFunc(list, func(l proto.Launcher) bool { return l.Name == name }); i >= 0 {
			list[i].ReadonlyUnsupported = true
		} else {
			list = append(list, proto.Launcher{Name: name, Source: "persona", Agent: "codex", ReadonlyUnsupported: true})
		}
	}
	return list
}

func (n Launch) cachedCodexReadonlyUnsupported(name string) bool {
	for _, l := range mprobe.DefaultDiscovery.List() {
		if l.Name == name && l.Agent == "codex" && l.ReadonlyUnsupported {
			return true
		}
	}
	return false
}
