package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thin root fact-wiring for assistant auxiliary domains owned by internal/node/assistant.
// Entries here exist only to supply node-local facts or keep untouched core-assistant files
// compiling until those files migrate to call internal/node/assistant directly.

const toolSearchEnv = nodeassistant.ToolSearchEnv

func (n *Node) noteToolSearchRefused(launcher, model, endpoint string) bool {
	return nodeassistant.DefaultToolSearchRefusals().Note(n.dir, launcher, model, endpoint)
}

func (n *Node) toolSearchStale(p *nodeassistant.Process) bool {
	return p != nil && nodeassistant.ToolSearchStale(
		p.StartedWith().Agent,
		p.StartedWith().ToolSearchOff,
		nodeassistant.DefaultToolSearchRefusals().Refused(n.dir, p.StartedWith().Launcher, p.RunningModel(), p.StartedWith().Endpoint),
	)
}

func (n *Node) probeFingerprint(p string) string { return launchers.ScriptProbeFingerprint(p, n.home) }

func (n *Node) probeLauncherOrShell(ctx context.Context, launcher string, args []string) (mprobe.Probe, bool, error) {
	return nodeassistant.TakeProbe(ctx, launcher, args, runLoginShellOutput, n.launcherConfig().Probe, n.probeFingerprint)
}

func (n *Node) keptProbe(ctx context.Context, launcher string, args ...string) (mprobe.Probe, error) {
	return nodeassistant.DefaultProfileProbeCache().GetProbe(ctx, n.home, launcher, args, n.probeFingerprint, n.probeLauncherOrShell)
}

func (n *Node) profiles() nodeassistant.Profiles {
	var scope *string
	if n.sessionScope != nil {
		scope = &n.sessionScope.claude
	}
	return nodeassistant.NewProfiles(n.home, n.dir, n.bin, n.claudeDirsOwner().DefaultDir(), scope, n.claudeStartDir.Load(), &n.managed, n.profileProbe)
}

// profileProbe returns the environment a managed launcher or shell actually supplies.
func (n *Node) profileProbe(ctx context.Context, name string) (mprobe.Probe, error) {
	if name == "" {
		return n.keptProbe(ctx, "")
	}
	if err := n.managed.ReadyLocal(ctx, name, n); err != nil {
		return mprobe.Probe{}, err
	}
	if l, managed := n.managed.Launcher(name); managed {
		return mprobe.Probe{Env: modelswitch.ProviderEnv(l, "", "", true)}, nil
	}
	p, err := n.keptProbe(ctx, name)
	if err != nil {
		return p, nodekit.PreparationFailed(fmt.Errorf("launcher %q probe did not answer; refusing to select a profile or start a session: %w", name, err))
	}
	return p, nil
}

// profileSession reads the existing conversation without holding the connection
// lock across transcript discovery, launcher refresh or a subagent scan.
func (n *Node) profileSession(ctx context.Context, id string, resume bool) (nodeassistant.ProfileSession, error) {
	if n.sessionScope != nil {
		return nodeassistant.ProfileSession{}, nil
	}
	var selected string
	if n.state != nil {
		st, _ := n.state.Get(id)
		if resume {
			if err := n.managed.ReadyLocal(ctx, st.Launcher(), n); err != nil {
				return nodeassistant.ProfileSession{}, err
			}
			st, _ = n.state.Get(id)
		}
		selected = st.ConfigDir()
	}
	p := n.localSessionProc(id)
	var busy func() bool
	if resume {
		busy = func() bool { return n.hasRunningSubagent(id) }
	}
	return nodeassistant.NewProfileSession(selected, n.TranscriptPath(id), p, busy), nil
}

func (n *Node) selectProfile(ctx context.Context, id, launcher, asked string, resume bool) (string, error) {
	var session nodeassistant.ProfileSession
	if resume {
		var err error
		session, err = n.profileSession(ctx, id, true)
		if err != nil {
			return "", err
		}
	}
	return n.profiles().Select(ctx, id, launcher, asked, resume, session, n.signedInResume)
}

