package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	cursorAssistantEnv    = cursor.AssistantEnv
	cursorAssistantPoCEnv = cursor.AssistantPoCEnv

	cursorAssistantPendingPrefix = cursor.AssistantPendingPrefix

	// Tri-state values for Node.cursorAssistantCfg so zero value (unset) is distinguishable
	// from an explicit node.configure {"cursor_assistant": false}.
	cursorAssistantUnset int32 = 0
	cursorAssistantOn    int32 = 1
	cursorAssistantOff   int32 = -1
)

var (
	errCursorAssistantDisabled = cursor.ErrAssistantDisabled
	errCursorAssistantInvalid  = errors.New("invalid cursor assistant root binding")
)

type cursorAssistantRoot struct {
	sessionID string
	cwd       string
	start     string
	alive     func() bool
	adopted   bool
}

func cursorAssistantEnvOverride() (on bool, set bool) { return cursor.AssistantEnvOverride() }

func (n *Node) setCursorAssistant(on bool) {
	if n == nil {
		return
	}
	if on {
		n.cursorAssistantCfg.Store(cursorAssistantOn)
	} else {
		n.cursorAssistantCfg.Store(cursorAssistantOff)
	}
}

// cursorAssistantEnabled reports whether this node allows Cursor ACP main-assistant sessions.
// Precedence:
//  1. Cursor ACP must be enabled (respects node.configure cursor_acp=false, PERSONA_CURSOR_ACP=0,
//     and <node-dir>/cursor-acp.off).
//  2. Explicit env PERSONA_CURSOR_ASSISTANT (or legacy PERSONA_CURSOR_ASSISTANT_POC) overrides
//     configuration as a kill-switch ("0"/"false") or test toggle ("1"/"true").
//  3. Tri-state node.configure {"cursor_assistant": bool}: explicit false disables; unset or
//     explicit true enables by default.
func (n *Node) cursorAssistantEnabled() bool {
	if n == nil || !n.cursorACPEnabled() {
		return false
	}
	if on, set := cursorAssistantEnvOverride(); set {
		return on
	}
	return n.cursorAssistantCfg.Load() != cursorAssistantOff
}

func (n *Node) cursorACPRuntime() *runtimeConn {
	if n == nil || n.runtimes == nil {
		return nil
	}
	n.runtimes.mu.Lock()
	h := n.runtimes.byRuntime(cursor.ECursorACPRuntimeID)
	n.runtimes.mu.Unlock()
	return h
}

// cursorAssistantCapable reports whether this node can currently serve Cursor ACP main-assistant
// conversations: configuration gate enabled, Cursor ACP enabled, and the cursor-acp bridge connected.
func (n *Node) cursorAssistantCapable() bool {
	return n.cursorAssistantEnabled() && n.cursorACPRuntime() != nil
}

// withCursorAssistantCap advertises Assistant=true on the built-in Cursor launcher only when this
// node is currently capable of running Cursor ACP main-assistant sessions.
func (n *Node) withCursorAssistantCap(ls []proto.Launcher) []proto.Launcher {
	if len(ls) == 0 {
		return ls
	}
	capable := n.cursorAssistantCapable()
	var out []proto.Launcher
	for i, l := range ls {
		if l.Agent == cursorAgent && !proto.IsExternalLauncher(l.Name) && l.Source != proto.SourceRuntime {
			if l.Assistant != capable {
				if out == nil {
					out = append([]proto.Launcher(nil), ls...)
				}
				out[i].Assistant = capable
			}
		}
	}
	if out != nil {
		return out
	}
	return ls
}

func (n *Node) cursorAssistantLauncher(launcher string) bool {
	if launcher == "" || proto.IsExternalLauncher(launcher) {
		return false
	}
	if launcher == cursorAgent {
		return true
	}
	if l, managed := n.managedLauncher(launcher); managed {
		return l.AgentType() == cursorAgent
	}
	return false
}

