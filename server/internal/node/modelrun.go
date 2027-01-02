package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// model.run (docs/assistant/model-config.md "Running API purposes on a launcher", #5823, #12027): an API purpose's
// request answered by a launcher's CLI on this computer, with the user's own login here. Supports Claude Code
// (`claude -p`), Codex (`codex exec`), and Antigravity (`agy`). Every run executes headless, once, inside a fresh temp
// directory (`persona-check-*`) that is deleted afterwards, with strict zero-tool, zero-MCP, zero-hook, and
// no-session-persistence isolation. If an installed CLI lacks required isolation flags, the run fails closed instead of
// falling back to an unisolated invocation. The prompt and the answer are never logged.

// modelRunTimeout bounds a run when the manager names no time, and modelRunMax the most it may name, should its
// rpc.cancel never come.
const (
	modelRunTimeout = 2 * time.Minute
	modelRunMax     = 10 * time.Minute
)

var modelRunSlots = modelpool.NewRunSlots(proto.DefaultModelRunSlots) // the process's: runs of the last connection's Node may still be ending

// An API purpose's request answered by a launcher here; the handler zeroes the params it is handed.
func init() { nodeRPC(proto.MethodModelRun, (*Node).modelRun) }

// modelRun answers model.run. params are zeroed once read.
func (n *Node) modelRun(ctx context.Context, params json.RawMessage) (any, error) {
	var p proto.ModelRunParams
	err := json.Unmarshal(params, &p)
	clear(params)
	if err != nil {
		return nil, errors.New("model.run: bad params") // the decoder's error is not repeated: it may quote them
	}
	if !launchers.ValidName(p.Launcher) && n.runtimeOf(p.Launcher) == nil {
		return nil, fmt.Errorf("model.run: invalid launcher %q", p.Launcher)
	}
	if err := n.runnableLauncher(ctx, p.Launcher, p.Configured); err != nil {
		return nil, err // a word that is no launcher here would run as a command
	}
	if err := (modelExecution{Model: p.Model}).checkModel(); err != nil {
		return nil, err
	}
	timeout := modelRunTimeout
	if p.TimeoutMS > 0 {
		timeout = min(time.Duration(p.TimeoutMS)*time.Millisecond, modelRunMax)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	timedOut := &rpc.Error{Code: proto.CodeModelRunTimeout, Message: fmt.Sprintf("model.run: no answer in %s", timeout.Round(time.Second))}
	if !modelRunSlots.Acquire(ctx) {
		return nil, timedOut
	}
	defer modelRunSlots.Release()
	// Resolve the read-only agent decision through the unified Rules engine at
	// the model-invocation purpose; the resulting family drives the strict
	// closed-set parse and the registered headless invoker.
	plan, err := n.launcherResolver(p.Launcher).Plan(ctx, proto.Launcher{Name: p.Launcher}, agentexec.ModelInvocation)
	if err != nil {
		return nil, fmt.Errorf("model.run: %s: %w", p.Launcher, err)
	}
	agent := string(plan.Adapter.Family)
	if err := p.Orchestrator.Validate(); err != nil {
		return nil, err
	}
	if !p.Orchestrator.Empty() {
		invoker, _ := n.modelInvoker(agent)
		runs, ok := invoker.(agentexec.OrchestratorInvoker)
		if !ok {
			return nil, fmt.Errorf("model.run: orchestrator settings require an Antigravity launcher")
		}
		if err := runs.CheckOrchestrator(p); err != nil {
			return nil, err
		}
	}
	_, managed := n.managed.Launcher(p.Launcher)
	rt := n.runtimeOf(p.Launcher)
	req := agentexec.ModelInvokeRequest{Params: p, Timeout: timedOut}
	// A live dynamic descriptor and invoker dispatch through driver.invoke; otherwise only the existing verified Agy paths remain.
	if rt != nil && !managed {
		driver, desc, _, found := agentexec.LookupDynamicModelInvoker(n.driverRegistry, rt.ID(), agent)
		if found && n.runtimes.Drives(rt, driver) {
			return agentexec.InvokeDynamicModel(ctx, driver, desc, req)
		}
		if agent != agyAgent || !n.isBuiltinAgyRuntime(rt) && !rt.LocalAgyRuntime() {
			return nil, fmt.Errorf("model.run: %s runs on runtime %s, which can't answer these requests: choose a Claude Code, Codex, or Antigravity launcher", p.Launcher, rt.Label())
		}
		req.VerifiedRuntime = true
	}
	// An explicitly unknown family fails with a typed miss instead of a silent default driver, and so does a known one
	// without a headless invoker (omp, cursor, pi, traex): its model list grants no run.
	invoker, err := n.modelInvoker(agent)
	if err != nil {
		return nil, fmt.Errorf("model.run: %s runs %s, which can't answer these requests: choose a Claude Code, Codex, or Antigravity launcher: %w", p.Launcher, agent, err)
	}
	if err := validModesFor(agent, "", p.Effort); err != nil {
		return nil, err
	}
	return invoker.Invoke(ctx, req)
}

// drives: rt is still its runtime's connection and driver, looked up before this, is rt's own. A runtime that
// reconnects becomes the current connection first and replaces the driver after (runtimehost.Host.request), so a driver that
// passes is never another connection's.

func (n *Node) modelInvoker(agent string) (agentexec.ModelInvoker, error) {
	family, err := agentexec.ParseFamily(agent)
	if err != nil {
		return nil, err
	}
	return agentexec.LookupModelInvoker(n.modelAdapterTable(), agentexec.ModelRunKey(family))
}

// SetDriverRegistry injects the process-level agentexec registry; direct
// construction and tests use the built-in default.
func (n *Node) SetDriverRegistry(registry *agentexec.Registry) { n.driverRegistry = registry }

// WithDriverRegistry is the construction-time form of SetDriverRegistry, used
// by the node process assembly so the descriptor facts are present before the
// first request resolves a launcher.
func WithDriverRegistry(registry *agentexec.Registry) NodeOption {
	return func(n *Node) { n.driverRegistry = registry }
}

func (n *Node) isBuiltinAgyRuntime(h *runtimeowner.Conn) bool {
	if h == nil {
		return false
	}
	at := h.Facts()
	if !at.Ready() || !at.BuiltinCompanion() {
		return false
	}
	if n.runtimeHost != nil {
		if cur := n.runtimeHost.Companions().AgyStatus().Instance(); cur != "" && cur != at.Hello().Instance {
			return false
		}
	}
	return true
}

// localAgyRuntime: h is a ready external agy companion verified to be the node's own local agy sign-in when it said
// hello (runtimehost.Host.localAgyAccount).

func (n *Node) builtinAgyExecutable() string {
	if n.runtimeHost != nil {
		if bin := n.runtimeHost.Companions().AgyStatus().Bin(); bin != "" {
			return bin
		}
	}
	return companions.FindAgyExecutable(light.Home(), agentSystemDirs)
}

// tomlString formats s as a TOML basic string (JSON string escaping is a strict subset of TOML basic strings).
func tomlString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func writeTempFile(dir, name, text string) (string, error) {
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, []byte(text), 0o600)
}