func (n *Node) authProfile(ctx context.Context, launcher, id, asked string) (string, bool, error) {
	var session nodeassistant.ProfileSession
	if id != "" {
		session, _ = n.profileSession(ctx, id, false)
	}
	return n.profiles().Auth(ctx, launcher, id, asked, session, n.isOtherShellLauncherProfile)
}

func shellStamp(home, launcher string) (string, bool) {
	return nodeassistant.ShellStampWithDiscovery(home, launcher, func(p string) string {
		return launchers.ScriptProbeFingerprint(p, home)
	})
}

// ---- Cache keepalive fact-wiring (rules/state live in internal/node/assistant/cache_keepalive*.go) ----

func (n *Node) cacheWarmPool() *nodeassistant.WarmPool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.assistantState.cacheWarm == nil {
		n.assistantState.cacheWarm = nodeassistant.NewWarmPool()
	}
	return n.assistantState.cacheWarm
}

func (n *Node) cacheWarmLauncherStamp(launcher string) string {
	shell, _ := shellStamp(n.home, launcher)
	return n.executionFingerprint(launcher, modelExecution{}) + shell
}

func (n *Node) forgetCacheWarm(id string) {
	if id != "" {
		n.cacheWarmPool().Forget(id)
	}
}

func (n *Node) recycleTrippedCacheWarm(p *nodeassistant.Process) bool {
	id, subagent := p.ID(), n.subagentUnder(p)
	n.mu.Lock()
	if n.processes.Session(id) != p {
		n.mu.Unlock()
		return true
	}
	now, failure, kind := p.RecyclesNow(subagent)
	n.mu.Unlock()
	if !now {
		return false
	}
	if failure != "" {
		n.rememberAssistantExitError(id, failure, kind, p)
	}
	return stopAndWait([]*nodeassistant.Process{p}) == 0
}

func (n *Node) recycleSendCacheWarm(ctx context.Context, p, recoveryProc *nodeassistant.Process, recoveryRevision uint64) error {
	if p == recoveryProc {
		if !n.detachAssistantForRestart(p, &recoveryRevision, true) {
			return errAssistantRecoveryTasks
		}
		if stopAndWait([]*nodeassistant.Process{p}) == 0 {
			return nil
		}
	} else if n.recycleTrippedCacheWarm(p) {
		return nil
	}
	return nodeassistant.CacheWarmBusy(ctx)
}

func (n *Node) agyWarmRuntime(launcher string) *runtimeowner.Conn {
	if h := n.assistantRuntime(launcher); h != nil && h.Agent() == agyAgent {
		return h
	}
	return nil
}

func (n *Node) agyCacheWarmResources(h *runtimeowner.Conn, launcher string, c assistantCompaction, e modelExecution, excluded bool) (runnerproto.Resources, nodeassistant.WarmRoute, string, bool) {
	scope := nodeassistant.NewAgyWarmScope(
		launcher,
		localAgyCompactionRuntime(h),
		h != nil && h.AssistantEnvironment(),
		c.endpointKnown,
		excluded,
		e.Strict,
		e.CacheKeepalive,
		n.cacheWarmLauncherStamp(launcher),
	)
	return n.cacheWarmPool().AgyWarmResources(scope, func() (string, map[string]string, bool, error) {
		ch, err := n.agyChannelForRuntime(context.Background(), h, launcher)
		if err != nil {
			return "", nil, false, err
		}
		if ch == nil {
			return "", nil, false, nil
		}
		return ch.AuthMode, ch.Env, true, nil
	})
}

