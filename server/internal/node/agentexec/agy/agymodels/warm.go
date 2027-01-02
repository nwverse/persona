package agymodels

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// modelRunAgyWarm attempts an Antigravity model.run request via the warm `agy acp` worker of its process key.
// handled == false means the caller should transparently fall back to the cold run.
func (r *Runs) modelRunAgyWarm(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error) (ans proto.ModelRunAnswer, handled bool, err error) {
	ctx, facts, finish := r.resolver.Resolve(ctx, p, builtinAgyBacked)
	if finish != nil {
		defer finish()
	}
	return r.modelRunAgyWarmFacts(ctx, p, builtinAgyBacked, timedOut, facts)
}

func (r *Runs) modelRunAgyWarmFacts(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error, facts Facts) (ans proto.ModelRunAnswer, handled bool, err error) {
	if !p.Orchestrator.Empty() {
		return proto.ModelRunAnswer{}, false, nil
	}
	key, launch, p, ok, keyErr := r.agyWarmKeyForFacts(ctx, p, builtinAgyBacked, facts)
	if keyErr != nil {
		return proto.ModelRunAnswer{}, true, keyErr
	}
	if !ok {
		return proto.ModelRunAnswer{}, false, nil
	}
	// Guardrail ④ parity: when both Model and Effort are given and conflict (e.g. `gemini-4-hydrogen-low` + `medium`),
	// fall back to cold CLI so conflict errors match `--model ... conflicts with --effort=...` identically.
	// Best-effort optional effort (e.g. DisableThinking / "off" -> "low") yields to the model's built-in suffix instead.
	if p.Model != "" && p.Effort != "" {
		if me := agy.ModelEffort(p.Model); me != "" && !strings.EqualFold(me, p.Effort) {
			if p.EffortOptional {
				p.Effort = ""
			} else {
				return proto.ModelRunAnswer{}, false, nil
			}
		}
	}

	pool := r.agyPool()
	launcherKey := key.Proc().LauncherKey()
	binary := sync.OnceValue(func() [32]byte {
		target, err := r.agyWarmTarget(ctx, p, builtinAgyBacked, launch, facts)
		if err != nil {
			return [32]byte{}
		}
		path := target.Bin()
		if path == "" {
			probeCtx, cancel := agygeminidir.ProbeContext(ctx)
			defer cancel()
			path, _ = facts.binary(probeCtx, false, p.Launcher)
		}
		return modelpool.AgyBinaryFingerprint(path)
	})
	if pool.StillUnsupported(launcherKey, binary) {
		return proto.ModelRunAnswer{}, false, nil
	}
	worker, toDestroy, acquireGen, acquired := pool.acquire(key, p.Prompt)
	if !acquired {
		return proto.ModelRunAnswer{}, false, nil
	}
	if toDestroy != nil {
		toDestroy.Destroy()
	}

	keepWorker := false
	countRequest := false
	defer func() {
		pool.Pool.Release(key.Proc(), acquireGen, worker, keepWorker, countRequest)
	}()

	if worker == nil {
		generation := binary()
		var startOutcome int
		worker, startOutcome, err = r.startAgyWarmWorker(ctx, p, builtinAgyBacked, key, launch, pool.Grace(), facts)
		switch startOutcome {
		case warmStartOK:
			if !pool.Pool.SetActive(key.Proc(), acquireGen, worker) {
				// Pool closed or profile drained concurrently during startup.
				return proto.ModelRunAnswer{}, false, nil
			}
		case warmStartUnsupported:
			pool.MarkUnsupported(launcherKey, generation)
			return proto.ModelRunAnswer{}, false, nil
		case warmStartFallbackNoCache:
			return proto.ModelRunAnswer{}, false, nil
		case warmStartTimeout:
			return proto.ModelRunAnswer{}, true, timedOut
		case warmStartError:
			return proto.ModelRunAnswer{}, true, err
		}
	} else if !pool.Pool.SetActive(key.Proc(), acquireGen, worker) {
		return proto.ModelRunAnswer{}, false, nil
	}

	ans, fallback, keep, counted, turnErr := worker.RunTurn(ctx, p, timedOut, func(cmds []string) {
		pool.RecordCommands(key.Proc().LauncherKey(), cmds)
	})
	keepWorker = keep
	countRequest = counted
	if fallback {
		return proto.ModelRunAnswer{}, false, nil
	}
	return ans, true, turnErr
}