// cursorAssistantRoute classifies whether assistant.send targets Cursor ACP:
// either a new/resumed send with launcher=cursor or an existing Cursor ACP assistant session.
func (n *Node) cursorAssistantRoute(id, launcher string) (*runtimeConn, bool) {
	isSession := false
	if id != "" && n.runtimeAssistant(id) {
		if n.isCursorACPSession(id) {
			isSession = true
		} else if n.state != nil {
			if st, ok := n.state.get(id); ok && st.Launcher == cursorAgent {
				isSession = true
			}
		}
	}
	if !isSession && !n.cursorAssistantLauncher(launcher) {
		return nil, false
	}
	return n.cursorACPRuntime(), isSession
}

// registerCursorAssistantRoot binds a live cursor-agent acp worker root PID to an explicit
// assistant conversation session ID in localAssistantRoots before its MCP child connects.
func (n *Node) registerCursorAssistantRoot(pid int, sessionID, cwd string, alive func() bool) error {
	if n == nil || !n.cursorAssistantEnabled() {
		return errCursorAssistantDisabled
	}
	sessionID = strings.TrimSpace(sessionID)
	if pid <= 1 || sessionID == "" || alive == nil || !alive() {
		return errCursorAssistantInvalid
	}
	start := procStartMarkOf(pid)
	n.mu.Lock()
	if !n.cursorAssistantEnabled() {
		n.mu.Unlock()
		return errCursorAssistantDisabled
	}
	if !alive() {
		n.mu.Unlock()
		return errCursorAssistantInvalid
	}
	if prev, exists := n.cursorAssistantRoots[pid]; exists && prev.sessionID != sessionID &&
		prev.alive != nil && prev.alive() && (prev.start == "" || start == "" || prev.start == start) {
		n.mu.Unlock()
		return fmt.Errorf("cursor assistant worker pid %d is already bound to session %s", pid, prev.sessionID)
	}
	if n.cursorAssistantRoots == nil {
		n.cursorAssistantRoots = make(map[int]cursorAssistantRoot)
	}
	n.cursorAssistantRoots[pid] = cursorAssistantRoot{
		sessionID: sessionID,
		cwd:       strings.TrimSpace(cwd),
		start:     start,
		alive:     alive,
	}
	delete(n.cursorAssistantRecovery, sessionID)
	recs := n.snapshotCursorAssistantRootRecordsLocked()
	n.mu.Unlock()
	if !strings.HasPrefix(sessionID, cursorAssistantPendingPrefix) {
		n.persistCursorAssistantRoots(recs)
	}
	return nil
}

// promoteCursorAssistantRoot atomically upgrades a pending startup root binding
// (cursor-asst-<hex>) to the authoritative Cursor ACP session ID (cursor-cli-<uuid>)
// immediately after session/new returns, preserving cwd, start mark, and liveness checks.
func (n *Node) promoteCursorAssistantRoot(pid int, fromSessionID, toSessionID string) error {
	if n == nil || !n.cursorAssistantEnabled() {
		return errCursorAssistantDisabled
	}
	fromSessionID = strings.TrimSpace(fromSessionID)
	toSessionID = strings.TrimSpace(toSessionID)
	if pid <= 1 || fromSessionID == "" || toSessionID == "" {
		return errCursorAssistantInvalid
	}
	start := procStartMarkOf(pid)
	n.mu.Lock()
	if !n.cursorAssistantEnabled() {
		n.mu.Unlock()
		return errCursorAssistantDisabled
	}
	prev, exists := n.cursorAssistantRoots[pid]
	if !exists || prev.sessionID != fromSessionID {
		n.mu.Unlock()
		return fmt.Errorf("cursor assistant worker pid %d is not bound to pending session %s", pid, fromSessionID)
	}
	if prev.alive == nil || !prev.alive() || (prev.start != "" && start != "" && prev.start != start) {
		delete(n.cursorAssistantRoots, pid)
		recs := n.snapshotCursorAssistantRootRecordsLocked()
		n.mu.Unlock()
		n.persistCursorAssistantRoots(recs)
		return errCursorAssistantInvalid
	}
	prev.sessionID = toSessionID
	n.cursorAssistantRoots[pid] = prev
	delete(n.cursorAssistantRecovery, toSessionID)
	recs := n.snapshotCursorAssistantRootRecordsLocked()
	n.mu.Unlock()
	n.persistCursorAssistantRoots(recs)
	return nil
}

