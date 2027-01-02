package node

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// DispatchStart selects and runs the host for an admitted start. Launch owns the reservation until this returns.
func (n *Node) DispatchStart(ctx context.Context, method string, p startflow.SessionStartParams) (result *inputwire.StartReply, resultErr error) {
	commit := n.startCommit()
	var modelAliases *proto.ModelAliases
	if len(p.ModelAliases) != 0 {
		modelAliases = &p.ModelAliases
	}
	subagentStart := p.IsSubagent || p.ParentSessionID != "" || p.ParentMachineID != "" || p.SubagentOrigin != ""
	if p.BoundaryConstraints != nil {
		normBC, err := p.BoundaryConstraints.Normalize()
		if err != nil {
			return nil, sessionexec.Refusal("invalid_params", err.Error(), nil)
		}
		if normBC.Active() {
			n.applySessionBoundaryConstraints(cmp.Or(p.SessionID, p.ResumeSessionID), normBC)
			defer func() {
				if sess := nodekit.StartResultSession(result, resultErr); sess != nil {
					n.applySessionBoundaryConstraints(sess.SessionID, normBC)
				}
			}()
		}
	}
	if len(p.ToolEnv) > 0 {
		normToolEnv, err := proto.SanitizeToolEnv(p.ToolEnv)
		if err != nil {
			return nil, sessionexec.Refusal("invalid_params", err.Error(), nil)
		}
		ctx = startflow.WithToolEnv(ctx, normToolEnv)
	}
	if p.ContentTaint.Active() || p.ClearContentTaint {
		ct, clr := p.ContentTaint.Clone(), p.ClearContentTaint
		if pre := cmp.Or(p.SessionID, p.ResumeSessionID); pre != "" {
			n.applySessionContentTaint(pre, ct, clr)
		}
		defer func() {
			if sess := nodekit.StartResultSession(result, resultErr); sess != nil {
				n.applySessionContentTaint(sess.SessionID, ct, clr)
			}
		}()
	}
	if subagentStart {
		parentSID, parentMID := strings.TrimSpace(p.ParentSessionID), strings.TrimSpace(p.ParentMachineID)
		origin := cmp.Or(strings.TrimSpace(p.SubagentOrigin), proto.SubagentOriginDispatch)
		defer func() {
			if sess := nodekit.StartResultSession(result, resultErr); sess != nil && sess.SessionID != "" {
				n.state.AttachParent(sess, n.ResolveAlias, parentSID, parentMID, origin)
				sessionlist.ApplySubagentState(n.MachineID, sess, parentSID, parentMID, origin)
			}
		}()
	}
	if err := n.agentDirectory().GuardAgentDirectory(ctx, p.Cwd); err != nil {
		return nil, err
	}
	// A full disk, or processes or open files at their limit, would break the start: say so (machine_health.go).
	if err := machineops.StartRefusal(ctx, n.health.StartBlocking(ctx, p.Cwd, time.Now(), n.home, n.dir, n.logf)); err != nil {
		return nil, err
	}
	// A launcher may append rules to the first message. Machine rules alone must never start a turn.
	hasInput := strings.TrimSpace(p.Prompt) != "" || strings.TrimSpace(p.TaskInstructions) != "" ||
		strings.TrimSpace(p.TaskAttachments) != "" || len(p.Images) > 0
	if p.ResumeSessionID == "" && hasInput && !p.Visitor && !n.sessionFlags().Visitor(p.SessionID) {
		p.TaskInstructions = n.agentDirectory().agentStartRules(p.TaskInstructions)
	}
	speed, err := n.prepareSessionStartSpeed(ctx, p.Speed, p.Launcher, p.AgentType, p.Host, p.ResumeSessionID)
	if err != nil {
		return nil, err
	}
	p.Speed = speed
	if err := n.checkStartServiceTier(startflow.WithHost(ctx, p.Host), p.ServiceTier, p.Speed, p.Launcher, p.AgentType, p.ResumeSessionID); err != nil {
		return nil, err
	}
	var rp runtimeStartParams
	var runtimeImages []proto.Image
	if method == "session.start" && len(p.Images) > 0 &&
		(p.ResumeSessionID == "" || p.AgentType != "omp" && string(agentexec.FamilyForName(p.Launcher)) != "omp") {
		startCtx := startflow.WithHost(ctx, p.Host)
		runtime, _ := n.startRuntimeIn(startCtx, p.Launcher)
		if (p.ResumeSessionID == "" && runtime != nil && (runtime.ID() == "agy" || runtime.ID() == runtimeextras.AgyDesktopRuntimeID) && !n.usesAgyPane(startCtx, p.Launcher, p.AgentType)) ||
			n.willRouteCursorACPStart(ctx, p.Host, p.InPane, p.ResumeSessionID, p.Launcher, p.AgentType) {
			runtimeImages = p.Images
		} else {
			paths, err := n.SaveImages(p.Images)
			if err != nil {
				return nil, err
			}
			// Terminal starts use the same attachment block as session.send.
			p.Prompt = strings.TrimSpace(n.AttachSavedImages(p.Prompt, paths, p.Images))
		}
	}
	ctx, taskSpace := p.WorkspaceContext(ctx)
	// Capture the resume boundary before launching, so an identical historical input cannot match.
	var tiReceipt nodekit.RuntimeTaskInstructionReceipt
	ctx = nodekit.WithRuntimeTaskInstructionReceipt(ctx, &tiReceipt)
	defer func() { tiReceipt.AttachResult(result, resultErr) }()
	var echoPrompt string
	var echo *transcriptindex.EchoRecord
	if p.ClientMsgID != "" {
		after, source := 0, transcriptindex.EchoInTranscript
		if p.ResumeSessionID != "" {
			boundary := n.messages().Base(p.ResumeSessionID)
			after, source = boundary.Seq(), boundary.In()
		}
		echo = &transcriptindex.EchoRecord{ClientMsgID: p.ClientMsgID, Source: p.MessageSource, Images: len(p.Images), SentAt: time.Now(), AfterSeq: after, In: source}
		defer func() {
			session := nodekit.StartResultSession(result, resultErr)
			if resultErr == nil && echo != nil && session != nil {
				n.messages().RecordStart(echo, session.SessionID, tiReceipt.EchoText(echoPrompt))
			}
		}()
	}
	if p.ResumeSessionID != "" {
		defer n.execution().Recovery().Take(p.ResumeSessionID)()
		ctx = startflow.WithOmpResumeSend(ctx, p.Images, p.ClientMsgID) // what a resumed omp is sent with the prompt (ompresume.go)
	}
	if p.ResumeAutomatic {
		if err := n.supervisorResumeAllowed(p.ResumeSessionID, p.PermissionMode, p.Launcher); err != nil {
			return nil, err
		}
	}
	if n.effectiveStopCause(p.ResumeSessionID).AllowsSupervisorResume() {
		// Consume the old stop before starting: a failed/interrupted resume is not another confirmed idle stop.
		if err := n.SaveStopCause(ctx, p.ResumeSessionID, proto.StopUnknown); err != nil {
			return nil, err
		}
	}
	if p.ResumeSessionID != "" {
		// The owner's resume too: an uncertain start of either holds off the assistant's next one (sessionexec.ResumeSettle).
		id, done := p.ResumeSessionID, n.sessionLaunch.Resumes().BeginResume(p.ResumeSessionID, time.Now())
		automatic := p.ResumeAutomatic
		defer func() {
			done(resultErr)
			if automatic {
				// The assistant's own resume that does not bring the Agent up leaves it stopped by that step, not by
				// the user: resume_failed, which the assistant may try again, never unknown (#11441).
				n.noteResumeFailed(id, resultErr)
			}
		}()
	}
	requestedHost := p.Host
	if p.ResumeSessionID != "" && p.Host == "" {
		resumeCtx, err := n.ForkTerminal(n.WithResumeHost(ctx, p.ResumeSessionID), p.ResumeSessionID)
		if err != nil {
			return nil, err
		}
		p.Host = n.StartKind(resumeCtx)
	}
	var work workPlan
	if method == devicewire.MethodStartWorkSession {
		if p.ResumeSessionID != "" {
			return nil, sessionexec.Refusal("work_target_required", "A work session must be new.", nil)
		}
		cwd, _, err := n.checkStart(p.Cwd, p.Launcher, "", p.PermissionMode, p.Effort, p.AgentType)
		if err != nil {
			return nil, sessionexec.Refusal("work_project_unavailable", "The project folder or start options are no longer valid.", nil)
		}
		p.Cwd = cwd
		opts, err := n.workPlan(ctx, p.Launcher, p.ConfiguredAgent, p.Host, p.Configured, p.Model != "")
		if err != nil {
			return nil, err
		}
		if err := opts.validate(p.AgentType, p.Model, p.Prompt, p.Async); err != nil {
			return nil, err
		}
		work, p.Host = opts, opts.host
	}
	if (p.CreationID != "" || p.TodoCreationID != "") && p.ResumeSessionID == "" && p.SessionID != "" {
		if _, exists := n.state.Get(p.SessionID); exists {
			return nil, errors.New("creation identifier requires a new session")
		}
		if n.TranscriptPath(p.SessionID) != "" {
			return nil, errors.New("creation identifier cannot adopt existing history")
		}
	}
	if p.Ultracode != nil && !*p.Ultracode {
		p.Ultracode = nil // off is what a new process is anyway: as if left out (no checks, no command)
	}
	if p.Ultracode != nil {
		kind := p.AgentType
		if kind == "" {
			kind = string(agentexec.FamilyForName(p.Launcher))
		}
		if kind == "omp" {
			return nil, ompOptionsRefusal(ctx)
		}
		if runtime := runtimeowner.IsEngine(cmp.Or(p.Host, n.defaultKind())); runtime { // the start's host is a runtime (Paseo)
			kind = "runtime"
		}
		if h, _ := n.startRuntimeIn(startflow.WithHost(ctx, p.Host), p.Launcher); h != nil { // what runtimeStart below would start it in
			kind = "runtime"
		}
		if err := n.checkUltracodeStart(ctx, kind); err != nil {
			return nil, err
		}
	}
	// A goal is set after the first message is in, so a start without a first message cannot take one: a new
	// Claude Code or Codex in a terminal is the only start that does (session_options.go, codex_start_goal.go).
	goal := startflow.CleanGoal(p.Goal)
	if goal != "" {
		kind := p.AgentType
		if kind == "" {
			kind = string(agentexec.FamilyForName(p.Launcher))
		}
		if runtime := runtimeowner.IsEngine(cmp.Or(p.Host, n.defaultKind())); runtime {
			kind = "runtime"
		}
		if h, _ := n.startRuntime(p.Launcher); h != nil {
			kind = "runtime"
		}
		if desktopLauncher(p.Launcher) || codexAppLauncher(p.Launcher) {
			kind = "app"
		}
		if err := checkGoal(n.hosts, goal, kind, cmp.Or(p.Host, n.defaultKind()), p.ResumeSessionID, p.Prompt); err != nil {
			return nil, err
		}
	}
	tab := runtimeextras.DerefString(p.TabName)
	rp = runtimeStartParams{Cwd: p.Cwd, Prompt: p.Prompt, Launcher: p.Launcher, Model: p.Model, PermissionMode: p.PermissionMode,
		Effort: p.Effort, Title: runtimeextras.ExplicitRuntimeTitle(p.Title, p.TabName, p.TitlePlaceholder), PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Orchestrator: p.Orchestrator, ModelSource: p.ModelSource, WorkspaceID: p.WorkspaceID, DesktopProjectID: p.DesktopProjectID, Resume: p.ResumeSessionID, AgentType: p.AgentType, ClientMsgID: p.ClientMsgID, Images: runtimeImages, RequireLauncher: p.RequireLauncher, DeferMCP: p.DeferMCP, TaskInstructions: p.TaskInstructions, TaskAttachments: p.TaskAttachments}
	echoPrompt = nodekit.TaskFallbackPrompt(rp.Prompt, rp.TaskInstructions, rp.TaskAttachments)
	if desktopLauncher(p.Launcher) || codexAppLauncher(p.Launcher) {
		rp.Prompt, rp.TaskInstructions, rp.TaskAttachments = echoPrompt, "", ""
		if strings.TrimSpace(p.Prompt) == "" && strings.TrimSpace(p.TaskAttachments) == "" {
			// Platform instructions configure a task; they are not a desktop conversation's first message.
			rp.Prompt, echoPrompt = "", ""
		}
	}
	if p.ResumeSessionID == "" && runtimeowner.ValidID(p.SessionID) {
		// Preserve the hub ID for recovery after a lost start response.
		rp.SessionID = p.SessionID
	}
	if p.SecretTicket != "" { // only a new Claude Code start in a terminal takes one (secrets.Stage.Reserve)
		onRuntime := runtimeowner.IsEngine(cmp.Or(p.Host, n.defaultKind()))
		if h, _ := n.startRuntimeIn(startflow.WithHost(ctx, p.Host), p.Launcher); h != nil || onRuntime || p.ResumeSessionID != "" || desktopLauncher(p.Launcher) || codexAppLauncher(p.Launcher) {
			return nil, secrets.RefuseStart()
		}
		if err := secrets.Process().CheckTicket(p.SecretTicket); err != nil {
			return nil, err
		}
	}
	if !p.Orchestrator.Empty() && (desktopLauncher(p.Launcher) || codexAppLauncher(p.Launcher)) {
		return nil, sessionexec.Refusal("orchestrator_unsupported", "Orchestrator settings require an Antigravity launcher", nil)
	}
	visitor, err := n.sessionFlags().CheckAgentVisitor(ctx, n.guests(nil), p.ResumeSessionID, p.SessionID, p.Cwd, p.Visitor, n.AwaitLoaded)
	if err != nil {
		return nil, err
	}
	before := n.sessionsBefore(visitor)
	if visitor {
		if p.SecretTicket != "" {
			return nil, nodekit.ErrVisitorSecret
		}
		p.PlanThen, rp.PlanThen, rp.Visitor = "", "", true
		if n.claudeOwner(n.startAgentType(p.Launcher, p.AgentType)) != nil {
			p.PermissionMode, rp.PermissionMode = proto.ModeDefault, proto.ModeDefault
		}
	}
	if p.VisitorBind != "" {
		// An attested start must not fall through to a desktop or shell launcher.
		h, model := n.startRuntimeIn(startflow.WithHost(ctx, p.Host), p.Launcher)
		if !n.runtimeSupportsGuest(h) {
			return nil, nodekit.ErrVisitorMismatch
		}
		work.runtime, work.runtimeModel = h, cmp.Or(rp.Model, model)
	}
	if p.ResumeSessionID == "" && rp.SessionID != "" {
		if err := n.checkReadonlySessionIDReplayRoute(ctx, p.Host, p.Launcher, p.AgentType, rp.SessionID); err != nil {
			return nil, err
		}
	}
	if p.VisitorRuntime != "" && (desktopLauncher(p.Launcher) || codexAppLauncher(p.Launcher) || p.VisitorRuntime == "opencode") {
		return nil, nodekit.ErrVisitorMismatch
	}
	if work.runtime != nil {
		rp.Model = work.runtimeModel
		if !p.Orchestrator.Empty() && !runtimeextras.WorkAgentFamily(work.runtime.Agent()).Orchestrator {
			return nil, sessionexec.Refusal("orchestrator_unsupported", "Orchestrator settings require an Antigravity launcher", nil)
		}
		s, instead, err := n.runtimeStartOn(ctx, work.runtime, rp)
		res, err := commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
		return withInstead(res, err, instead)
	}
	if method == "session.start" {
		if s, err, ok := n.startInDesktopApp(ctx, rp); ok { // a new session in Claude's desktop app (claudedesktop_new.go)
			if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "claude-desktop"); err != nil {
				s = nil
			}
			return commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
		}
	}
	if method == "session.start" && p.ResumeSessionID == "" {
		if s, err, ok := n.startInCodexApp(ctx, rp, p.NameHint); ok { // a new chat in the Codex App (codexapp_new.go)
			if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "codex-app"); err != nil {
				s = nil
			}
			return commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
		}
		// A runtime's launcher; on a host whose engine runs only its own launchers, any name it offers (#8140).
		if s, instead, err, ok := n.runtimeStart(startflow.WithHost(ctx, p.Host), rp); ok {
			res, err := commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
			return withInstead(res, err, instead)
		}
	}
	if method == "session.start" {
		if s, err, ok := n.tryStartCursorACP(ctx, p.Host, p.InPane, p.ResumeSessionID, p.Launcher, p.AgentType, rp); ok {
			if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "cursor"); err != nil {
				s = nil
			}
			return commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
		}
	}
	startHostErr := n.checkStartHost(p.Host)
	if method == "session.start" && p.ResumeSessionID != "" {
		if err := n.checkReadonlyResumeHost(requestedHost, p.ResumeSessionID); err != nil {
			return nil, err
		}
	}
	if startHostErr != nil && !(p.Host == proto.HostAgy && p.ResumeSessionID != "" && runtimeextras.ReadonlyResumeHostMatchesAgy(n.enforcedReadonlyRuntimeOf(p.ResumeSessionID))) {
		return nil, startHostErr
	}
	if method == "session.start" && p.ResumeSessionID != "" {
		if s, instead, err, handled := n.runtimeResume(startflow.WithHost(ctx, p.Host), rp); handled {
			res, err := commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
			return withInstead(res, err, instead)
		}
	}
	ctx = startflow.WithHost(ctx, p.Host)
	if ok := runtimeowner.IsEngine(n.StartKind(ctx)); ok { // the start's host is a runtime (Paseo): it is its (runtimecontrol.go)
		s, instead, err := n.startOnEngineRuntime(ctx, rp)
		res, err := commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
		return withInstead(res, err, instead)
	} else if p.VisitorRuntime != "" { // for a runtime, not a terminal
		return nil, nodekit.ErrVisitorMismatch
	}
	// The terminal worker owns the echo, including when the RPC returns before it starts.
	terminalEcho := echo
	echo = nil
	if runtimeextras.WorkAgentFamily(n.startAgentType(p.Launcher, p.AgentType)).ReadonlyStartUnsupported &&
		(p.EnforceReadonly || (p.ResumeSessionID != "" && n.isDispatchReadonly(p.ResumeSessionID))) {
		return nil, termflow.ReadonlyStartUnsupported()
	}
	execution := modelswitch.Execution{ModelAliases: modelAliases, ExplicitModel: p.ExplicitModel, CodexEffortFallback: p.CodexEffortFallback, Source: p.ModelSource, InPane: p.InPane, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, SkipLiveReplies: p.SkipLiveReplies, Visitor: visitor, Model: p.Model, Effort: p.Effort, Orchestrator: p.Orchestrator, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, Ultracode: p.Ultracode, SecretTicket: p.SecretTicket, Goal: goal, Speed: p.Speed, TaskInstructions: p.TaskInstructions, TaskAttachments: p.TaskAttachments}
	if p.Async && p.ResumeSessionID == "" && n.claudeOwner(n.startAgentType(p.Launcher, p.AgentType)) != nil {
		s, err := n.startAsyncIn(p.Host, p.SessionID, p.Cwd, p.Launcher, p.Prompt, p.WorkspaceID, p.PermissionMode, p.Effort, tab, execution, terminalEcho, taskSpace)
		return commit.Result(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply())
	}
	execution.ServiceTier = p.ServiceTier
	guessed := false
	if p.ResumeSessionID == "" {
		execution.CompactHandoffID = p.CompactHandoffID
	} else {
		// Serialize Resume with launcher switches and other resumes.
		if nodeclient.ValidSessionID(p.ResumeSessionID) {
			defer n.switching().Resume(ctx, p.ResumeSessionID, n.sessionLaunch.Wait)()
		} // and a switch to the other engine does not resume it beside this
		r := n.fillResume(p.ResumeSessionID, resumed{cwd: p.Cwd, launcher: p.Launcher, mode: p.PermissionMode, effort: p.Effort, tab: tab, taskID: p.TaskID, workspaceID: p.WorkspaceID, workspaceLabel: p.WorkspaceLabel, execution: modelExecution{Execution: execution}})
		p.Cwd, p.Launcher, p.PermissionMode, p.Effort, tab = r.cwd, r.launcher, r.mode, r.effort, r.tab
		p.TaskID, p.WorkspaceID, p.WorkspaceLabel = r.taskID, r.workspaceID, r.workspaceLabel
		execution, guessed = r.execution.Execution, r.execution.launcherGuessed
		if isGuest, isRoom, _, _, _ := n.guests(nil).Resolve(p.ResumeSessionID, p.Cwd); isGuest {
			if isRoom {
				return nil, assistantguest.ErrRoomRecord
			}
			return nil, assistantguest.ErrAgent
		}
		if n.startAgentType(p.Launcher, p.AgentType) == "omp" {
			// omp restores the model from its session file. Only an explicit override should reach the refusal.
			execution.Model = p.Model
		}
		ctx, taskSpace = startflow.WithSpace(ctx, p.TaskID, p.WorkspaceID, p.WorkspaceLabel)
		// Resume in the previous shell when still available (stopped.go).
		ctx = n.inKeptTerminal(ctx, p.ResumeSessionID, p.Cwd)
	}
	// A hub-assigned Claude ID lets the hub reconcile a lost response.
	newID := ""
	if nodeclient.ValidSessionID(p.SessionID) {
		newID = p.SessionID
	}
	var mark *startflow.TaskTerminal
	if method == "session.start" && p.ResumeSessionID == "" && p.InPane == "" && nodeclient.ValidSessionID(p.TaskTerminalToken) {
		ctx, mark = startflow.MarkTask(ctx, p.TaskTerminalToken)
	}
	var roReceipt *readonlyreport.StartReceipt
	ctx, roReceipt = readonlyreport.WithStartReceipt(ctx)
	m := modelExecution{Execution: execution, startEcho: terminalEcho, taskSpace: taskSpace, launcherGuessed: guessed}
	s, err := n.start(ctx, p.Cwd, p.Launcher, p.Prompt, p.ResumeSessionID, p.WorkspaceID, p.PermissionMode, p.Effort, tab, newID, p.AgentType, m)
	if err == nil && s != nil && p.ResumeSessionID == "" && p.Title != nil && strings.TrimSpace(*p.Title) != "" {
		s.Title = cmp.Or(s.HerdrTabName(), strings.TrimSpace(*p.Title))
	}
	result, err = commit.TerminalResult(ctx, s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace.Reply(), mark)
	if err == nil && s != nil {
		if verified, ok := roReceipt.Result(); ok {
			result.Verified = proto.BoolOf(verified)
		}
	}
	return result, err
}

