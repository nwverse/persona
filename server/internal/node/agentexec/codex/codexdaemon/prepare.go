package codexdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Translate only settings that can be preserved on the server that will own the
// thread. For example, a profile or a provider wrapper can change its identity.
// The parsing core lives in codexstart; this wrapper rebuilds the wire params
// map the live app-server call and the tests consume.
func StartParams(argv []string, cwd string, e modelswitch.Execution) (params modelhttp.CodexConfigTree, endpoint string) {
	argv = codexstart.WithoutDefaultModel(argv)
	plan := codexstart.PlanArgs(argv, cwd, codexstart.NewExecution(e.Model, e.Effort, e.ServiceTier), codex.StartPorts())
	if !plan.OK() {
		return nil, ""
	}
	params = modelhttp.CodexConfigTree{}
	for _, f := range plan.WireFields() {
		params[f.Key()] = f.Value()
	}
	config := modelhttp.CodexConfigTree{}
	for _, raw := range plan.ConfigOverrides() {
		if err := modelhttp.SetCodexOverride(config, raw); err != nil {
			return nil, ""
		}
	}
	if plan.Effort() != "" {
		config["model_reasoning_effort"] = plan.Effort()
	}
	if len(config) != 0 {
		params.SetTree("config", config)
	}
	return params, plan.Endpoint()
}

func ShouldPrepareThread(argv []string, cwd string, runs modelswitch.Execution, dedicatedInstructions bool) bool {
	return codexstart.ShouldPrepare(codexstart.WithoutDefaultModel(argv), cwd,
		codexstart.NewExecution(runs.Model, runs.Effort, runs.ServiceTier), dedicatedInstructions, codex.StartPorts())
}

func codexStartHasReadOnlyNetworkConfig(params modelhttp.CodexConfigTree) bool {
	cfg := params.Tree("config")
	mode, _ := cfg["sandbox_mode"].(string)
	profile, _ := cfg["default_permissions"].(string)
	return codex.StartHasReadOnlyNetworkConfig(mode, profile)
}

func codexStartPreservesWriteAccess(params modelhttp.CodexConfigTree, sandbox json.RawMessage) bool {
	roots, _ := params["runtimeWorkspaceRoots"].([]string)
	mode, explicit := params["sandbox"].(string)
	return codexstart.PreservesWriteAccess(roots, mode, explicit, codexStartHasReadOnlyNetworkConfig(params), sandbox, localpath.SameDir)
}

func (n *Registry) readyStartRemote(home, endpoint string) *Remote {
	n.mu.Lock()
	var remote *Remote
	for _, c := range n.remotes {
		if c.spec.Home == home && c.spec.Endpoint == endpoint {
			remote = c
			break
		}
	}
	n.mu.Unlock()
	if remote != nil {
		remote.mu.Lock()
		defer remote.mu.Unlock()
		if remote.ready {
			return remote
		}
	}
	return nil
}

func daemonNeedsStart(ctx context.Context, socket string) bool {
	return codexstart.DaemonNeedsStart(ctx, socket, codexstart.SocketProbePorts{
		ResolveSocket: SocketPath,
		Lstat:         os.Lstat,
		Private:       PrivateSocket,
		Refused:       SocketRefused,
	})
}

