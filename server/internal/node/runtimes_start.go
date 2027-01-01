package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// runtimeOf is the runtime that runs launcher name in a terminal host's start: the one offering it, unless the login
// shell or a launcher kept in Persona has that name. Those run instead, as that host's pickers list them under the
// name: a managed launcher made from a Paseo provider of the same name is started with personad launch, not through
// Paseo. nil when no runtime runs it. Where every start goes to an engine runtime that runs only its own launchers
// (Paseo with caps.same_kind) its provider of that name runs instead, whatever else has it: runtimeOfIn. Engine
// runtimes this machine does not enable never offer launchers (runtimeRegistry.hostOff), so they cannot take a name
// from an enabled runtime.
func (n *Node) runtimeOf(name string) *runtimeowner.Conn {
	if strings.HasPrefix(name, agyProfilePrefix) {
		if n.runtimes != nil {
			h := n.runtimes.LauncherRuntime(agyAgent)
			if n.isBuiltinAgyRuntime(h) || (h != nil && h.LocalAgyRuntime()) {
				return h
			}
		}
		return nil
	}
	if runtimeowner.ShellLauncherNames()[name] {
		return nil
	}
	if _, managed := n.managed.Launcher(name); managed {
		return nil
	}
	return n.runtimes.LauncherRuntime(name)
}

// engineHostOff: runtime is an engine host (Paseo, Cindy) this machine does not enable. Its providers start nothing
// here and are not listed (launchers.list), even while its runtime is connected.
func (n *Node) engineHostOff(runtime string) bool {
	engine := runtimeowner.IsEngine(runtime)
	return engine && !n.hostEnabled(runtime)
}

// startRuntime is the runtime a terminal host's start with launcher name goes to, and the model it starts with when
// the form chose none: runtimeOf, or the runtime's own agy launcher for a managed Antigravity launcher, whatever its
// name. Checks about an agent already in a terminal (a launcher switch) ask here; a new start asks startRuntimeIn.
// nil when the start is not a runtime's.
func (n *Node) startRuntime(name string) (h *runtimeowner.Conn, model string) {
	if strings.HasPrefix(name, agyProfilePrefix) {
		return n.runtimeOf(name), ""
	}
	if h = n.runtimeOf(name); h != nil {
		return h, ""
	}
	if m, ok := n.managed.Launcher(name); ok && runtimeowner.CompanionAgent(m.AgentType()) && !runtimeowner.ShellLauncherNames()[name] {
		return n.runtimes.LauncherRuntime(m.AgentType()), m.Model
	}
	return nil, ""
}

// runtimeStart starts a session in the runtime a start in ctx with the launcher goes to (startRuntimeIn: on a host
// whose engine runtime runs only its own launchers, that runtime for every name it offers); false when none does.
func (n *Node) runtimeStart(ctx context.Context, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error, bool) {
	h, model := n.startRuntimeIn(ctx, p.Launcher)
	if strings.HasPrefix(p.Launcher, agyProfilePrefix) && h == nil {
		return nil, nil, errors.New("agy-profile: a local Antigravity companion is required"), true
	}
	if h == nil || n.usesAgyPane(ctx, p.Launcher, p.AgentType) {
		return nil, nil, nil, false
	}
	if p.Model == "" {
		p.Model = model
	}
	s, instead, err := n.runtimeStartOn(ctx, h, p)
	return s, instead, err, true
}

const runtimeStartBudget = nodeproto.SessionStartSeconds * time.Second

