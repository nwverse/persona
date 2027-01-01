package hooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// `personad ask` and `personad notify` (internal/scriptcli) reach the phone through the node's socket like the hook
// does (docs/integrations/script-cli.md). ask is an interaction of the same shapes the phone already draws: a question card when it
// has options, an allow / deny permission card when it has not. notify is a hub "notify" request (the path
// POST /api/v1/notify takes). Both are attributed to the session of the pane the caller runs in, when the caller says
// which pane that is (HookPane) and a hook has told the node what runs there.

// What the node says about a script's cards and notifications.
const (
	// scriptAgent / scriptAgentLabel: who asks, as a runtime's cards say it (docs/integrations/runtimes.md): the apps draw "Script is asking you" (in Chinese)
	// and offer no "always allow" on it.
	scriptAgent      = "script"
	scriptAgentLabel = "脚本"
	scriptAskTool    = "personad_ask"
	// notifyTimeout bounds the hub's answer to a notification.
	notifyTimeout = 15 * time.Second
	// The hub's limits of a notification's texts (hub/notify_api.go); longer ones are cut here, not refused.
	notifyTitleMost = 120
	NotifyBodyMost  = 1000
)

// ScriptSessions resolves the live pane and folder restrictions for local scripts.
type ScriptSessions interface {
	ScriptPane(pane string) (session, title string)
	Blocked(session, cwd string) bool
	NoticeTarget(pane string) (session string, blocked bool)
}

// Scripts binds local requests and replay to the same observer and connection.
type Scripts struct {
	peer     *rpc.Peer
	out      *Observer
	sessions ScriptSessions
}

func NewScripts(peer *rpc.Peer, out *Observer, sessions ScriptSessions) Scripts {
	return Scripts{peer, out, sessions}
}

func (s Scripts) source(pane, cwd string) (id, title string) {
	id, title = s.sessions.ScriptPane(pane)
	if title == "" && cwd != "" {
		title = filepath.Base(cwd)
	}
	if title == "" {
		title = scriptAgentLabel
	}
	return id, title
}

// ScriptInteractionID is the same for every attempt of one ask, so one that reconnects after a restart finds its card.
func ScriptInteractionID(attempt string) string {
	if attempt == "" {
		return "ix_" + uuid.NewString()[:12]
	}
	sum := sha256.Sum256([]byte("script-ask\x00" + attempt))
	return "ix_" + hex.EncodeToString(sum[:])[:16]
}

// Ask puts the question in front of the phone and waits.
func (s Scripts) Ask(ctx context.Context, req nodeclient.Request, owner bool, ask func(context.Context, proto.Interaction) (proto.Resolution, bool, error)) nodeclient.AskReply {
	if !owner {
		return nodeclient.AskReply{Status: nodeclient.AskUnavailable, Error: ScriptRefusal}
	}
	var a nodeclient.AskRequest
	if err := json.Unmarshal(req.Input, &a); err != nil {
		return nodeclient.AskReply{Status: nodeclient.AskInvalid, Error: "bad request"}
	}
	if err := a.Normalize(); err != nil {
		return nodeclient.AskReply{Status: nodeclient.AskInvalid, Error: err.Error()}
	}
	if s.peer == nil {
		return nodeclient.AskReply{Status: nodeclient.AskUnavailable, Error: "this node is not connected to a hub"}
	}
	sid, title := s.source(req.Pane, a.Cwd)
	if s.sessions.Blocked(sid, a.Cwd) {
		return nodeclient.AskReply{Status: nodeclient.AskUnavailable, Error: "this folder is blocked in Persona"}
	}
	now := time.Now()
	ix := proto.Interaction{
		ID: ScriptInteractionID(req.Attempt), SessionID: sid, SessionTitle: title, Cwd: a.Cwd,
		CreatedAt: now.UTC(), ExpiresAt: now.Add(a.Timeout()).UTC(), ToolName: scriptAskTool,
		Resumable: req.Attempt != "", Agent: scriptAgent, AgentLabel: scriptAgentLabel, Format: a.Format,
	}
	if len(a.Options) > 0 {
		ix.Kind = proto.IxQuestion
		q := proto.Question{Question: a.Question, Header: scriptAgentLabel}
		for _, o := range a.Options {
			q.Options = append(q.Options, proto.QuestionOption{Label: o})
		}
		ix.Questions = []proto.Question{q}
	} else {
		ix.Kind, ix.Summary = proto.IxPermission, a.Question
	}
	res, ok, err := ask(ctx, ix)
	switch {
	case errors.Is(err, ErrDisconnected):
		return nodeclient.AskReply{Retry: true}
	case err != nil:
		return nodeclient.AskReply{Status: nodeclient.AskUnavailable, Error: err.Error()}
	case !ok && !time.Now().Before(ix.ExpiresAt.Add(-500*time.Millisecond)):
		// The hub's timer and ours end at the same moment: the ask cannot tell which one it was.
		return nodeclient.AskReply{Status: nodeclient.AskTimeout}
	case !ok && res.Dismiss:
		return nodeclient.AskReply{Status: nodeclient.AskDismissed}
	case !ok:
		return nodeclient.AskReply{Status: nodeclient.AskUnavailable, Error: "the hub did not take the question"}
	}
	if ix.Kind == proto.IxPermission {
		switch {
		case res.Allow == nil:
			return nodeclient.AskReply{Status: nodeclient.AskDismissed}
		case *res.Allow:
			return nodeclient.AskReply{Status: nodeclient.AskAnswered}
		}
		return nodeclient.AskReply{Status: nodeclient.AskDenied}
	}
	answer := strings.TrimSpace(res.Answers[a.Question])
	if answer == "" && len(res.Answers) == 1 {
		for _, v := range res.Answers {
			answer = strings.TrimSpace(v)
		}
	}
	if answer == "" {
		return nodeclient.AskReply{Status: nodeclient.AskDismissed}
	}
	return nodeclient.AskReply{Status: nodeclient.AskAnswered, Answer: answer}
}