func (n *Node) agyCacheWarmEnvironment(h *runtimeowner.Conn, id, launcher string, ch *panebind.ChannelSpec, env map[string]string, excluded bool, e modelExecution) (map[string]string, func(), func(string), bool) {
	resources, route, stamp, ok := n.agyCacheWarmResources(h, launcher, assistantCompaction{endpointKnown: true}, e, excluded)
	var syncCh func(baseURL, upper, lower string)
	if ch != nil {
		syncCh = func(baseURL, upper, lower string) {
			ch.Env = maps.Clone(ch.Env)
			if ch.Env == nil {
				ch.Env = map[string]string{}
			}
			ch.Env["CLOUD_CODE_URL"] = baseURL
			ch.Env["NO_PROXY"], ch.Env["no_proxy"] = upper, lower
			ch.Rev = agyChannelEnvHash(ch.Env)
		}
	}
	return n.cacheWarmPool().PrepareAgyEnv(
		id, launcher, n.executionFingerprint(launcher, modelExecution{}), e.Execution,
		env, resources, route, stamp, ok, n.logf, syncCh,
	)
}

func (n *Node) cacheWarmResources(id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (runnerproto.Resources, nodeassistant.WarmRoute, string, bool) {
	if h := n.agyWarmRuntime(launcher); h != nil {
		return n.agyCacheWarmResources(h, launcher, c, e, excluded)
	}
	managed, isManaged := n.managed.Launcher(launcher)
	scope := nodeassistant.NewClaudeWarmScope(
		launcher, c.endpoint, c.endpointKnown, excluded, e.Strict, e.CacheKeepalive,
		isManaged, managed.AgentType(), managed.Local, n.cacheWarmLauncherStamp(launcher),
	)
	return n.cacheWarmPool().ClaudeWarmResources(
		scope,
		func() (string, error) { return n.assistantAgent(context.Background(), launcher) },
		func() map[string]string { return n.claudeEffectiveProxyEnv(launcher, cwd, settings, configPath, c) },
		n.logf,
	)
}

func (n *Node) claudeEffectiveProxyEnv(launcher, cwd, settings, configPath string, c assistantCompaction) map[string]string {
	managed, isManaged := n.managed.Launcher(launcher)
	var mEnv []string
	var mSettings map[string]string
	if isManaged {
		mEnv = launchers.ManagedEnv(managed)
		mSettings = launchers.ManagedSettingsEnv(managed)
	}
	var probe *nodeassistant.ProbeView
	if c.probe != nil {
		pv := nodeassistant.NewProbeView(c.probe.Env, c.probe.Shell, c.probe.Unset)
		probe = &pv
	}
	in := nodeassistant.NewProxyEnvInput(n.home, n.claudeDirsOwner().DefaultDir(), claudeManagedEnvLayers(), managed, isManaged, mEnv, mSettings)
	comp := nodeassistant.NewCompaction(c.profile, c.endpoint, c.endpointKnown, c.ownSettings, probe)
	return nodeassistant.ClaudeEffectiveProxyEnv(in, proxyEnvDeps{n: n}, launcher, cwd, settings, configPath, comp)
}

func (n *Node) checkCacheWarm(ctx context.Context, c nodeassistant.WarmCheck, now time.Time) {
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	id := c.ID()
	launcher, current, known := n.assistantModelDecision(check, id)
	h, _, _ := n.runtimes.Belongs(id)
	st, _ := n.state.Get(id)
	var runtimeStatus string
	var runtimeCompacting bool
	if h != nil {
		runtimeStatus = n.runtimeStatus(h, id)
		runtimeCompacting = n.runtimes.Compacting(id)
	}
	p := n.localSessionProc(id)
	activity := nodeassistant.NewWarmActivity(
		runtimeowner.SessionID(id),
		h != nil,
		runtimeStatus,
		runtimeCompacting,
		p != nil,
		p != nil && p.Working(),
		p != nil && p.Alive() && n.subagentUnder(p),
	)
	nodeassistant.EvaluateWarmCheck(
		ctx, c, now, known, n.sessionFlags().Visitor(id), n.sessionFlags().Router(id),
		launcher, n.executionFingerprint(c.Launcher(), modelExecution{}), current.Execution,
		st, h != nil, h != nil && h.SupervisionPolicy(), n.preparations.OpeningReferences,
		current.CacheKeepalive, activity,
	)
}

func (n *Node) sweepCacheWarm(ctx context.Context, now time.Time) {
	n.cacheWarmPool().Sweep(ctx, now, n.checkCacheWarm)
}

type cacheSettingsPort struct{}

func (cacheSettingsPort) ReadSettings(arg string) (nodeassistant.CacheSettingsDoc, error) {
	settings, err := launchers.ReadSettings(arg, "", "")
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	return nodeassistant.ParseCacheSettings(b)
}

func (cacheSettingsPort) WriteModelSettings(dir, kind string, out []byte) (string, error) {
	return launchers.WriteModelSettings(dir, kind, out)
}

type proxyEnvDeps struct{ n *Node }

func (d proxyEnvDeps) KeptProbe(ctx context.Context, launcher string) (nodeassistant.ProbeView, error) {
	p, err := d.n.keptProbe(ctx, launcher)
	if err != nil {
		return nodeassistant.ProbeView{}, err
	}
	return nodeassistant.NewProbeView(p.Env, p.Shell, p.Unset), nil
}

func (d proxyEnvDeps) ReadSettingsEnvMap(arg, cwd, home string) map[string]string {
	if arg == "" {
		return nil
	}
	s, err := launchers.ReadSettings(arg, cwd, home)
	if err != nil {
		return nil
	}
	env, _ := s["env"].(map[string]any)
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if str, ok := launchers.SettingsEnvString(v); ok {
			out[k] = str
		}
	}
	return out
}