const (
	warmStartOK = iota
	warmStartUnsupported
	warmStartFallbackNoCache
	warmStartTimeout
	warmStartError
)

func (r *Runs) startAgyWarmWorker(
	ctx context.Context,
	p proto.ModelRunParams,
	builtinAgyBacked bool,
	key modelpool.WarmKey,
	launch modelpool.Launch,
	stopGrace time.Duration,
	facts Facts,
) (*modelpool.AgyWorker, int, error) {
	workerDir, err := modelpool.NewRunDir()
	if err != nil {
		return nil, warmStartError, err
	}
	cleanupDir := true
	defer func() {
		if cleanupDir {
			_ = os.RemoveAll(workerDir)
		}
	}()

	wsDir := filepath.Join(workerDir, "ws")
	agentDir := filepath.Join(wsDir, ".agents", "agents", modelpool.AgyModelRunAgentName)
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return nil, warmStartError, err
	}
	if _, err := writeTempFile(agentDir, "agent.md", modelpool.AgyWarmAgentMarkdown()); err != nil {
		return nil, warmStartError, err
	}

	target, err := r.agyWarmTarget(ctx, p, builtinAgyBacked, launch, facts)
	if err != nil {
		return nil, warmStartFallbackNoCache, nil
	}
	iso, err := agygeminidir.Prepare(workerDir, key.RealDataRoot(), launch.SourceHome(), agy.SignInFiles, agygeminidir.Takes(ctx, target, func(ctx context.Context, t agygeminidir.Target) (string, bool) {
		return r.runAgyGeminiDirProbe(ctx, t, facts)
	}))
	if err != nil {
		return nil, warmStartError, err
	}
	isoData := iso.DataDir()
	// `agy acp` ignores the top-level --settings, so the worker's settings live in its own data directory.
	if err := os.WriteFile(filepath.Join(isoData, "settings.json"), launch.SettingsJSON(), 0o600); err != nil {
		return nil, warmStartError, err
	}

	cmd, err := r.buildAgyWarmCmdFacts(ctx, p, builtinAgyBacked, launch, wsDir, iso, facts)
	if err != nil {
		return nil, warmStartFallbackNoCache, nil
	}

	w := modelpool.NewAgyWorker(key,
		modelpool.WithAgyDirs(workerDir, wsDir, iso.Home(), isoData),
		modelpool.WithAgyStopGrace(stopGrace),
		modelpool.WithAgyOutputSanitizer(r.sanitizer),
	)
	if err := w.Start(cmd); err != nil {
		return nil, warmStartFallbackNoCache, nil
	}
	cleanupDir = false

	initRaw, initRPCErr, initErr := w.Call(ctx, "initialize", acpInitializeParams{
		ProtocolVersion:    1,
		ClientCapabilities: struct{}{},
		ClientInfo:         acpClientInfo{Name: "persona", Version: "model-run"},
	}, w.StartupAuthCh())
	if initErr != nil || initRPCErr != nil {
		authHit := w.SawStartupAuth()
		w.Destroy()
		stderr := w.StderrText()
		if authHit || modelpool.AgyAuthError(initRPCErr.Code(), initRPCErr.Message(), initRPCErr.Data()) || modelpool.IsAgyLoggedOut(stderr) {
			return nil, warmStartFallbackNoCache, nil
		}
		if modelpool.AgyTimeout(ctx, initErr) {
			return nil, warmStartTimeout, nil
		}
		if iso.ByFlag() && agygeminidir.Refused(stderr) {
			// An agy older than the cached probe answer: ask it again; this request runs cold.
			agygeminidir.Forget(target)
			return nil, warmStartFallbackNoCache, nil
		}
		if modelpool.AgyPermanentUnsupported(initRPCErr.Code(), initRPCErr.Message(), stderr) {
			return nil, warmStartUnsupported, nil
		}
		if w.ISOHome() != "" && (initRPCErr == nil || initRPCErr.Code() == modelpool.RPCCodeStdoutClosed) && modelpool.IsAgyBinaryNotFound(w.WaitError(), stderr, w.ISOHome()) {
			return nil, warmStartError, agyIsolatedHomeNotFoundError(p.Launcher, w.WaitError(), stderr, r.sanitizer)
		}
		// Transient I/O, crash, or non-capability RPC failures fall back without permanently disabling warm reuse.
		return nil, warmStartFallbackNoCache, nil
	}

	// Guardrail ①: strictly verify native per-session systemPrompt.append capability.
	appendCapable, authMethodIDs, err := modelpool.ParseWarmInitialize(initRaw)
	if err != nil || !appendCapable {
		w.Destroy()
		return nil, warmStartUnsupported, nil
	}
	w.MarkInitialized()

	// Guardrail ③: authenticate with gemini-api-key when the launcher's channel is the Gemini provider and initialize
	// offers it; agy reads the key from this process's environment.
	if w.Key().Provider() == agyGeminiProvider && slices.Contains(authMethodIDs, "gemini-api-key") {
		_, authRPCErr, authErr := w.Call(ctx, "authenticate", acpAuthenticateParams{MethodID: "gemini-api-key"}, nil)
		if authErr != nil {
			w.Destroy()
			if modelpool.AgyTimeout(ctx, authErr) {
				return nil, warmStartTimeout, nil
			}
			return nil, warmStartError, errors.New("model.run: " + r.sanitizer.SummarizeOutput(cmp.Or(w.StderrText(), authErr.Error())))
		}
		if authRPCErr != nil {
			w.Destroy()
			if modelpool.AgyAuthError(authRPCErr.Code(), authRPCErr.Message(), authRPCErr.Data()) {
				return nil, warmStartError, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + p.Launcher + " is not logged in here"}
			}
			return nil, warmStartError, errors.New("model.run: " + r.sanitizer.SummarizeOutput(authRPCErr.Error()))
		}
	}

	return w, warmStartOK, nil
}

