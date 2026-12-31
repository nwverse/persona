package agymodels

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// modelRunAgyCold executes a single isolated turn via `agy --input-format stream-json --output-format stream-json`.
func (r *Runs) modelRunAgyCold(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error) (proto.ModelRunAnswer, error) {
	ctx, facts, finish := r.resolver.Resolve(ctx, p, builtinAgyBacked)
	if finish != nil {
		defer finish()
	}
	return r.modelRunAgyColdFacts(ctx, p, builtinAgyBacked, timedOut, facts)
}

func (r *Runs) modelRunAgyColdFacts(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error, facts Facts) (proto.ModelRunAnswer, error) {
	dir, err := modelpool.NewRunDir()
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(dir)

	home, defaultDataRoot := facts.home, facts.dataRoot
	realDataRoot, sourceHome := defaultDataRoot, home
	provider := ""
	profileIDValue, isProfile := profileID(p.Launcher)
	if isProfile {
		env, err := profile.EnabledEnv(home, profileIDValue)
		if err != nil {
			return proto.ModelRunAnswer{}, err
		}
		realDataRoot, sourceHome = env["ANTIGRAVITY_CLI_CONFIG_DIR"], ""
	} else if facts.channel.registered && facts.channel.ready {
		managedEnv, selected := facts.channel.env, facts.channel.provider
		provider = selected
		realDataRoot, sourceHome = modelpool.AgyDataRootForEnv(managedEnv, home, defaultDataRoot)
	}
	var agyCatalog []proto.AgentModel
	if !p.Orchestrator.Empty() {
		agyCatalog = r.resolver.OrchestratorCatalog(ctx, p.Launcher)
	}
	settingsPath, err := modelpool.WriteAgyModelRunFiles(dir, realDataRoot, p.System, provider, p.Orchestrator, agyCatalog)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	// Pass the user prompt via NDJSON on stdin (`--input-format stream-json`) so prompt text never appears on argv or
	// in process listings (`ps`), avoids ARG_MAX limits on large payloads, and guarantees a single turn (1 line + EOF).
	if isProfile {
		return r.modelRunAgyProfileCold(ctx, p, profileIDValue, dir, realDataRoot, settingsPath, timedOut, facts)
	}
	inPath, err := writeTempFile(dir, "input.ndjson", string(agentexec.AgyModelRunInput(p.Prompt)))
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}

	launcherCmd := facts.launcherCommand
	target := agygeminidir.Shell(launcherCmd)
	if builtinAgyBacked {
		bin := facts.builtinBin
		if bin == "" {
			return proto.ModelRunAnswer{}, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
		}
		target = agygeminidir.Binary(bin)
		launcherCmd = scriptPath(bin)
		if runtime.GOOS == "windows" {
			launcherCmd = "& " + launcherCmd
		}
	}

	runCold := func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
		params := p
		if !includeEffort {
			params.Effort = ""
		}
		args := append(iso.TopArgs(), agentexec.AgyModelRunArgs(params, settingsPath, modelpool.AgyModelRunAgentName)...)
		for i, arg := range args {
			if arg == settingsPath || arg == iso.GeminiDir() {
				args[i] = scriptPath(arg)
			} else {
				args[i] = hostproc.LocalShellQuote(arg)
			}
		}
		// The login shell sources ~/.zshrc with the user's HOME; agy gets its own folder by flag (or a replaced HOME on
		// its invocation only), so it reads no global hooks/MCP/skills from ~/.gemini/config and persists nothing into
		// the real ~/.gemini/antigravity-cli. The updater stays off (matching the warm path), so cold runs never spawn
		// `agy --bg-updater` and `agy --version` child processes.
		script := "cd " + scriptPath(dir) + " && export AGY_CLI_DISABLE_AUTO_UPDATE=true"
		if a := agy.FileSignInAssignment(iso.DataDir()); a != "" {
			script += " " + a
		}
		script += " && "
		if !iso.ByFlag() {
			script += "HOME=" + scriptPath(iso.Home()) + " "
		}
		script += launcherCmd + " " + strings.Join(args, " ") + " < " + scriptPath(inPath)
		runCtx, cancelRun := context.WithCancelCause(ctx)
		defer cancelRun(nil)

		cmd := loginShellCmd(runCtx, facts, script, true)
		if runtime.GOOS == "windows" {
			input, openErr := os.Open(inPath)
			if openErr != nil {
				return proto.ModelRunAnswer{}, false, openErr
			}
			defer input.Close()
			cmd = loginShellCmd(runCtx, facts, agy.PowerShellFileSignIn(iso.DataDir(), hostproc.LocalEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", launcherCmd+" "+strings.Join(args, " "))), true)
			cmd.Dir, cmd.Stdin = dir, input
			env := modelswitchWithoutEnv(cmd.Environ(), []string{"AGY_CLI_DISABLE_AUTO_UPDATE"})
			env = append(env, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
			if !iso.ByFlag() {
				env = append(modelswitchWithoutEnv(env, []string{"HOME", "USERPROFILE"}), "HOME="+iso.Home(), "USERPROFILE="+iso.Home())
			}
			cmd.Env = agy.WithFileSignIn(env, iso.DataDir())
		}
		if srcEnv := modelswitch.ModelSourceEnvironment(sourceproxy.BackgroundSource(p.Purpose), r.nodeBin); len(srcEnv) > 0 {
			cmd.Env = append(cmd.Environ(), srcEnv...)
		}
		if env, ok := sourceproxy.ApplyLazyEnv(r.resolver.ColdSourceProxy(), cmd.Environ(), sourceproxy.BackgroundSource(p.Purpose)); ok {
			cmd.Env = env
		}
		return r.runAgyModelCommandInDetailed(runCtx, cancelRun, cmd, p, iso.Home(), timedOut)
	}

	return r.runAgyColdIsolated(ctx, p, dir, realDataRoot, sourceHome, target, runCold, facts)
}

// runAgyColdIsolated prepares the run's agy folder (by flag when the agy takes it), runs, repeats once without the
// optional effort agy refused, and once under a replaced HOME when the agy refused the folder flag.
func (r *Runs) runAgyColdIsolated(ctx context.Context, p proto.ModelRunParams, dir, realDataRoot, sourceHome string, target agygeminidir.Target,
	run func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error), facts Facts) (proto.ModelRunAnswer, error) {
	byFlag := agygeminidir.Takes(ctx, target, func(ctx context.Context, t agygeminidir.Target) (string, bool) {
		return r.runAgyGeminiDirProbe(ctx, t, facts)
	})
	return modelpool.RunAgyColdIsolated(ctx, p, byFlag, agygeminidir.ErrRefused,
		func(byFlag bool) (agygeminidir.Isolation, error) {
			return agygeminidir.Prepare(dir, realDataRoot, sourceHome, agy.SignInFiles, byFlag)
		},
		func() { agygeminidir.Forget(target) },
		run,
	)
}

