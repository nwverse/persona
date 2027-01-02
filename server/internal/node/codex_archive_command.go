package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
)

func (n *Node) archives() startflow.Archive {
	return startflow.NewArchive(n, assistantRuntimeDriver{n}, &n.panes, n)
}

// CodexThread is the Codex home and thread of session id: a source the registry knows (an app-server's thread, a
// history row), or a herdr pane's thread in the default home, by its rollout.
func (n *Node) CodexThread(id string) (home, thread string, ok bool) {
	if n.codexPool != nil {
		if src, known := n.codexPool.Source(id); known {
			return src.Home(), src.Thread(), true
		}
	}
	if a, live := n.agent(id); live && a.Agent != "codex" {
		return "", "", false
	}
	if home := canonicalCodexHome(n.codexHome(), n.home); home != "" && codexhistory.RolloutPath(home, id) != "" {
		return home, id, true
	}
	return "", "", false
}

func (n *Node) codexArchiveSafeCmd(ctx context.Context, launcher, home, sub, thread string) (*exec.Cmd, bool, error) {
	if runtime.GOOS == "windows" || filepath.IsAbs(launcher) {
		return nil, false, nil
	}
	argv, ok := n.codexCommands().Launcher(ctx, launcher)
	shellEnv := func() map[string]string {
		if p, err := n.keptProbe(ctx, ""); err == nil {
			return p.Shell
		}
		return nil
	}
	bin, cmdArgs, env, handled, err := codexwrapper.PlanCodexArchiveDirect(
		argv, ok, n.handoff().CanonicalTarget, shellEnv, sub, thread, os.Environ(), n.handoff().LookupPATH(),
	)
	if !handled || err != nil {
		return nil, handled, err
	}
	cmd := exec.CommandContext(ctx, bin, cmdArgs...)
	cmd.Dir, cmd.Env = home, identity.Environment(env, "CODEX_HOME="+home)
	return cmd, true, nil
}

// codexArchiveCommand runs `codex archive|unarchive <thread>` for home and returns its output; a variable for tests.
var codexArchiveCommand = func(ctx context.Context, n *Node, launcher, home, sub, thread string) ([]byte, error) {
	if cmd, handled, err := n.codexArchiveSafeCmd(ctx, launcher, home, sub, thread); handled {
		if err != nil {
			return nil, err
		}
		killGroupOnCancel(cmd)
		return cmd.CombinedOutput()
	}
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, shell, shellFlag(shell), codexwrapper.CodexSubcommandShell(n.launcherConfig().LauncherCommand(launcher), sub), "persona", thread)
	if runtime.GOOS == "windows" {
		cmd = shellCLICommand(ctx, shell, n.launcherConfig().LauncherCommand(launcher)+" "+sub, []string{thread})
	}
	cmd.Dir = home
	cmd.Env = identity.Environment(os.Environ(), "CODEX_HOME="+home)
	killGroupOnCancel(cmd)
	return cmd.CombinedOutput()
}

// CodexArchiveCLI archives or restores thread with the codex command: the launcher the session was started with when
// a resume would use it (an alias of codex in this home, not one on another app-server), else plain codex;
// CODEX_HOME is the thread's home either way.
func (n *Node) codexArchiveCLI(ctx context.Context, id, home, thread string, archive bool) error {
	launcher := n.handoff().ResumeLauncher(ctx, "codex")
	if st, mine := n.state.Get(id); mine && st.Launcher() != "" {
		// A managed launcher (personad launch) runs its own words, not the shell's codex: plain codex instead.
		if _, managed := n.managed.Launcher(st.Launcher()); !managed {
			launcher = n.handoff().ResumeLauncher(ctx, st.Launcher())
		}
	}
	if launcher == "" {
		return errors.New("codex archive: refusing wrapper that overrides CODEX_HOME or --remote without a verified native binary")
	}
	cctx, cancel := context.WithTimeout(ctx, codexdaemon.ArchiveTimeout)
	defer cancel()
	out, err := codexArchiveCommand(cctx, n, launcher, home, codexArchiveVerb(archive), thread)
	if err == nil {
		return nil
	}
	text := strings.TrimSpace(string(out))
	if strings.Contains(text, "unrecognized subcommand") {
		return errCodexNoArchiveCLI
	}
	if text != "" {
		return errors.New(lastLines(text, 3))
	}
	return err
}