func (n *Node) checkReadonlySessionIDReplayRoute(ctx context.Context, host, launcher, agentType, id string) error {
	if n == nil || n.runtimes == nil || id == "" {
		return nil
	}
	ids := n.readonlySessionIDs(nil, id)
	boundRT, _, dispatch, _, conflict := n.readonlyBindingForSessionIDs(ids...)
	if n.runtimes.IsPendingReadonly(ids...) || conflict {
		return termflow.ReadonlyStartUnsupported()
	}
	owner, _, known := n.runtimes.Belongs(id)
	expectedRT, needsTarget := runtimeextras.ReadonlyReplayExpectedRuntime(boundRT, dispatch, known, owner != nil && owner.ExternalEnforcedReadonlyRuntime(), owner.ID)
	if !needsTarget {
		return nil
	}
	routeCtx := withStartHost(ctx, host)
	if n.usesAgyPane(routeCtx, launcher, agentType) {
		return termflow.ReadonlyStartUnsupported()
	}
	target, _ := n.startRuntimeIn(routeCtx, launcher)
	currentOwner := n.runtimes.OwnerOf(id)
	if target == nil || !runtimeextras.ReplayRouteAllowed(expectedRT, target.ID(), currentOwner == nil || currentOwner == target) {
		return termflow.ReadonlyStartUnsupported()
	}
	return nil
}
func (n *Node) checkReadonlyResumeHost(host, id string) error {
	if n == nil || id == "" || n.runtimes == nil {
		return nil
	}
	if n.runtimes.IsPendingReadonly(n.readonlySessionIDs(nil, id)...) {
		return termflow.ReadonlyStartUnsupported()
	}
	if host != "" && n.enforcedReadonlyRuntimeOf(id) != "" && !runtimeextras.ReadonlyResumeHostAllowed(host, n.enforcedReadonlyRuntimeOf(id), runtimeowner.EngineRuntime(host) != "") {
		return termflow.ReadonlyStartUnsupported()
	}
	return nil
}
func (n *Node) readonlyResumeRecordConflict(ctx context.Context, id string, st record.View, target *runtimeowner.Conn, p runtimeStartParams) bool {
	launcher := cmp.Or(p.Launcher, st.Launcher())
	transcript, targetRuntimeID, ownedTranscript := n.TranscriptPath(id), "", ""
	if target != nil {
		targetRuntimeID = target.ID()
		ownedTranscript = target.TranscriptNamed(id)
	}
	return runtimeextras.ReadonlyResumeRecordBlocked(st.EngineRuntime(), targetRuntimeID, target != nil, st.Pane(), n.usesAgyPane(ctx, launcher, p.AgentType), transcript, ownedTranscript)
}
func (n *Node) runtimeResume(ctx context.Context, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error, bool) {
	if p.Resume == "" || n.state == nil || n.runtimes == nil {
		return nil, nil, nil, false
	}
	id := p.Resume
	st, _ := n.state.Get(id)
	enforcedRT := n.enforcedReadonlyRuntimeOf(id)
	if n.runtimes.IsPendingReadonly(n.readonlySessionIDs(nil, id)...) {
		return nil, nil, termflow.ReadonlyStartUnsupported(), true
	}
	if onEngine := runtimeowner.IsEngine(n.StartKind(ctx)); onEngine && enforcedRT == "" {
		return nil, nil, nil, false
	}
	if enforcedRT != "" {
		if ex := n.exclusiveRuntime(ctx); ex != nil {
			if _, own := ex.LauncherNamed(cmp.Or(p.Launcher, st.Launcher())); own {
				return nil, nil, termflow.ReadonlyStartUnsupported(), true
			}
		}
	}
	b := n.runtimes
	h, _, known := b.Belongs(id)
	if h != nil {
		if engine := runtimeowner.IsEngine(h.ID()); engine {
			if enforcedRT != "" {
				return nil, nil, termflow.ReadonlyStartUnsupported(), true
			}
			return nil, nil, nil, false
		}
	}
	external := h != nil && h.ExternalEnforcedReadonlyRuntime()
	if enforcedRT != "" {
		launcher := cmp.Or(p.Launcher, st.Launcher())
		owner, target := b.ResumeOn(id, enforcedRT)
		ownerRuntime := ""
		if owner != nil {
			ownerRuntime = owner.ID()
		}
		if target == nil || n.readonlyResumeRecordConflict(ctx, id, st, target, p) {
			return nil, nil, termflow.ReadonlyStartUnsupported(), true
		}
		engine := runtimeowner.IsEngine(target.ID())
		if !runtimeextras.ReadonlyResumeBindingAllowed(enforcedRT, target.ID(), target.Agent(), ownerRuntime, owner != nil, st.EnforceReadonlyOSSandbox(), target.AgySandboxSent(), n.runtimeSupportsEnforcedReadonlyForLauncher(target, launcher), engine, runtimeowner.CompanionAgent(enforcedRT) && n.usesAgyPane(ctx, launcher, p.AgentType)) {
			return nil, nil, termflow.ReadonlyStartUnsupported(), true
		}
		p.Launcher = launcher
		return n.runtimeResumeOn(ctx, target, p, st)
	}
	switch runtimeextras.ResumeRoute(enforcedRT, known && h != nil, p.EnforceReadonly, st.DispatchReadonly(), external) {
	case "owner":
		if n.readonlyResumeRecordConflict(ctx, id, st, h, p) {
			return nil, nil, termflow.ReadonlyStartUnsupported(), true
		}
		return n.runtimeResumeOn(ctx, h, p, st)
	}
	if !known && (p.EnforceReadonly || st.DispatchReadonly()) && p.Launcher != "" && st.EngineRuntime() == "" && st.Pane() == "" && n.TranscriptPath(id) == "" {
		target, model := n.startRuntimeIn(ctx, p.Launcher)
		if target == nil || target.Traits().ReadonlySandbox || !target.ExternalEnforcedReadonlyRuntime() || n.usesAgyPane(ctx, p.Launcher, p.AgentType) {
			return nil, nil, nil, false
		}
		if n.readonlyResumeRecordConflict(ctx, id, st, target, p) {
			return nil, nil, termflow.ReadonlyStartUnsupported(), true
		}
		p.Model = cmp.Or(p.Model, model)
		return n.runtimeResumeOn(ctx, target, p, st)
	}
	return nil, nil, nil, false
}
func (n *Node) runtimeResumeOn(ctx context.Context, h *runtimeowner.Conn, p runtimeStartParams, st record.View) (*proto.Session, *proto.StartInstead, error, bool) {
	p.Launcher, p.Cwd = cmp.Or(p.Launcher, st.Launcher()), cmp.Or(p.Cwd, st.Cwd())
	launcherKnown := true
	if p.Launcher != "" {
		if _, launcherKnown = agentBehind(h).launcher(n, p.Launcher); !launcherKnown {
			_, launcherKnown = h.LauncherNamed(p.Launcher)
		}
	}
	canStart := h.Facts().Hello().Caps.Start
	engine := runtimeowner.IsEngine(h.ID())
	sandboxed := h.Traits().ReadonlySandbox
	if !runtimeextras.ReadonlyResumeStartAllowed(launcherKnown, canStart, engine, st.EnforceReadonlyRuntime() != "", st.EnforceReadonlyRuntime() == h.ID(), st.EnforceReadonlyOSSandbox() == sandboxed && (!st.EnforceReadonlyOSSandbox() || h.AgySandboxSent()), n.runtimeSupportsEnforcedReadonlyForLauncher(h, p.Launcher)) {
		return nil, nil, termflow.ReadonlyStartUnsupported(), true
	}
	p.EnforceReadonly = true
	s, instead, err := n.runtimeStartOn(ctx, h, p)
	return s, instead, err, true
}
func (n *Node) readonlyStartReplayDecision(h *runtimeowner.Conn, p runtimeStartParams) (bool, error) {
	if p.Resume != "" || p.SessionID == "" || n == nil || n.runtimes == nil {
		return false, nil
	}
	ids := n.readonlySessionIDs(h, p.SessionID)
	_, boundRT, _, dispatch, conflict, _ := n.readonlyCallBinding(h, p.SessionID)
	enforce, reject := runtimeextras.ReadonlySessionIDReplayDecision(n.runtimes.IsPendingReadonly(ids...), conflict, boundRT, h.ID(), dispatch)
	if reject {
		return false, termflow.ReadonlyStartUnsupported()
	}
	return enforce, nil
}
func (n *Node) readonlyStartIDsBlocked(h *runtimeowner.Conn, protected bool, ids ...string) bool {
	return runtimeextras.AnyBlockedID(ids, func(id string) bool {
		roIDs := n.readonlySessionIDs(h, id)
		if n.runtimes.IsPendingReadonly(roIDs...) {
			return true
		}
		boundRT, _, dispatch, _, conflict := n.readonlyBindingForSessionIDs(roIDs...)
		if conflict || (boundRT != "" && boundRT != h.ID()) {
			return true
		}
		if (protected || boundRT != "" || dispatch) && n.runtimes.OwnerOf(id) != nil && n.runtimes.OwnerOf(id) != h {
			return true
		}
		return false
	})
}