// Decision carries a local script's non-blocking rich decision to the
// manager. The connected machine is the caller identity; the pane's session
// title is only its display source. These requests are deliberately not spooled:
// a local queued id would not be a manager-durable id the script can poll.
func (s Scripts) Decision(ctx context.Context, req nodeclient.Request, owner bool) assistantwire.OutsideDecisionReply {
	if !owner {
		return assistantwire.OutsideDecisionReply{Code: "unavailable", Error: ScriptRefusal}
	}
	if s.peer == nil {
		return assistantwire.OutsideDecisionReply{Code: "unavailable", Error: "this node is not connected to a hub"}
	}
	var reply assistantwire.OutsideDecisionReply
	var err error
	switch req.Kind {
	case assistantwire.MethodDecisionRaise:
		var in nodeclient.DecisionRaiseRequest
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return assistantwire.OutsideDecisionReply{Code: "invalid_decision", Error: "bad request"}
		}
		sid, title := s.source(req.Pane, in.Cwd)
		if s.sessions.Blocked(sid, in.Cwd) {
			return assistantwire.OutsideDecisionReply{Code: "forbidden", Error: "this folder is blocked in Persona"}
		}
		reply, err = buswire.Call(ctx, s.peer, assistantwire.DecisionRaiseMethod, assistantwire.OutsideDecisionRaiseParams{
			Decision: in.Decision, Cwd: in.Cwd, Source: title,
		})
	case assistantwire.MethodDecisionGet, assistantwire.MethodDecisionWithdraw:
		var in assistantwire.OutsideDecisionIDParams
		if err := json.Unmarshal(req.Input, &in); err != nil || in.ID == "" {
			return assistantwire.OutsideDecisionReply{Code: "invalid_decision", Error: "a decision id is required"}
		}
		if req.Kind == assistantwire.MethodDecisionGet {
			reply, err = buswire.Call(ctx, s.peer, assistantwire.DecisionGetMethod, in)
		} else {
			reply, err = buswire.Call(ctx, s.peer, assistantwire.DecisionWithdrawMethod, in)
		}
	default:
		return assistantwire.OutsideDecisionReply{Code: "unavailable", Error: "this node does not support decisions"}
	}
	if err != nil {
		return assistantwire.OutsideDecisionReply{Code: "unavailable", Error: err.Error()}
	}
	return reply
}

// cutRunes cuts s to at most n characters, ending in … when it was cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// Notify has the hub alert the user's devices (hub "notify" request, the path POST /api/v1/notify takes).
// A resident node's outlives the command and the connection (hooks/notices.go).
func (s Scripts) Notify(ctx context.Context, req nodeclient.Request, owner bool, spool *Spool, replay func() *Replay) nodeclient.NotifyReply {
	if !owner {
		return nodeclient.NotifyReply{Error: ScriptRefusal}
	}
	if spool != nil {
		return s.out.Notify(ctx, s.peer, spool, req, replay())
	}
	ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()
	rep, _ := s.NotifyCall(ctx, req, "")
	return rep
}

