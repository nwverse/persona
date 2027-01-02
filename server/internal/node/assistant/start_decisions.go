// Wave 12-3 startup helpers that need no Node state: stderr pipe setup,
// fixed-effort validation and the final model/resume argv fragment.
package assistant

import (
	"errors"
	"io"
	"os"
	"os/exec"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// StderrPipe connects a fresh command's stderr to a pipe and returns the
// reader and a closer for the write end. It mirrors exec.Cmd.StderrPipe but
// keeps the error preconditions explicit for the assistant start path.
func StderrPipe(cmd *exec.Cmd) (io.ReadCloser, func(), error) {
	if cmd.Stderr != nil {
		return nil, nil, errors.New("exec: Stderr already set")
	}
	if cmd.Process != nil {
		return nil, nil, errors.New("exec: StderrPipe after process started")
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = w
	return r, func() { _ = w.Close() }, nil
}

// CheckFixedAssistantEffort refuses a launcher that forces an effort the
// conversation's mode cannot take.
func CheckFixedAssistantEffort(fixed, want string) error {
	if fixed != "" && want != "" && fixed != want {
		return i18n.Err("assistant-models.err_effort_unsupported")
	}
	return nil
}

// ClaudeStartArgs appends the model, permission-mode and session/resume
// arguments for a Claude Code spawn. permissionMode is empty when the mode is
// not bypass; anchor is the resume-session-at anchor for a supervision round.
func ClaudeStartArgs(model, permissionMode string, resume bool, id, anchor string) []string {
	var args []string
	if model != "" {
		args = append(args, "--model", model)
	}
	if permissionMode != "" {
		args = append(args, "--permission-mode", permissionMode)
	}
	if resume {
		args = append(args, "--resume", id)
		if anchor != "" {
			args = append(args, "--resume-session-at", anchor)
		}
	} else {
		args = append(args, "--session-id", id)
	}
	return args
}

// StartupRefusalData is the non-coded detail a failed start carries. The root keeps the RPC envelope and host marking.
func StartupRefusalData(originUnavailable bool) map[string]any {
	if !originUnavailable {
		return nil
	}
	return map[string]any{"reason": assistantwire.ReasonOriginUnavailable}
}

// IsolateStart combines execution and persisted flags; a guest is never visitor or router.
func IsolateStart(isGuest, executionVisitor, sessionVisitor, executionRouter, sessionRouter bool) (visitor, router bool) {
	visitor = !isGuest && (executionVisitor || sessionVisitor)
	router = !isGuest && !visitor && (executionRouter || sessionRouter)
	return visitor, router
}

// ValidateWarmIsolation refuses warm spares and supervision anchors for isolated starts.
func ValidateWarmIsolation(visitor, router bool, spare bool, anchor string) error {
	if visitor && (spare || anchor != "") {
		return nodekit.ErrVisitorWarm
	}
	if router && (spare || anchor != "") {
		return sessionexec.Refusal(assistantwire.CodeRouterRuntimeUnsupported,
			"router session cannot use a warm spare or supervision round", nil)
	}
	return nil
}

// claudeStart is the staged decision for a Claude process start: tool route, permission mode, execution identity
// and command modes.
type claudeStart struct {
	Visitor, Router               bool
	TurnResumeTools, VisitorTools bool // a resumed turn's restriction comes before the isolated tool set
	StartMode                     string
	Execution                     modelswitch.Execution
	Mode, Effort                  string
}

// NewClaudeStart resolves the tool route and permission start mode from facts the root probed.
func NewClaudeStart(visitor, router, isolated, spare, turnResumeDisabled bool, wantMode string) claudeStart {
	startMode := ""
	if !spare && !isolated && !router && wantMode == proto.ModeBypass {
		startMode = wantMode
	}
	return claudeStart{
		Visitor: visitor, Router: router, StartMode: startMode,
		TurnResumeTools: turnResumeDisabled, VisitorTools: !turnResumeDisabled && (visitor || router),
	}
}

// PrepareExecution removes the request context and records isolation/profile facts.
func (plan *claudeStart) PrepareExecution(execution modelswitch.Execution) {
	plan.Execution = execution
	plan.Execution.StartupContext = nil // a live or resident process must never keep the completed RPC's context
	plan.Execution.Visitor = plan.Visitor
	if plan.Router {
		plan.Execution.SessionProfile = assistantwire.SessionProfileRouter
	}
}

// ReuseKey clears shared-process keys for visitor/router sessions.
func (plan *claudeStart) ReuseKey(key string) string {
	if plan.Visitor || plan.Router {
		return ""
	}
	return key
}

// CommandModes records the mode/effort encoded in the Claude command.
func (plan *claudeStart) CommandModes(wantTUI bool, tuiMode, tuiEffort string) {
	if wantTUI {
		plan.Mode, plan.Effort = tuiMode, tuiEffort
	} else {
		plan.Mode, plan.Effort = plan.StartMode, ""
	}
}

// ValidateGuestStart checks the guest tool set before the node checks its workspace path.
func ValidateGuestStart(kind string, tools []string, room bool) error {
	if err := sessionassistant.CheckGuestToolsForKind(kind, tools); err != nil {
		if room {
			return assistantguest.ErrRoomRecord
		}
		return assistantguest.ErrAgent
	}
	return nil
}

// codexStart is the resolved visitor, workspace root selection and execution with its router profile.
type codexStart struct {
	Visitor          bool
	VisitorID        string
	UseRealWorkspace bool
	Execution        modelswitch.Execution
}

// PlanCodexStart resolves a new Codex visitor identity and workspace choice without taking the request context. origin
// is the resolved one: execution.Origin is empty when a conversation resumes without naming it.
func PlanCodexStart(execution modelswitch.Execution, origin string, sessionVisitor, sessionRouter, resume bool) (codexStart, error) {
	visitor := execution.Visitor || sessionVisitor
	visitorID := ""
	if visitor && !resume {
		if execution.StartupContext != nil {
			visitorID = sessionassistant.NewIDFrom(execution.StartupContext)
		}
		if visitorID == "" {
			return codexStart{}, nodekit.ErrVisitorMismatch
		}
	}
	execution.StartupContext = nil // a live or resident process must never keep the completed RPC's context
	if execution.IsRouter() || sessionRouter {
		execution.SessionProfile = assistantwire.SessionProfileRouter
	}
	return codexStart{
		Visitor: visitor, VisitorID: visitorID,
		UseRealWorkspace: origin == modelswitch.OriginInbox || visitor,
		Execution:        execution,
	}, nil
}

// ColdStartResume decides whether the process started for a message resumes the conversation. A Codex or Traex
// conversation resumes by its thread, so it needs no transcript file here; Claude Code needs one.
func ColdStartResume(agent string, resume, forceFreshRewind, hasTranscript bool) bool {
	return resume && !forceFreshRewind &&
		(agent == "codex" || agent == string(proto.DriverFamilyTraex) || hasTranscript)
}