// agyWarmTarget is the agy buildAgyWarmCmd starts, for the folder-flag probe.
func (r *Runs) agyWarmTarget(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, launch modelpool.Launch, facts Facts) (agygeminidir.Target, error) {
	switch {
	case launch.ProfileID() != "":
		return agygeminidir.Binary(launch.ProfileBin()), nil
	case launch.ManagedEnv() != nil:
		bin, err := facts.binary(ctx, true, "")
		return agygeminidir.Binary(bin), err
	case builtinAgyBacked:
		if bin := facts.builtinBin; bin != "" {
			return agygeminidir.Binary(bin), nil
		}
		return agygeminidir.Target{}, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
	}
	return agygeminidir.Shell(facts.launcherCommand), nil
}

func (r *Runs) buildAgyWarmCmdFacts(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, launch modelpool.Launch, wsDir string, iso agygeminidir.Isolation, facts Facts) (*exec.Cmd, error) {
	acpArgs := append(append([]string{"acp"}, iso.ACPArgs()...),
		"--agent", modelpool.AgyModelRunAgentName,
		"--include-default-customizations=false",
		"--disable-telemetry",
	)
	if launch.ProfileID() != "" {
		cmd := exec.Command(launch.ProfileBin(), acpArgs...)
		cmd.Dir = wsDir
		cmd.Env = agyProfileIsolatedEnv(cmd.Environ(), iso, launch.ProfileID())
		return cmd, nil
	}
	if launch.ManagedEnv() != nil {
		// A managed launcher: the agy `personad launch` would exec, with the launcher's channel environment in this
		// process only (what the launcher sets replaces the node's, as `personad launch` does). Its provider is in the
		// worker's own settings.json.
		bin, err := facts.binary(ctx, true, "")
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(bin, acpArgs...)
		cmd.Dir = wsDir
		managedEnv := launch.ManagedEnv()
		base := append(modelswitch.WithoutEnv(os.Environ(), envNames(managedEnv)), managedEnv...)
		cmd.Env = agyWarmProcessEnv(base, iso)
		return cmd, nil
	}
	if builtinAgyBacked {
		bin := facts.builtinBin
		if bin == "" {
			return nil, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
		}
		cmd := exec.Command(bin, acpArgs...)
		cmd.Dir = wsDir
		cmd.Env = agyWarmProcessEnv(os.Environ(), iso)
		return cmd, nil
	}

	// Shell/PATH launcher: start via loginShell so ~/.zshrc / ~/.bashrc PATH, aliases, and functions resolve under
	// the user's real HOME, then unset ANTIGRAVITY_CLI_CONFIG_DIR and hand `agy acp` its folder: by flag on its
	// command line (a wrapper passes it on with the rest), or, for an agy without the flag, by switching HOME (and
	// USERPROFILE on Windows) right before invoking it.
	launcher := facts.launcherCommand
	if runtime.GOOS == "windows" {
		script := launcher + hostproc.LocalShellArgs(acpArgs)
		if !iso.ByFlag() {
			script = hostproc.LocalEnvironment("HOME", iso.Home(), hostproc.LocalEnvironment("USERPROFILE", iso.Home(), script))
		}
		script = hostproc.LocalEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", hostproc.LocalUnset("ANTIGRAVITY_CLI_CONFIG_DIR", script))
		script = agy.PowerShellFileSignIn(iso.DataDir(), script)
		return loginShellCmd(context.Background(), facts, hostproc.LocalDirectoryCommand(wsDir, script, scriptPath), false), nil
	}
	var envExports strings.Builder
	envExports.WriteString("export AGY_CLI_DISABLE_AUTO_UPDATE=true")
	if !iso.ByFlag() {
		envExports.WriteString(" HOME=" + scriptPath(iso.Home()))
	}
	if a := agy.FileSignInAssignment(iso.DataDir()); a != "" {
		envExports.WriteString(" " + a)
	}
	script := "cd " + scriptPath(wsDir) +
		" && unset ANTIGRAVITY_CLI_CONFIG_DIR && " +
		envExports.String() + " && " +
		launcher + hostproc.LocalShellArgs(acpArgs)
	return loginShellCmd(context.Background(), facts, script, false), nil
}