// NotifyCall sends one, with the error of the manager's call (nil when it answered, or when nothing was asked).
// spoolID marks one a resident node may send again, for the manager to drop a repeat.
func (s Scripts) NotifyCall(ctx context.Context, req nodeclient.Request, spoolID string) (nodeclient.NotifyReply, error) {
	var nr nodeclient.NotifyRequest
	if err := json.Unmarshal(req.Input, &nr); err != nil {
		return nodeclient.NotifyReply{Error: "bad request"}, nil
	}
	if nr.DeploymentOnly && nr.DeploymentFailure == nil {
		return nodeclient.NotifyReply{Error: "deployment-only requires a failure report"}, nil
	}
	if nr.DeploymentFailure != nil && nr.DeploymentFailure.Skip != nil && !nr.DeploymentOnly {
		return nodeclient.NotifyReply{Error: "deployment skips require deployment-only"}, nil
	}
	nr.Title, nr.Body = strings.TrimSpace(nr.Title), strings.TrimSpace(nr.Body)
	if nr.Title == "" && nr.Body == "" {
		return nodeclient.NotifyReply{Error: "the notification is empty"}, nil
	}
	if s.peer == nil {
		return nodeclient.NotifyReply{Error: "this node is not connected to a hub"}, nil
	}
	params, err := nodeclient.BuildNotifyRPCParams(nr, cutRunes, notifyTitleMost, NotifyBodyMost)
	if err != nil {
		return nodeclient.NotifyReply{Error: err.Error()}, nil
	}
	if sid, blocked := s.sessions.NoticeTarget(req.Pane); sid != "" {
		if blocked {
			return nodeclient.NotifyReply{Reason: "this folder is blocked in Persona"}, nil
		}
		params["session_id"] = sid // a tap opens that session; a muted session gets nothing
	}
	if id, live := s.out.Try(ctx, spoolID); id != "" {
		params["spool_id"], params["spool_live"] = id, live
	}
	var wake struct {
		Status string `json:"status"`
	}
	var wakeErr error
	if nr.DeploymentFailure != nil {
		wakeErr = s.peer.Call(ctx, assistantwire.MethodDeploymentFailure, nr.DeploymentFailure, &wake)
	}
	if nr.DeploymentOnly {
		reply := nodeclient.NotifyReply{DeploymentWake: wake.Status}
		if wakeErr != nil {
			reply.Error = wakeErr.Error()
		}
		return reply, wakeErr
	}
	var res struct {
		Sent   bool   `json:"sent"`
		Reason string `json:"reason"`
	}
	if err := s.peer.Call(ctx, "notify", params, &res); err != nil {
		return nodeclient.NotifyReply{Error: err.Error()}, err
	}
	reply := nodeclient.NotifyReply{Sent: res.Sent, Reason: res.Reason, DeploymentWake: wake.Status}
	if wakeErr != nil {
		reply.Error = wakeErr.Error()
	}
	return reply, wakeErr
}

// Direction handles owner-only script operations. Only filing uses a machine default.
func Direction(ctx context.Context, peer *rpc.Peer, req nodeclient.Request, owner bool, local interface{ MachineID() string }) any {
	if !owner {
		return map[string]string{"status": "unavailable", "error": ScriptRefusal}
	}
	if req.Kind == nodeclient.DirectionFileKind || req.Kind == nodeclient.DirectionFilingKind {
		return fileDirection(ctx, peer, req, local.MachineID())
	}
	var out map[string]json.RawMessage
	if err := peer.Call(ctx, req.Kind, req.Input, &out); err != nil {
		return map[string]string{"status": "unavailable", "error": err.Error()}
	} else if out == nil {
		return map[string]string{"status": "unavailable", "error": "unknown kind"}
	} else {
		return out
	}
}

// fileDirection forwards `personad file-session` (direction.file, or direction.filing for its --get read) to the
// manager once. When machine_id is omitted or blank, the node fills in its own canonical machine_id before forwarding.
func fileDirection(ctx context.Context, peer *rpc.Peer, req nodeclient.Request, localMachine string) any {
	input := req.Input
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(req.Input, &fields); err != nil || fields == nil {
		return map[string]string{"status": nodeclient.DirectionInvalid, "error": "invalid " + req.Kind + " payload"}
	}
	var machineID string
	if raw, ok := fields["machine_id"]; ok {
		if err := json.Unmarshal(raw, &machineID); err != nil {
			return map[string]string{"status": nodeclient.DirectionInvalid, "error": "invalid machine_id"}
		}
	}
	if strings.TrimSpace(machineID) == "" {
		if localMachine != "" {
			encoded, _ := json.Marshal(localMachine)
			fields["machine_id"] = encoded
			if patched, err := json.Marshal(fields); err == nil {
				input = patched
			}
		}
	}
	if peer == nil {
		return map[string]string{"status": nodeclient.DirectionUnavailable, "error": "this node is not connected to a hub"}
	}
	var out map[string]json.RawMessage
	if err := peer.Call(ctx, req.Kind, input, &out); err != nil {
		return map[string]string{"status": nodeclient.DirectionUnavailable, "error": err.Error()}
	}
	if out == nil {
		return map[string]string{"status": nodeclient.DirectionUnavailable, "error": "unknown kind"}
	}
	return out
}

// Shared refusal for guest and closed-worker socket commands.
const ScriptRefusal = "this conversation cannot use this command"