// ---- Assistant background-task fact-wiring (rules/sync/stop live in internal/node/assistant/tasks.go) ----

func (n *Node) clearTasks(id string) {
	n.mu.Lock()
	process := n.processes.Session(id)
	n.mu.Unlock()
	n.state.SetAssistantTasks(nodeassistant.LaunchOf(process, id), nil)
}

func (n *Node) commitAssistantTasks(p *nodeassistant.Process, change nodeassistant.TaskChange) {
	for here := false; !here; {
		o := ownerOf(p, n)
		here = o.state.CommitProcessTasks(p.ID(), func(recorded bool) (launch recordwire.AssistantLaunch, tasks []string, save, applied bool) {
			o.mu.Lock()
			tasks, save, applied = o.seat().ChangeTasks(p, change, recorded, o.processes.RecoveryClosed())
			o.mu.Unlock()
			return nodeassistant.LaunchOf(p, p.ID()), tasks, save, applied
		})
	}
}

func commitTaskRead(p *nodeassistant.Process, revision uint64, tasks []string, err error) {
	read := nodeassistant.NewTaskListRead(revision, tasks, err)
	ownerOf(p, nil).commitAssistantTasks(p, nodeassistant.TasksObserved(read))
	n := ownerOf(p, nil)
	committed, changed := read.Outcome()
	if committed && err != nil && !errors.Is(err, context.Canceled) {
		n.logger.Printf("assistant codex %s: list background terminals: %v", short(p.ID()), err)
	}
	if changed {
		n.notifySessionsSoon()
	}
	if p.Retiring() {
		n.settleSoon(p)
	}
}

func requestTaskSync(p *nodeassistant.Process) <-chan struct{} {
	return nodeassistant.ScheduleTaskSync(p, true, commitTaskRead)
}

func syncTasks(ctx context.Context, p *nodeassistant.Process) bool {
	return nodeassistant.SyncTasks(ctx, p, commitTaskRead)
}

func refreshCodexTasks(ctx context.Context, p *nodeassistant.Process, retiring, observe bool) {
	nodeassistant.RefreshCodexTasks(ctx, p, retiring, observe, commitTaskRead)
}