// runtimeStartOn starts a session in runtime h (session.start): the directory, the first message, the launcher picked
// and what the form chose with it (model, permission mode, effort), the kind of agent a launcher it does not have
// starts (agent_type, caps.same_kind), the session to continue. Fields are sent only when set: a runtime that knows
// none of them still starts its own way. Its answer is the session and what it was asked for and does not run with
// (instead: a runtime that runs only its own launchers says it), nil when it runs as asked.
func (n *Node) runtimeStartOn(ctx context.Context, h *runtimeowner.Conn, p runtimeStartParams) (*proto.Session, *proto.StartInstead, error) {
	if h.Quarantined() {
		return nil, nil, runtimeextras.ErrRuntimeQuarantined(h.Label())
	}
	targetID := cmp.Or(p.Resume, p.SessionID)
	_, boundRT, _, boundDispatch, _, boundLauncher := n.readonlyCallBinding(h, targetID)
	hasStickyBinding := boundRT != ""
	replayReadonly, replayErr := n.readonlyStartReplayDecision(h, p)
	if replayErr != nil {
		return nil, nil, replayErr
	}
	if n.readonlyStartIDsBlocked(h, p.EnforceReadonly || hasStickyBinding || boundDispatch, p.SessionID, p.Resume) {
		return nil, nil, termflow.ReadonlyStartUnsupported()
	}
	visitor, checkErr := n.sessionFlags().CheckAgentVisitor(ctx, n.guests(nil), p.Resume, p.SessionID, p.Cwd, p.Visitor, n.awaitStateLoaded)
	if checkErr != nil {
		return nil, nil, checkErr
	}
	piStart := visitor && p.Resume == "" && (p.Launcher == "pi-web" || p.Launcher == piAgent || h.Agent() == piAgent)
	if piStart && (!h.CanPreparePiVisitor(p.Launcher) || p.Prompt != "" || len(p.Images) > 0) {
		return nil, nil, nodekit.ErrVisitorMismatch
	}
	visitorIsolated := visitor && n.runtimeSupportsGuest(h)
	if err := nodekit.VisitorRefused(ctx, visitor, visitorIsolated, h.Traits().IsolatesVisitors, p.Resume != "" || piStart); err != nil {
		return nil, nil, err
	}
	before := n.sessionsBefore(visitor)
	if visitorIsolated {
		p.PermissionMode, p.EnforceReadonly, p.Orchestrator = proto.ModeDefault, false, nil
	}
	enforcedResume := hasStickyBinding || (p.Resume != "" && n.enforcedReadonlyRuntimeOf(p.Resume) != "")
	isEngineRuntime := runtimeowner.IsEngine(h.ID())
	at := h.Facts()
	capsReadonly, startCapGen := at.Hello().Caps.Readonly, at.CapGen()
	startGen := h.CurrentProfileGen()
	_, discoveredWrapper := launchers.DiscoveredAgyWrapperEnv(p.Launcher)
	launcherAgent, launcherKnown := h.LauncherIdentity(p.Launcher)
	if !launcherKnown {
		if own, ok := agentBehind(h).launcher(n, p.Launcher); ok {
			launcherAgent, launcherKnown = own, true
		}
	}
	wantEnforceRO, enforceRO, rejectRO := runtimeextras.ResolveReadonlyStart(p.EnforceReadonly, enforcedResume, boundDispatch, replayReadonly, isEngineRuntime, h.IsDaemon(), p.Launcher != "", launcherKnown, n.runtimeSupportsEnforcedReadonlyForLauncher(h, p.Launcher), p.PermissionMode, capsReadonly, h.Agent(), launcherAgent, p.Launcher, boundLauncher, h.ExternalEnforcedReadonlyRuntime(), p.Shell, discoveredWrapper)
	if rejectRO {
		return nil, nil, termflow.ReadonlyStartUnsupported()
	}
	if enforceRO {
		p.EnforceReadonly, p.PermissionMode = true, h.EnforcedReadonlyMode(p.Launcher)
	} else if wantEnforceRO && isEngineRuntime && !h.IsDaemon() {
		p.PermissionMode, p.EnforceReadonly = proto.ModePlan, true
	}
	if !runtimeextras.PlanStartReadonlyAllowed(p.PermissionMode, capsReadonly) {
		return nil, nil, termflow.ReadonlyStartUnsupported()
	}
	// A remote companion owns its filesystem. For a fresh local start, check the
	// requested directory on this node before the companion can spawn a worker.
	if p.Resume == "" && p.Cwd != "" && h.Traits().LocalStore && !h.RemoteAgent() && !h.IsDaemon() {
		w, err := n.taskDirectory(p.Cwd)
		if err != nil {
			return nil, nil, startDirectoryRefusal(p.Cwd, err)
		}
		p.Cwd = w.Cwd
	}
	if p.AgentType != "" && !sameKind(h) && h.ID() != t3code.RuntimeID {
		// only a runtime that runs a launcher it lacks by its kind is told the kind, and T3 Code's bridge, which picks
		// its provider by it
		p.AgentType = ""
	}
	ctx, cancel := context.WithTimeout(ctx, runtimeStartBudget)
	defer cancel()
	p.Model, p.Effort = agentBehind(h).modelEffort(n, p.Launcher, p.Model, p.Effort)
	var prevTaskState record.View
	if p.Resume != "" && n.state != nil {
		prevTaskState, _ = n.state.Get(p.Resume)
	}
	wirePrompt, wireTaskInstructions, effectiveTaskInstructions, taskChannel, trackTaskState, taskErr := nodekit.ResolveRuntimeTaskInstructions(ctx, p.Prompt, p.TaskInstructions, p.TaskAttachments, p.Resume, p.ContinueFollowUp, h.SupportsTaskInstructions() && !visitorIsolated, prevTaskState.TaskInstructions(), prevTaskState.TaskInstructionChannel())
	if taskErr != nil {
		return nil, nil, taskErr
	}
	params := runtimeextras.BuildRuntimeStartParams(p.Cwd, wirePrompt, p.Launcher, p.Model, p.PermissionMode, p.Effort, p.Title, p.WorkspaceID, p.Resume, p.SessionID, p.AgentType, p.ClientMsgID, p.Images, p.Shell, p.OpenElsewhere, p.DeferMCP, p.EnforceReadonly || enforceRO)
	if wireTaskInstructions != "" {
		params["task_instructions"] = wireTaskInstructions
	}
	inputSession := p.SessionID
	if p.Resume == "" && h.ReportsInput() && inputSession == "" {
		inputSession = newUUID()
	}
	expectedPlainID := cmp.Or(p.Resume, p.SessionID)
	account, err := agentBehind(h).startOptions(ctx, n, h, p, cmp.Or(inputSession, p.Resume), enforceRO, params)
	if err != nil {
		return nil, nil, err
	}
	var res struct {
		Session                  json.RawMessage     `json:"session"`
		Instead                  *proto.StartInstead `json:"instead"`
		TaskInstructionsFallback bool                `json:"task_instructions_fallback,omitempty"`
	}
	if b := localws.LaunchFrom(ctx); b != nil {
		supported := h.Facts().Hello().Caps.BackendWorkspaceRoot
		if !supported && !b.TaskDispatch() {
			return nil, nil, sessionexec.Refusal("backend_workspace_unsupported", "This runtime cannot start in a prepared task directory.", nil)
		}
		if supported {
			params["backend_workspace_root"] = true
		}
		if err := b.BeforeDispatch(p.SessionID); err != nil {
			return nil, nil, err
		}
	}
	// The ordinary runtime inventory is self-reported. Authorize protected
	// input only for a fresh session ID chosen here or supplied by the manager.
	var binding *runtimeowner.InputBinding
	if p.Resume == "" && h.ReportsInput() {
		if runtimeowner.ValidID(inputSession) && !n.hasOwnSession(inputSession) && !n.isAssistantSession(inputSession) {
			binding = n.runtimes.BeginInputStart(h, inputSession)
			if binding != nil {
				params["session_id"], params["input_binding"] = inputSession, binding.Proof()
				expectedPlainID = inputSession
				defer n.runtimes.FinishInputStart(inputSession, binding)
			}
		}
	}
	var start runtimebind.Start
	var startAllowed bool
	var roPredictedIDs []string
	roStartOK, roStartID := false, ""
	allowDispatchRO := wantEnforceRO && !enforceRO
	b := n.runtimes
	if enforceRO {
		roPredictedIDs = runtimeextras.AppendUniqueNonEmpty(runtimeextras.AppendUniqueNonEmpty(n.readonlySessionIDs(h, p.Resume), n.readonlySessionIDs(h, p.SessionID)...), n.readonlySessionIDs(h, inputSession)...)
		requested := cmp.Or(p.Launcher, h.HelloLauncher())
		ask := runtimeowner.NewReadonlyAsk(startGen, startCapGen).
			WithIDs(roPredictedIDs).
			WithPredicted(roPredictedIDs).
			WithSeeds([]string{p.Resume, p.SessionID, inputSession}).
			WithSandboxed(account.sandboxed).
			WithLauncher(requested).
			WithRuns(n.ownLauncherOf(h, requested))
		if start, startAllowed = b.BeginReadonlyStart(h, ask, n.state); !startAllowed {
			return nil, nil, termflow.ReadonlyStartUnsupported()
		}
		defer func() { b.FinishReadonlyStart(start, roStartOK, roStartID) }()
	} else {
		plainIDs := runtimeextras.AppendUniqueNonEmpty(runtimeextras.AppendUniqueNonEmpty(n.readonlySessionIDs(h, p.Resume), n.readonlySessionIDs(h, p.SessionID)...), n.readonlySessionIDs(h, expectedPlainID)...)
		ask := runtimeowner.NewPlainAsk(startGen, startCapGen).
			WithIDs(plainIDs).
			WithSeeds([]string{p.Resume, p.SessionID, expectedPlainID}).
			WithDispatchOnly(allowDispatchRO)
		if start, startAllowed = b.BeginPlainStart(h, expectedPlainID, ask, n.state); !startAllowed {
			return nil, nil, termflow.ReadonlyStartUnsupported()
		}
	}
	sentAt := time.Now()
	if p.SessionID != "" && wirePrompt != "" {
		n.ttft.armOwned(n.runtimeTrackKey(h, startGen, p.SessionID), h.Serial(), startGen, sentAt, "")
	}
	if ms := runtimeextras.RuntimeStartTimeoutMS(ctx); ms > 0 {
		params["timeout_ms"] = ms
	}
	var pendingGuest *runtimereg.PendingToken[*runtimeowner.Conn]
	if visitorIsolated {
		visitorTools := assistantguest.VisitorRuntimeTools(n.catalog().Discover, ctx, cmp.Or(p.Resume, p.SessionID), false)
		pendingGuest = n.beginRuntimeGuestPolicy(h, params, sessionassistant.GuestVisitor, visitorTools, cmp.Or(p.Launcher, agyAgent), p.Cwd, assistantguest.VisitorAgentRoom, p.Resume, true)
		pendingGuest.SetVisitorBinding(nodekit.ConfirmVisitor(ctx, n.peer))
		defer n.runtimes.AbortGuestStart(pendingGuest)
	}
	// A workspace retry relies on the durable launch receipt. Keep its lock
	// briefly after cancellation so a crossed success or refusal can settle it.
	grace := runtimeextras.BackendStartGrace(localws.LaunchFrom(ctx) != nil)
	defer n.runtimes.StartUnderWay(h, p.SessionID)()
	answered, err := n.startVisitorAs(ctx, h, before, p.SessionID, p.Cwd, p.Launcher)
	if err != nil {
		return nil, nil, localws.LaunchFrom(ctx).NotDispatched(err)
	}
	if err := h.Peer().CallWithCancelGrace(ctx, "session.start", params, &res, grace); err != nil {
		_ = answered("", err)
		assistantguest.Abort(n.guests(nil), n.runtimes, ctx, h, pendingGuest, "", n.closeUnattestedRuntimeSession)
		if account.scope != "" && account.session != p.SessionID && account.session != p.Resume {
			n.existingSourceProxy().ReleaseScope(account.scope)
		}
		if grace > 0 && (errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)) {
			return nil, nil, sessionexec.Refusal("backend_workspace_start_refused", err.Error(), nil)
		}
		if p.SessionID != "" && wirePrompt != "" && !sessionexec.MaybeDelivered(err) {
			n.ttft.disarmOwned(n.runtimeTrackKey(h, startGen, p.SessionID), h.Serial(), startGen, sentAt)
		}
		n.logf("runtime %s session.start failed (reason=%s)", h.ID(), creationFailureReason(err))
		return nil, nil, agentBehind(h).callError(err, p.Launcher)
	}
	var s proto.Session
	var row struct {
		Transcript string `json:"transcript"`
	}
	if len(res.Session) > 0 {
		if err := json.Unmarshal(res.Session, &s); err != nil {
			return nil, nil, fmt.Errorf("%s: the started session: %w", h.Label(), err)
		}
		_ = json.Unmarshal(res.Session, &row)
	}
	if err := answered(s.SessionID, nil); err != nil {
		return nil, nil, err
	}
	if visitorIsolated {
		if err := assistantguest.Verify(n.guests(nil), n.runtimes, ctx, h, pendingGuest, s, "", n.closeUnattestedRuntimeSession); err != nil {
			return nil, nil, err
		}
	}
	if piStart {
		if err := assistantguest.ClaimVisitor(n.state, s.SessionID, before, recordwire.VisitorStart{}, runtimeowner.ValidID(s.SessionID)); err != nil {
			return nil, nil, err
		}
	}
	if visitor && s.SessionID != "" && before[s.SessionID] && !n.sessionFlags().Visitor(s.SessionID) {
		return nil, nil, nodekit.ErrVisitorMismatch
	}
	if visitor && !visitorIsolated {
		if err := n.noteUnisolatedVisitorStart(before, true, &s, nil, cmp.Or(h.Agent(), p.Launcher, "runtime")); err != nil {
			return nil, nil, err
		}
	}
	if account.scope != "" && s.SessionID != "" && s.SessionID != account.session {
		n.existingSourceProxy().RebindSession(account.scope, s.SessionID)
	}
	if p.Resume == "" && runtimeowner.ValidID(s.SessionID) {
		if strings.HasPrefix(p.Launcher, agyProfilePrefix) {
			s.Launcher = p.Launcher
		}
		if h.Traits().AutoMayBypass && p.PermissionMode == "auto" && s.PermissionMode == proto.ModeBypass {
			s.AutoDegraded = true
		}
		if !h.IsDaemon() && s.StartError == "" {
			s.StartedByPersona = true
		}
	}
	instead := runtimereg.CleanInstead(res.Instead, func(effort string) bool { return validModes("", effort) == nil }, maxLauncherText)
	taskChannel, echoPrompt := nodekit.ApplyRuntimeTaskInstructionFallback(res.TaskInstructionsFallback, p.DeferMCP, p.Prompt, p.TaskInstructions, p.TaskAttachments, wirePrompt, taskChannel)
	roEvidence := recordwire.AcceptedStart{
		Runtime: runtimeextras.ReadonlyRuntimeBinding(enforceRO, h.ID()), Sandbox: account.sandboxed,
		Dispatch: enforceRO || p.EnforceReadonly && isEngineRuntime, KeepDefaultModel: modelswitch.KeepRuntimeDefaultModel(h.Agent(), p.Resume == "", p.Model),
		TaskInstructions: effectiveTaskInstructions, TaskInstructionChannel: taskChannel, HasTaskInstructions: trackTaskState,
	}
	if instead != nil {
		roEvidence.InsteadModel = instead.Model
	}
	if enforceRO && !h.IsDaemon() {
		roStartID = runtimeextras.StartTaintCandidateID(s.SessionID, roPredictedIDs, runtimeowner.ValidID, n.readonlyExcludedID(h, start))
		if s.SessionID != "" && !slices.Contains(roPredictedIDs, s.SessionID) && start.AlreadyOwned(s.SessionID) {
			return nil, nil, sessionexec.MayHaveStarted(termflow.ReadonlyStartUnsupported())
		}
	}
	if enforceRO && !h.IsDaemon() && s.PermissionMode != "" && s.PermissionMode != p.PermissionMode {
		return nil, nil, n.refusedAnswer(ctx, h, p, s.SessionID, start, termflow.ReadonlyStartUnsupported())
	}
	acceptedTranscript := runtimeextras.StartTranscriptPath(s.SessionID, row.Transcript, namesTranscript, n.TranscriptPath)
	started, err := n.listStartedAtGenWith(h, startGen, startCapGen, start, allowDispatchRO, false, s, row.Transcript, func(accepted *proto.Session) {
		if !runtimeowner.ValidID(accepted.SessionID) {
			return
		}
		agentBehind(h).recordStart(n, h, accepted, p, roEvidence)
		if !h.IsDaemon() && (enforceRO || roEvidence.HasTaskInstructions || (p.Resume == "" && accepted.StartError == "")) {
			n.recordRuntimeStart(h, accepted, p, acceptedTranscript, roEvidence)
		}
	})
	if err != nil {
		return nil, nil, n.refusedAnswer(ctx, h, p, s.SessionID, start, err)
	}
	roStartOK = enforceRO && roStartID != ""
	if binding != nil && started.SessionID == inputSession {
		n.runtimes.ConfirmInput(binding)
	}
	if wirePrompt != "" && started.SessionID != "" && p.SessionID == "" {
		n.ttft.armIfUnarmedOwned(n.runtimeTrackKey(h, startGen, started.SessionID), h.Serial(), startGen, sentAt, "")
	}
	nodekit.RecordRuntimeTaskInstructionReceipt(ctx, echoPrompt, taskChannel)
	return started, instead, nil
}