func (n *Node) unregisterCursorAssistantRoot(pid int) {
	if n == nil || pid <= 1 {
		return
	}
	n.mu.Lock()
	_, existed := n.cursorAssistantRoots[pid]
	delete(n.cursorAssistantRoots, pid)
	var recs []cursorAssistantRootRecord
	if existed {
		recs = n.snapshotCursorAssistantRootRecordsLocked()
	}
	n.mu.Unlock()
	if existed {
		n.persistCursorAssistantRoots(recs)
	}
}

func (n *Node) isSessionDispatchReadonly(sessionID string) bool {
	if n == nil || n.state == nil || sessionID == "" {
		return false
	}
	st, ok := n.state.get(sessionID)
	return ok && st.DispatchReadonly
}

// cursorACPReadonlyReportBound authoritatively verifies whether a live Cursor ACP worker
// is a Node-bound read-only Persona session eligible for narrow auto-approval of pure
// internal completion/handoff reports (report_to_supervisor, a2a_report) in plan mode.
//
// Every branch fails closed:
//   - Requires a non-empty sessionID and a live worker PID (> 1).
//   - Requires authoritative read-only dispatch state (enforce_readonly at start or
//     Node-persisted sessionState.DispatchReadonly; never read from Cursor disk files).
//   - Assistant-bound sessions (assistantSessionID != "") must pass cursorAssistantEnabled()
//     and mcpAssistantOf (which checks cursorAssistantRoots, liveness, and start mark) with
//     the exact matching assistantSessionID.
//   - Non-assistant dispatched child sessions (assistantSessionID == "") must not masquerade
//     as assistant sessions, and must have workerPID verified as pinned to sessionID on the
//     connected cursor-acp runtime (runtimeRegistry.sessionForPID with OS process identity
//     verification) while the runtime owns sessionID.
func (n *Node) cursorACPReadonlyReportBound(sessionID, assistantSessionID string, workerPID int, dispatchReadonly bool) bool {
	if n == nil {
		return false
	}
	sessionID = strings.TrimSpace(sessionID)
	assistantSessionID = strings.TrimSpace(assistantSessionID)
	if sessionID == "" || workerPID <= 1 {
		return false
	}
	if !dispatchReadonly && !n.isSessionDispatchReadonly(sessionID) {
		return false
	}
	if assistantSessionID != "" {
		if !n.cursorAssistantEnabled() {
			return false
		}
		boundID, rt, ok := n.mcpAssistantOf(workerPID, nil, parentPID, assistantSessionID)
		return ok && rt == nil && boundID == assistantSessionID
	}
	if n.isAssistantSession(sessionID) || n.runtimeAssistant(sessionID) {
		return false
	}
	h := n.cursorACPRuntime()
	if h == nil || n.runtimes == nil {
		return false
	}
	if !n.runtimes.owns(h, sessionID) {
		return false
	}
	return n.runtimes.sessionForPID(h, workerPID) == sessionID
}

func (n *Node) closeCursorACPAssistantSession(ctx context.Context, h *runtimeConn, id string) error {
	if h == nil || id == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return h.peer.Call(cctx, "session.close", map[string]any{"session_id": id}, nil)
}