func (n *Node) recordBackgroundTasksChanged(p *nodeassistant.Process, raw json.RawMessage) ([]string, bool, error) {
	s := nodeassistant.NewTaskSnapshot(raw)
	ownerOf(p, n).commitAssistantTasks(p, nodeassistant.TasksObserved(s))
	return s.Outcome()
}

func (n *Node) recordStreamTaskEvent(p *nodeassistant.Process, subtype string, line []byte) (bool, bool) {
	e := nodeassistant.NewTaskEvent(subtype, line)
	ownerOf(p, n).commitAssistantTasks(p, nodeassistant.TasksObserved(e))
	return e.Outcome()
}

func (n *Node) runtimeBackgroundRefusal(ctx context.Context, id string, err error) error {
	row, _, _ := n.runtimes.RowOf(id)
	return nodeassistant.RuntimeBackgroundRefusal(ctx, err, row.Background)
}

func (n *Node) assistantStopBackgroundTasksRPC(ctx context.Context, p assistantwire.StopBackgroundTasksParams) (assistantwire.StopBackgroundTasksResult, error) {
	if p.Lang != "" {
		ctx = i18n.With(ctx, i18n.Lang(p.Lang))
	}
	stopped, err := n.assistantStopBackgroundTasks(ctx, string(p.Session))
	if err != nil {
		return assistantwire.StopBackgroundTasksResult{}, err
	}
	return assistantwire.StopBackgroundTasksResult{StoppedTasks: stopped}, nil
}

type backgroundStopper interface {
	stopBackground(ctx context.Context, h *runtimeowner.Conn, id string, row proto.Session) ([]string, error)
}

func (c agyCLI) stopBackground(ctx context.Context, h *runtimeowner.Conn, id string, row proto.Session) ([]string, error) {
	n := c.n
	return nodeassistant.StopAgyBackgroundTasks(ctx, id, row, n.runtimes.AgyTurnActive(h, id), func(ctx context.Context, params json.RawMessage) error {
		_, err, _ := n.runtimeHandle(ctx, h, "session.queue.send_now", params)
		return err
	})
}

func (n *Node) assistantStopBackgroundTasks(ctx context.Context, id string) ([]string, error) {
	if id == "" {
		return nil, errors.New("session_id is required")
	}
	defer n.execution().Writes().Take(id)()
	defer n.assistantExec().Life().Take(id)()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || !p.Alive() {
		if row, h, ok := n.runtimes.RowOf(id); ok && h != nil {
			if cli, stops := n.cli(h.Agent()).(backgroundStopper); stops {
				return cli.stopBackground(ctx, h, id, row)
			}
		}
		n.clearTasks(id)
		n.notifySessionsSoon()
		return nil, nil
	}
	return nodeassistant.StopLocalProcessTasks(
		ctx, p,
		func() { n.cancelAssistantRecovery(id) },
		func() { n.stopAssistantProcessAndForgetTasks(id) },
		func(proc *nodeassistant.Process) int { return stopAndWait([]*nodeassistant.Process{proc}) },
		func() { n.notifySessionsSoon() },
	)
}

func (n *Node) hasRunningSubagent(id string) bool {
	if n == nil || id == "" {
		return false
	}
	path := n.TranscriptPath(id)
	if path == "" {
		return false
	}
	sc := n.backgroundScan(path)
	var ended func(agentID, toolUseID string) bool
	if sc != nil {
		ended = func(agentID, toolUseID string) bool {
			sc.mu.Lock()
			defer sc.mu.Unlock()
			return !sc.pending && sc.meta.SubagentEnded(agentID, toolUseID)
		}
	}
	return nodeassistant.HasRunningSubagent(id, subagentlife.Directory(path), ended)
}

func (n *Node) runningSubagentSet(ids []string) map[string]bool {
	return nodeassistant.RunningSubagentSet(ids, n.hasRunningSubagent)
}