// A nil thread and nil error allow terminal fallback. An ambiguous creation error
// stops the start: retrying could create a second conversation.
func (n *Registry) PrepareEffort(ctx context.Context, launch host.Launcher, argv []string, cwd string, e modelswitch.Execution, report Report, start Launcher, pane []string) (*PreparedThread, error) {
	if n == nil {
		return nil, nil
	}
	params, endpoint := StartParams(argv, cwd, e)
	if params == nil {
		return nil, nil
	}
	if report != nil {
		if endpoint != "" {
			return nil, errors.New("Codex read-only reporting channel cannot be attached to an explicit --remote app-server")
		}
		report.Configure(params, n.bin, n.dir)
	}
	if owner, ok := launch.(interface{ Kind() string }); ok && owner.Kind() == host.Orca && endpoint == "" {
		return nil, nil
	}

	exe, home, _ := start.CodexStartCLI(ctx, argv, pane, nil, cwd)
	if exe == "" || !localpath.SameDir(home, n.defaultHome()) {
		return nil, nil
	}
	// Process-specific attribution headers depend on environment bindings that a
	// shared daemon cannot inherit. Preserve that launcher's native configuration.
	if sourced, _ := modelswitch.CodexModelSource(argv, append(os.Environ(), modelswitch.ModelSourceEnvironment(e.Source, n.bin)...), cwd, n.home); len(sourced) != len(argv) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c := n.startEffortRemote(ctx, home, endpoint, exe, pane, start)
	if c == nil {
		return nil, nil
	}
	// The app-server accepts even efforts outside its model catalog in thread/start
	// and settings/update. Validate the selected model when the catalog knows it.
	var models map[string]agentexec.CodexModelEfforts
	if e.Effort != "" {
		models = c.startEffortModels(ctx)
		if model, _ := params["model"].(string); model != "" {
			if err := codexstart.CheckCatalogEffort(models, model, e.Effort); err != nil {
				return nil, err
			}
		}
	}
	var reply codex.ThreadReply[threadData]
	err := c.wire.Call(ctx, "thread/start", params, &reply)
	var re refusedError
	if errors.As(err, &re) && codexstart.MethodNotFound(re.RPCCode()) {
		return nil, nil // the server has no thread/start method
	}
	if err != nil {
		return nil, prepareFailure(report, err)
	}
	if !nodeclient.ValidSessionID(reply.Thread().ID) {
		return nil, prepareFailure(report, errors.New("Codex thread/start returned no valid thread ID"))
	}
	t := &PreparedThread{server: c, raw: reply.Thread().ID, path: reply.Thread().Path}
	keep := false
	defer func() {
		if !keep {
			t.Discard()
		}
	}()
	if e.Effort != "" {
		if err := codexstart.CheckCatalogEffort(models, reply.Model(), e.Effort); err != nil {
			return nil, err
		}
	}
	if reply.Thread().Ephemeral {
		return nil, prepareFailure(report, errors.New("Codex app-server created an ephemeral thread that cannot be resumed"))
	}
	// Check effective permissions before resuming so terminal fallback can preserve the flags.
	if wantApproval, explicit := params["approvalPolicy"].(string); !codexStartPreservesWriteAccess(params, reply.Sandbox()) ||
		explicit && !codexstart.ApprovalPolicyMatches(reply.ApprovalPolicy(), wantApproval) {
		return nil, optionalFailure(report, "thread/start did not preserve the requested read-only permissions")
	}
	tier := transcript.CodexServiceTier(reply.ServiceTier())
	if e.ServiceTier != "" && e.ServiceTier != tier {
		return nil, optionalFailure(report, "thread/start did not preserve the requested service tier")
	}
	needsSettingsMaterialize := false
	if reply.Thread().Path != "" && !codexstart.RolloutExists(reply.Thread().Path) {
		// Codex 0.169+ defers the rollout until the first turn. A full read of a
		// paginated thread writes its initial history before listing turns. On
		// 0.169.1+ that listing returns -32601 (list_turns is not supported yet)
		// until settings are written to the materialized thread. Confirm the file
		// before applying settings.
		if reply.Thread().HistoryMode == "paginated" {
			err := c.wire.Call(ctx, "thread/read", readTurnParams{ThreadID: t.raw, IncludeTurns: true}, nil)
			var readErr refusedError
			if err != nil {
				if message, ok := n.wireFactory.Rejection(err); ok && errors.As(err, &readErr) && codexstart.ListTurnsUnsupported(readErr.RPCCode(), message) {
					needsSettingsMaterialize = true
				} else {
					return nil, prepareFailure(report, err)
				}
			}
		}
		if !codexstart.RolloutExists(reply.Thread().Path) {
			if endpoint != "" {
				return nil, errors.New("Codex app-server did not persist the new thread for resume")
			}
			return nil, optionalFailure(report, "app-server created a thread but did not persist its rollout for resume")
		}
	}
	effort, err := reply.PrepareSettings(ctx, c.wire.Call, e.Effort, needsSettingsMaterialize)
	if err != nil {
		return nil, optionalFailure(report, err.Error())
	}
	if report != nil {
		if err := report.Verify(ctx, t.raw, c.wire.Call, func(err error) bool {
			var re refusedError
			return errors.As(err, &re) && codexstart.MethodNotFound(re.RPCCode())
		}); err != nil {
			return nil, prepareFailure(report, err)
		}
	}
	threadPath := localpath.StripWinExtendedPath(reply.Thread().Path)
	t.public = n.Register(c.spec.Home, t.raw, threadPath)
	if t.public == "" || n.Blocked(t.public) {
		return nil, optionalFailure(report, "could not register the prepared thread")
	}
	c.mu.Lock()
	thread := c.threads[t.raw]
	thread.id, thread.publicID, thread.cwd, thread.path = t.raw, t.public, cwd, threadPath
	thread.model, thread.effort, thread.joined, thread.status = reply.Model(), effort, true, proto.StatusDone
	thread.serviceTier = tier
	if thread.permissions.Revision() == 0 {
		reply.Observe(&thread.permissions)
	}
	thread.created = time.Now()
	c.queues.BeginThread(t.public, false)
	thread.revision++
	if thread.files == nil {
		thread.files = map[string][]string{}
	}
	if thread.queueEpoch == nil {
		thread.queueEpoch = new(byte)
	}
	c.threads[t.raw] = thread
	c.mu.Unlock()
	c.checkPermissionSupport(ctx, thread)
	keep = true
	return t, nil
}

func (c *Remote) startEffortModels(ctx context.Context) map[string]agentexec.CodexModelEfforts {
	c.mu.Lock()
	models := c.models
	c.mu.Unlock()
	if models == nil {
		// The connection's asynchronous model/list may still be in flight.
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		models, _ = codex.ModelCatalog(ctx, c.wire.Call)
	}
	return models
}

type Launcher interface {
	CodexStartCLI(context.Context, []string, []string, []string, string) (string, string, string)
	DaemonShell(string, string) (string, string, []string, string)
	DaemonEnv([]string, string) []string
}

// Report attaches and verifies a required read-only reporting channel.
type Report interface {
	Configure(modelhttp.CodexConfigTree, string, string)
	Verify(context.Context, string, func(context.Context, string, any, any) error, func(error) bool) error
	Refuse(string) error
}

func prepareFailure(report Report, err error) error {
	if report == nil {
		return err
	}
	return report.Refuse(err.Error())
}
func optionalFailure(report Report, message string) error {
	if report == nil {
		return nil
	}
	return report.Refuse(message)
}