// refusedAnswer is err, refusing a new start that h answered with session id. A session a read-only start made (start knows
// the ones there already) is closed. One that is not, and any other in a workspace, may run: err says so, a workspace is kept.
func (n *Node) refusedAnswer(ctx context.Context, h *runtimeowner.Conn, p runtimeStartParams, id string, start runtimebind.Start, err error) error {
	workspace := localws.LaunchFrom(ctx)
	if p.Resume != "" || !runtimeowner.ValidID(id) || !sessionexec.ConfirmedNotDelivered(err) || workspace == nil && !start.Readonly() ||
		start.Readonly() && !n.readonlyExcludedID(h, start)(id) && h.Closes() && n.closeUnattestedRuntimeSession(ctx, h, id) == nil {
		return err
	}
	if unsaved := workspace.KeepRefused(id); unsaved != nil {
		n.logf("runtime %s: refused start: session %s not in the workspace's receipt: %v", h.ID(), id, unsaved)
	}
	return sessionexec.MayHaveStarted(err)
}

// recordRuntimeStart remembers a new local companion session even when later runtime inventories omit its origin.
// Only engine runtimes get an EngineRuntime binding, which also lets them resume an unlisted Agent without a transcript.
func (n *Node) recordRuntimeStart(h *runtimeowner.Conn, s *proto.Session, p runtimeStartParams, transcript string, start recordwire.AcceptedStart) {
	if n.state == nil {
		return
	}
	start.Launcher, start.Cwd, start.Remote, start.Dispatch = cmp.Or(s.Launcher, p.Launcher), cmp.Or(s.Cwd, p.Cwd), h.RemoteAgent(), start.Dispatch || p.EnforceReadonly
	start.Model, start.Effort = modelswitch.RuntimeStartModel(h.Agent(), p.Model, s.Model, start.InsteadModel, start.KeepDefaultModel), cmp.Or(strings.TrimSpace(s.Effort), strings.TrimSpace(p.Effort))
	n.state.AcceptStart(s.SessionID, start, transcript, runtimeowner.EngineRuntime(h.ID()))
}