// agyWarmProcessEnv is a warm worker's environment. The filtering/HOME core lives
// in modelpool; this adds the file sign-in assignment from the isolation data dir.
func agyWarmProcessEnv(base []string, iso agygeminidir.Isolation) []string {
	return agy.WithFileSignIn(modelpool.WarmProcessEnv(base, !iso.ByFlag(), iso.Home()), iso.DataDir())
}

// agyProfileIsolatedEnv is an account's environment for a model.run in iso: its file sign-in in iso's data directory,
// HOME replaced only when agy does not take the folder flag.
func agyProfileIsolatedEnv(base []string, iso agygeminidir.Isolation, id string) []string {
	if !iso.ByFlag() {
		return profile.RunEnv(base, iso.Home(), id)
	}
	env := profile.Env("", id)
	delete(env, "HOME")
	delete(env, "USERPROFILE")
	env["ANTIGRAVITY_CLI_CONFIG_DIR"], env["AGY_CLI_DISABLE_AUTO_UPDATE"] = iso.DataDir(), "true"
	return profile.ProcessEnv(base, env)
}

func envNames(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		out = append(out, k)
	}
	return out
}

func scriptPath(path string) string {
	if runtime.GOOS == "windows" {
		return hostproc.PowerShellQuote(path)
	}
	return hostproc.LocalShellQuote(path)
}

func writeTempFile(dir, name, text string) (string, error) {
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, []byte(text), 0o600)
}

func agyIsolatedHomeNotFoundError(launcher string, runErr error, output string, sanitizer modelpool.OutputSanitizer) error {
	detail := sanitizer.SummarizeOutput(output)
	if detail == "" && runErr != nil {
		detail = sanitizer.RedactAndClip(runErr.Error(), 140)
	} else if detail != "" {
		detail = sanitizer.RedactAndClip(detail, 140)
	}
	return modelpool.AgyIsolatedHomeNotFoundError(launcher, detail)
}

type acpInitializeParams struct {
	ProtocolVersion    int           `json:"protocolVersion"`
	ClientCapabilities struct{}      `json:"clientCapabilities"`
	ClientInfo         acpClientInfo `json:"clientInfo"`
}

type acpClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type acpAuthenticateParams struct {
	MethodID string `json:"methodId"`
}