func (n *Node) archivedRollout(id string) bool {
	home, _, ok := n.CodexThread(id)
	return ok && codexArchived(home, n.identityReader().Path(id))
}

// codexArchived: the rollout at path is in home's archived_sessions (both resolved: a home named through a link).
func codexArchived(home, path string) bool {
	return localpath.ResolveExisting(filepath.Dir(path), filepath.EvalSymlinks) == localpath.ResolveExisting(filepath.Join(home, "archived_sessions"), filepath.EvalSymlinks)
}

func (n *Node) ArchiveCodex(ctx context.Context, id, home, thread string, archive bool) (inputwire.ArchiveResult, error) {
	c := n.codexPool.ArchiveServer(id, home)
	path := codexhistory.RolloutPath(home, thread)
	if path == "" && (c == nil || !archive) {
		// A thread with no rollout yet is only on its app-server, which writes one when it archives it.
		return startflow.ArchiveUnsupported("no Codex rollout for this session"), nil
	}
	if path != "" && codexArchived(home, path) == archive {
		return inputwire.ArchiveResult{Native: startflow.NativeArchiveDone, Already: true}, nil
	}
	if archive && n.codexPool.ArchiveBusy(id, c, thread) {
		return inputwire.ArchiveResult{}, sessionexec.Refusal(startflow.NativeArchiveBusy, "the agent is working: it is archived in Codex once it stops", nil)
	}
	// Never from under an open terminal: a pane still running it (its TUI would lose the thread, on a shared daemon
	// too), or, from the command line, any Codex process holding the rollout (or processes that could not be read).
	if archive {
		a, live := n.panes.View().AgentOK(id)
		if (live && a.Agent == "codex") || (c == nil && n.codexPool != nil && n.handoff().HeldNow(path)) {
			return inputwire.ArchiveResult{}, sessionexec.Refusal(startflow.NativeArchiveLive, "Codex still has this session open: it is archived in Codex once that Codex exits", nil)
		}
	}
	via := "app_server"
	var err error
	if c != nil {
		err = n.codexPool.ArchiveOnServer(ctx, c, thread, archive)
	} else {
		via = "cli"
		err = n.codexArchiveCLI(ctx, id, home, thread, archive)
	}
	// What Codex did is what its files say: an error after the move (a lost answer) is still done, and a call that
	// "succeeded" without moving anything is not.
	after := codexhistory.RolloutPath(home, thread)
	moved := after != "" && codexArchived(home, after) == archive
	n.codexPool.Notify()
	switch {
	case moved:
		if err != nil {
			n.logf("codex %s: %s answered %v, but the rollout moved", id, codexdaemon.ArchiveMethod(archive), err)
		}
		return inputwire.ArchiveResult{Native: startflow.NativeArchiveDone, Via: via}, nil
	case errors.Is(err, errCodexNoArchiveCLI):
		return startflow.ArchiveUnsupported("this Codex has no archive command (update Codex)"), nil
	case err != nil:
		return inputwire.ArchiveResult{}, sessionexec.Refusal(startflow.NativeArchiveFailed, "Codex did not "+codexArchiveVerb(archive)+" it: "+err.Error(), nil)
	default:
		return inputwire.ArchiveResult{}, sessionexec.Refusal(startflow.NativeArchiveFailed, "Codex answered, but the session is not "+codexArchiveVerb(archive)+"d", nil)
	}
}

func codexArchiveVerb(archive bool) string {
	if archive {
		return "archive"
	}
	return "unarchive"
}

// errCodexNoArchiveCLI: the codex command has no archive / unarchive subcommand (older than them).
var errCodexNoArchiveCLI = errors.New("codex has no archive command")