// listStartedAtGen records a newly started session immediately (before runtime.sessions) and runs recomputeOwners;
// transcript is the Claude transcript the started row names (runtimetranscript.go, transcriptMoved).
func (n *Node) listStartedAtGen(h *runtimeowner.Conn, startGen uint64, started proto.Session, transcript string) (*proto.Session, error) {
	return n.listStartedAtGenWith(h, startGen, 0, runtimebind.Start{}, false, false, started, transcript, nil)
}
func (n *Node) listStartedAtGenWith(h *runtimeowner.Conn, startGen, startCapGen uint64, start runtimebind.Start, allowDispatchRO, forkClaim bool, started proto.Session, transcript string, onAccepted func(*proto.Session)) (*proto.Session, error) {
	list, notes := n.normalizeRuntimeSessionsWithForkDenied(h, []proto.Session{started}, nil)
	if len(list) == 0 {
		return nil, fmt.Errorf("%s started a session without a valid id", h.Label())
	}
	s, enforceRO := list[0], start.Readonly()
	if enforceRO && s.StartError != "" {
		return nil, fmt.Errorf("%s: %s", h.Label(), s.StartError)
	}
	reply := runtimeowner.NewStartReply(start, s).
		WithGens(startGen, startCapGen).
		WithAllowDispatchRO(allowDispatchRO).
		WithFork(forkClaim).
		WithNotes(notes).
		WithCheckIDs(runtimeextras.AppendUniqueNonEmpty(n.trustedSandboxSessionIDs(s.SessionID), s.ParentSessionID, s.AskingParentSessionID()))
	if !h.IsDaemon() && namesTranscript(s.SessionID, transcript) && n.TranscriptPath(transcript) != "" {
		reply = reply.WithTranscript(transcript)
	}
	var onReadonlyBound func(string)
	if enforceRO {
		onReadonlyBound = func(sessionID string) { n.clearModesOnReadonlyBind(sessionID, h) }
	}
	row, tell, ok := n.runtimes.AcceptStart(h, reply, n.state, onAccepted, onReadonlyBound)
	if !ok {
		return nil, n.runtimeAway(context.Background(), h.Label())
	}
	if tell != nil && tell.Peer() != nil {
		_ = tell.Peer().Notify("runtime.driven", map[string]any{"session_id": row.SessionID})
	}
	nodeassistant.AwaitList(n.publishSessionsSoon(), listPushWait)
	return &row, nil
}

// noteRuntimeWorking marks h's cached row for id working as soon as session.send succeeds, before the runtime's
// debounced runtime.sessions push arrives, unless the session is currently waiting on a user interaction.
func (n *Node) noteRuntimeWorking(h *runtimeowner.Conn, id string, before *proto.Session) {
	if h != nil && id != "" {
		h.SentTo(id, before)
	}
}
