package node

// Bind plugin requests to live sessions, the resident ledger and the node protocol encoders.
import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	claudeowner "github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ccplugin"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// ccPluginServesPermissions reports whether claude c should bridge interactive permissions through the
// Persona plugin: it must be served by the plugin, not an assistant session, and not managed by persona-hooks.
func (n *Node) ccPluginServesPermissions(c claudeProc) bool {
	if !n.ccPluginServes(c) {
		return false
	}
	if n.isAssistantSession(c.SessionID) || n.hasPersonaHooks(c) {
		return false
	}
	return true
}

func (n *Node) hasPersonaHooks(c claudeProc) bool {
	if n.ccPlugins.HasPersonaHook(c.SessionID, c.pid, time.Now()) {
		return true
	}
	return n.claudeArgvHasPersonaHooks(c.pid)
}

func (n *Node) claudeArgvHasPersonaHooks(pid int) bool {
	if pid <= 0 {
		return false
	}
	args, err := processArgv(pid)
	if err != nil || len(args) == 0 {
		return false
	}
	baseDir := n.dir
	if baseDir == "" && n.home != "" {
		baseDir = filepath.Join(n.home, ".persona")
	}
	return peer.ArgvHasPersonaHooks(args, baseDir, sameDir)
}

// startPluginReview handles /permission and /elicitation: idempotently starts one card ask per
// (session_id, pid, req_id) and holds the HTTP request up to wait_ms (<= 25 s), returning decide, passthrough, or renew.
func (n *Node) startPluginReview(ctx context.Context, claude claudeProc, request ccplugin.Request) (int, any) {
	ticket, valid := request.Permission(claude.Cwd)
	if !valid {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	pid, in := request.PID(), ticket.Input()
	sid := string(in.SessionID)
	if !n.ccPluginServesPermissions(claude) || n.peer == nil || n.ccPlugins.ClassicPassedOver(sid, pid, time.Now()) {
		return ccplugin.Passthrough()
	}
	if sess := n.claudeProcHerdrSession(claude); n.herdrSessionBlocked(sess) && !n.isAssistantSession(sid) && !n.listPolicy.KeepHas(sid) {
		n.noteHerdrSessionID(sid, sess)
		return ccplugin.Passthrough()
	}
	if n.Blocked(sid, in.Cwd) {
		return ccplugin.Passthrough()
	}
	proj := resident.NewPermRequest(sid, pid, ticket.ID(), string(in.ToolUseID), in.ToolName, string(in.AgentID), ticket.Key())
	entry, startAsk, alreadyDone := n.approvalLedger().Acquire(proj, time.Now())
	if alreadyDone {
		return ccplugin.Passthrough()
	}
	if startAsk {
		n.RememberTranscript(in)
		go n.runCCPluginPermission(entry, claude, in)
	}

	entry.EnterWait()
	defer entry.LeaveWait()
	if !ticket.Wait(ctx, entry.Ready()) {
		return http.StatusOK, map[string]string{"action": "renew"}
	}
	action, decision, _ := entry.Outcome()
	reply := ccplugin.Resume(action, decision != nil)
	switch {
	case reply.Retry():
		return http.StatusServiceUnavailable, map[string]any{"error": "node_restarting"}
	case reply.SendDecision():
		return http.StatusOK, map[string]any{"action": "decide", "decision": decision}
	default:
		return ccplugin.Passthrough()
	}
}

func (n *Node) runCCPluginPermission(entry *resident.Perm, claude claudeProc, in hookwire.Input) {
	sid := entry.SessionID()
	defer n.flow.EnterFlight(sid)()

	permTTL := nodeclient.HookTimeout
	baseCtx := context.WithValue(context.Background(), hooks.TerminalKey{}, entry.Decided())
	askCtx, cancel := context.WithTimeout(baseCtx, permTTL)
	defer cancel()
	if !entry.AttachCancel(cancel) {
		return // already cancelled before goroutine started
	}
	watchCtx, stopWatch := hooks.WatchAgent(askCtx, claude.pid, claudeFileStart(claude.ProcStart), agentWatch, agentGone)
	defer stopWatch()

	ix := ccplugin.Card(in, entry.PID(), entry.ReqID(), entry.CreatedAt(), time.Now())
	if p := n.TranscriptPath(sid); p != "" {
		if st, err := os.Stat(p); err == nil {
			m := n.metadata().Read(p, st)
			ix.SessionTitle = m.Tail().Title
			if ix.Cwd == "" {
				ix.Cwd = m.Tail().Cwd
			}
		}
	}
	ccplugin.CompleteTitle(&ix, claude.NameSource, claude.Name)
	answer := ccplugin.NewReview(n.toolGate.Authorizer(), n.ask, n, n).Decide(watchCtx, in, ix)
	if answer.Kind() == ccplugin.Retry {
		entry.FinishRetry()
		return
	}
	if decision := n.encodePluginDecision(in, claude, answer); decision != nil {
		entry.Finish("decide", decision)
		return
	}
	entry.Finish("passthrough", nil)
}

func (n *Node) BeforePluginQuestion(ctx context.Context, sid string) {
	if n.questionBook.HasOutsideAsk(sid) {
		n.codexQuestions().Publish(ctx)
	}
}

func (n *Node) encodePluginDecision(in hookwire.Input, c claudeProc, answer ccplugin.Answer) map[string]any {
	res := answer.Resolution()
	switch answer.Kind() {
	case ccplugin.Elicitation:
		out, _ := elicitationOutput(answer.Card(), res).(map[string]any)
		return out
	case ccplugin.RejectPlan:
		return map[string]any{"behavior": "deny", "message": secgate.PlanDenyMessage(res)}
	case ccplugin.ApprovePlan:
		mode := n.ResolvePlanApproval(string(in.SessionID), in.PermissionMode, answer.Card(), res, claudeowner.IsDesktopEntrypoint(c.Entrypoint))
		return secgate.PlanAllowDecision(in.ToolInput, mode)
	case ccplugin.AnswerQuestions:
		var input map[string]any
		_ = json.Unmarshal(in.ToolInput, &input)
		if input == nil {
			input = map[string]any{}
		}
		input["answers"] = res.Answers
		return map[string]any{"behavior": "allow", "updatedInput": input}
	case ccplugin.Deny:
		return map[string]any{"behavior": "deny", "message": answer.Message()}
	case ccplugin.Allow, ccplugin.AllowSession:
		// Omit updatedInput for unmodified ordinary tool allows: echoing tool_input back
		// causes Claude Code 2.1.353+ to re-run safetyCheck/dangerousRemoval and reject
		// the approved call (#43204).
		d := map[string]any{"behavior": "allow"}
		if answer.Kind() == ccplugin.AllowSession {
			d["updatedPermissions"] = []any{map[string]any{
				"type":        "addRules",
				"rules":       []any{map[string]any{"toolName": in.ToolName}},
				"behavior":    "allow",
				"destination": "session",
			}}
		}
		return d
	}
	return nil
}

// completePluginRequest withdraws only matching entries on the shared ledger.
func (n *Node) completePluginRequest(request ccplugin.Request) (int, any) {
	req, ok := request.Receipt()
	if !ok {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	proj := resident.NewPermCompleteRequest(req.SessionID, request.PID(), req.ReqID, req.ReqIDs, req.ToolUseID, req.AgentID, req.ToolName, req.Key(), req.TurnComplete())
	for _, p := range n.approvalLedger().Complete(proj, time.Now()) {
		p.CancelWithReason(req.TerminalApproval())
	}
	return http.StatusOK, map[string]any{"ok": true}
}

func (n *Node) outsideAskIDFor(sessionID, toolUseID string) string {
	if toolUseID == "" {
		if c, ok := n.outsideClaude(sessionID); ok {
			if call := n.pendingOutsideAsk(c); call != nil {
				toolUseID = call.ToolUseID
			}
		}
	}
	if toolUseID == "" {
		return ""
	}
	return outsideAskPrefix + codexask.ShortHash(sessionID+"\x00"+toolUseID)
}

func (n *Node) DismissOutsideAskFor(sessionID, toolUseID string) {
	if id := n.outsideAskIDFor(sessionID, toolUseID); id != "" {
		n.questionBook.Dismiss(sessionID, id)
	}
}

func (n *Node) HoldOutsideAskFor(sessionID, toolUseID string) {
	if id := n.outsideAskIDFor(sessionID, toolUseID); id != "" {
		n.questionBook.Hold(sessionID, id)
	}
}