// assistantSendCursorACP delivers a Main Chat assistant turn to the built-in cursor-acp
// runtime bridge while keeping Caps.Assistant=false and authorizing MCP strictly via
// Node.cursorAssistantRoots process-tree lineage binding.
func (n *Node) assistantSendCursorACP(
	ctx context.Context,
	h *runtimeConn,
	id, cwd, launcher, text string,
	images []proto.Image,
	mode, effort string,
	execution modelExecution,
	isMain, callerModeExplicit bool,
	origin string,
	originKnown bool,
	selected []assistantskills.Entry,
) (string, error) {
	if !n.cursorAssistantEnabled() {
		return "", refusal(proto.CodeLauncherIncompatible, errCursorAssistantDisabled.Error(), map[string]any{"retryable": false, "reason": "cursor_assistant_disabled"})
	}
	if h == nil {
		return "", refusal(cursor.ECodeCursorACPUnavailable, "Cursor ACP runtime is not connected.", map[string]any{"retryable": true})
	}
	if origin == originInbox {
		return "", refusal(
			proto.CodeLauncherIncompatible,
			i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
			map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"},
		)
	}
	if execution.Strict {
		return "", refusal(proto.CodeLauncherIncompatible, "Cursor ACP assistant supports Main Chat only.", map[string]any{"retryable": false, "reason": "cursor_assistant_main_only"})
	}
	if execution.ConfigDir != "" {
		return "", errors.New(assistantwire.ConfigDirClaudeOnly)
	}
	if !execution.Orchestrator.Empty() {
		return "", errors.New("orchestrator settings require an Antigravity runtime")
	}

	var st sessionState
	if id != "" && n.state != nil {
		st, _ = n.state.get(id)
		if !st.RuntimeAssistant {
			return "", fmt.Errorf("session %s is not a Cursor assistant conversation", id)
		}
	}

	if cwd == "" && st.Cwd == "" {
		if id != "" {
			if row, _, ok := n.runtimes.rowOf(id); ok && row.Cwd != "" {
				cwd = row.Cwd
			}
		}
		if cwd == "" {
			cwd = n.assistantDirOf(".persona/assistant")
		}
	}
	cwd = n.runtimeAssistantCwd(id, cwd, st)
	if cwd == "" {
		cwd = identity.AssistantDir(n.home)
	}
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		return "", err
	}
	n.assistantRuntimeSkillsForSend(cwd)

	eff := cmp.Or(effort, execution.Effort)
	model := strings.TrimSpace(execution.Model)
	if strings.EqualFold(model, "default") {
		model = ""
	}
	if mode != "" {
		mode = cursor.ENormalizeCursorACPMode(mode)
		if !cursor.ECursorACPPermissionModes.Has(mode) {
			mode = n.cursorDefaultPermissionMode()
		}
	} else if id == "" {
		mode = n.cursorDefaultPermissionMode()
	}

	resolvedModel := model
	if resolvedModel != "" {
		if concrete, err := n.cursorPaneStartModel(ctx, cmp.Or(launcher, cursorAgent), resolvedModel, eff); err == nil && concrete != "" {
			resolvedModel = concrete
		}
	}

	startedNew := false
	if id == "" {
		startParams := map[string]any{
			"cwd":                 cwd,
			"assistant_bind_self": true,
		}
		if mode != "" {
			startParams["permission_mode"] = mode
		}
		if resolvedModel != "" {
			startParams["model"] = resolvedModel
		}
		if eff != "" {
			startParams["effort"] = eff
		}
		s, err := n.runtimeStartWith(ctx, h, startParams)
		if err != nil {
			return "", err
		}
		id = strings.TrimSpace(s.SessionID)
		if id == "" {
			return "", errors.New("cursor-acp returned empty session id")
		}
		startedNew = true
		defer n.execution().Writes().Take(id)()

		st = sessionState{
			Launcher:             cmp.Or(launcher, cursorAgent),
			Cwd:                  cwd,
			Model:                model,
			ModelEffort:          eff,
			ModelSource:          execution.Source,
			AppMode:              mode,
			AppModeExplicit:      callerModeExplicit,
			IsMain:               isMain,
			RuntimeAssistant:     true,
			Origin:               origin,
			OriginKnown:          originKnown,
			AwaitingFirstMessage: true,
			FollowsSetting:       execution.FollowsSetting,
		}
		if n.state != nil {
			n.state.put(id, st)
		}
		if mode != "" || eff != "" {
			n.noteModes(id, mode, eff)
		}
	}

	hasInput := strings.TrimSpace(text) != "" || len(images) != 0
	if !hasInput {
		return id, nil
	}

	memDir := n.memoryForUse(cwd)
	live, commit := "", func() {}
	if !execution.Public {
		live, commit = n.turnContext(id, n.assistantContextForCwd(id, cwd, text))
	}
	remainder, err := assistantInstructionRemainder(cwd, true)
	if err != nil {
		return "", err
	}
	live = joinInstructionRemainderAndPolicy(remainder, live)
	if startedNew || st.AwaitingFirstMessage {
		if inst := n.runtimeInstructionsWithTools(cwd, memDir, false); inst != "" {
			live = strings.TrimSpace(inst + "\n" + live)
		}
	}
	if len(selected) > 0 {
		skillBlock := selectedSkillInstructions(selected)
		if live != "" {
			live = strings.TrimSpace(live + "\n" + skillBlock)
		} else {
			live = skillBlock
		}
	}

	sendParams := map[string]any{
		"session_id":           id,
		"text":                 text,
		"assistant_session_id": id,
	}
	if live != "" {
		sendParams["context"] = live
	}
	if len(images) > 0 {
		sendParams["images"] = images
	}
	if callerModeExplicit && mode != "" {
		sendParams["permission_mode"] = mode
	}
	if resolvedModel != "" {
		sendParams["model"] = resolvedModel
	}
	if eff != "" {
		sendParams["effort"] = eff
	}

	cctx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
	var res struct {
		OK     bool `json:"ok"`
		Queued bool `json:"queued"`
	}
	err = h.peer.Call(cctx, "session.send", sendParams, &res)
	cancel()
	if err != nil {
		return "", err
	}
	commit()
	if n.state != nil {
		n.state.update(id, func(v *sessionState) bool {
			v.RuntimeAssistant = true
			if v.Launcher == "" {
				v.Launcher = cmp.Or(launcher, cursorAgent)
			}
			if v.Cwd == "" {
				v.Cwd = cwd
			}
			if isMain {
				v.IsMain = true
			}
			if callerModeExplicit && mode != "" {
				v.AppMode = mode
				v.AppModeExplicit = true
			}
			v.AwaitingFirstMessage = false
			return true
		})
	}
	if res.Queued {
		markSendQueued(ctx)
	}
	n.notifySessions()
	return id, nil
}

// startCursorACPAssistant starts or resumes a Cursor ACP session explicitly bound on this
// node to assistantSessionID when the Cursor assistant gate is enabled (used for direct
// bridge/binding tests and explicit resume).
func (n *Node) startCursorACPAssistant(ctx context.Context, assistantSessionID string, rp runtimeStartParams) (*proto.Session, error) {
	if n == nil || !n.cursorAssistantEnabled() {
		return nil, errCursorAssistantDisabled
	}
	assistantSessionID = strings.TrimSpace(assistantSessionID)
	if assistantSessionID == "" {
		return nil, errCursorAssistantInvalid
	}
	rp.Launcher = cmp.Or(strings.TrimSpace(rp.Launcher), cursorAgent)
	rp.assistantSessionID = assistantSessionID
	s, err, handled := n.tryStartCursorACP(ctx, "", "", rp.Resume, rp.Launcher, cursorAgent, rp)
	if !handled {
		return nil, refusal(cursor.ECodeCursorACPUnavailable, "Cursor ACP runtime is not available for assistant sessions.", nil)
	}
	return s, err
}