func ompOptionsRefusal(ctx context.Context) error {
	return sessionexec.Refusal("omp_options", i18n.T(i18n.From(ctx), "rpc-errors.omp_options"), nil)
}

// withInstead adds to session.start's answer what the runtime did not start as asked (instead), for the hub and the
// manager to say where the start was asked for.
func withInstead(res *inputwire.StartReply, err error, instead *proto.StartInstead) (*inputwire.StartReply, error) {
	if res != nil && err == nil && instead != nil {
		res.Instead = instead
	}
	return res, err
}

func (n *Node) CheckStopLoss(p *startflow.SessionStartParams) error {
	if dec, blocked := n.processes.StopLoss().CheckStart(cmp.Or(p.TodoCreationID, p.TaskID, p.CreationID), cmp.Or(p.SessionID, p.ResumeSessionID), p.Launcher, p.Model, n.lookupStopLossSession); blocked {
		return sessionexec.Refusal(proto.CodeStopLossBlocked, dec.Reason(), nil)
	}
	return nil
}

func (n *Node) AllowsAliases(ctx context.Context, p *startflow.SessionStartParams) bool {
	onRuntime := runtimeowner.IsEngine(cmp.Or(p.Host, n.defaultKind()))
	runtime, _ := n.startRuntimeIn(startflow.WithHost(ctx, p.Host), p.Launcher)
	return !(p.ResumeSessionID != "" || onRuntime || runtime != nil || desktopLauncher(p.Launcher) ||
		codexAppLauncher(p.Launcher) || n.claudeOwner(n.startAgentType(p.Launcher, p.AgentType)) == nil)
}

func (n *Node) DesktopLauncher(launcher string) bool {
	return desktopLauncher(launcher) || codexAppLauncher(launcher)
}

// Managed wrappers need not be named after the CLI they run. An explicit type wins.
func (n *Node) startAgentType(launcher, declared string) string {
	if declared != "" {
		return declared
	}
	if l, ok := n.managed.Launcher(launcher); ok && l.AgentType() == traexAgent {
		return traexAgent
	}
	if kind := n.launcherConfig().AgentKind(launcher, ""); kind == agyAgent || kind == traexAgent || kind == "codex" {
		return kind
	}
	return string(agentexec.FamilyForName(launcher))
}