// runAgyGeminiDirProbe asks the target's agy for its `acp --help` (agygeminidir.Takes), a shell launcher through the
// login shell as a run starts it.
func (r *Runs) runAgyGeminiDirProbe(ctx context.Context, t agygeminidir.Target, facts Facts) (string, bool) {
	pctx, cancel := agygeminidir.ProbeContext(ctx)
	defer cancel()
	cmd := loginShellCmd(pctx, facts, "export AGY_CLI_DISABLE_AUTO_UPDATE=true && "+t.Command()+" acp --help </dev/null", true)
	if t.Bin() != "" {
		cmd = exec.CommandContext(pctx, t.Bin(), "acp", "--help")
		cmd.Env, cmd.Dir = append(modelswitchWithoutEnv(os.Environ(), []string{"AGY_CLI_DISABLE_AUTO_UPDATE"}), "AGY_CLI_DISABLE_AUTO_UPDATE=true"), os.TempDir()
		armProcessGroup(cmd)
	} else if runtime.GOOS == "windows" {
		cmd = loginShellCmd(pctx, facts, hostproc.LocalEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", t.Command()+" acp --help"), true)
	}
	return agygeminidir.Run(pctx, cmd)
}

func (r *Runs) modelRunAgyProfileCold(ctx context.Context, p proto.ModelRunParams, id, dir, realDataRoot, settingsPath string, timedOut error, facts Facts) (proto.ModelRunAnswer, error) {
	bin := facts.builtinBin
	if bin == "" {
		return proto.ModelRunAnswer{}, errors.New("model.run: Antigravity CLI executable not found")
	}
	run := func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
		params := p
		if !includeEffort {
			params.Effort = ""
		}
		runCtx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		cmd := exec.CommandContext(runCtx, bin, append(iso.TopArgs(), agentexec.AgyModelRunArgs(params, settingsPath, modelpool.AgyModelRunAgentName)...)...)
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(agentexec.AgyModelRunInput(p.Prompt))
		cmd.Env = agyProfileIsolatedEnv(cmd.Environ(), iso, id)
		armProcessGroup(cmd)
		return r.runAgyModelCommandInDetailed(runCtx, cancel, cmd, p, iso.Home(), timedOut)
	}
	return r.runAgyColdIsolated(ctx, p, dir, realDataRoot, "", agygeminidir.Binary(bin), run, facts)
}

func (r *Runs) runAgyModelCommandInDetailed(ctx context.Context, cancel context.CancelCauseFunc, cmd *exec.Cmd, p proto.ModelRunParams, isoHome string, timedOut error) (proto.ModelRunAnswer, bool, error) {
	deps := modelpool.NewAgyRunDeps(
		r.sanitizer.SummarizeOutput,
		func(s string) string { return r.sanitizer.RedactAndClip(s, 400) },
		agygeminidir.Refused,
		agygeminidir.ErrRefused,
		func(launcher string, runErr error, output string) error {
			return agyIsolatedHomeNotFoundError(launcher, runErr, output, r.sanitizer)
		},
	)
	return modelpool.RunAgyModelCommandInDetailed(ctx, cancel, cmd, p, isoHome, timedOut, deps)
}

func modelswitchWithoutEnv(env, clear []string) []string {
	return modelswitch.WithoutEnv(env, clear)
}
