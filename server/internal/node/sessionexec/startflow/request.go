package startflow

import (
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionStartParams is what session.start and session.start.work read of their request. handleMethod's shared parameters
// embed it, so a call that is no start reads the same fields.
type SessionStartParams struct {
	SessionID               string                     `json:"session_id"`
	CreationID              string                     `json:"creation_id"`
	Incarnation             string                     `json:"incarnation"`
	TodoCreationID          string                     `json:"todo_creation_id"`
	OpID                    string                     `json:"op_id"`
	ExclusiveWorkspace      bool                       `json:"exclusive_workspace"`
	CodexEffortFallback     string                     `json:"codex_effort_fallback"`
	TaskTerminalToken       string                     `json:"task_terminal_token"`
	Cwd                     string                     `json:"cwd"`
	Launcher                string                     `json:"launcher"`
	RequireLauncher         bool                       `json:"require_launcher"`
	AgentType               string                     `json:"agent_type"`
	Model                   string                     `json:"model"`
	ModelAliases            proto.ModelAliases         `json:"model_aliases"`
	ExplicitModel           string                     `json:"explicit_model"`
	ModelFingerprint        string                     `json:"model_fingerprint"`
	Prompt                  string                     `json:"prompt"`
	CompactHandoffID        string                     `json:"compact_handoff_id"`
	ResumeSessionID         string                     `json:"resume_session_id"`
	ResumeAutomatic         bool                       `json:"resume_automatic"`
	ResumeOutsideHealth     bool                       `json:"resume_outside_health"` // session.start: an extension's resume the hub does not list (resumeOutsideHealth)
	Host                    string                     `json:"host"`                  // session.start: the enabled host to open in ("" the default host, #2576)
	TaskID                  string                     `json:"task_id"`
	WorkspaceID             string                     `json:"workspace_id"`
	WorkspaceLabel          string                     `json:"workspace_label"`
	ReopenWorktreeWorkspace bool                       `json:"reopen_worktree_workspace"`
	NameHint                string                     `json:"name_hint"` // session.start: what a start whose first message goes after it is named after (codexapp_new.go)
	Images                  []proto.Image              `json:"images"`
	InPane                  string                     `json:"in_pane"` // session.start: a failed start's kept tab to start in (startremedy.go)
	TabName                 *string                    `json:"tab_name"`
	DesktopProjectID        string                     `json:"desktop_project_id"`
	IdempotencyKey          string                     `json:"idempotency_key"`
	ContentTaint            *proto.ContentTaint        `json:"content_taint,omitzero"`
	ClearContentTaint       bool                       `json:"clear_content_taint,omitempty"`
	BoundaryConstraints     *proto.BoundaryConstraints `json:"boundary_constraints,omitempty"`
	ToolEnv                 map[string]string          `json:"tool_env,omitempty"`
	Async                   bool                       `json:"async"`
	DeferMCP                bool                       `json:"defer_mcp"` // a supervised agy start links its role before MCP and the first prompt
	Title                   *string                    `json:"title"`
	TitlePlaceholder        *bool                      `json:"title_placeholder"` // true: local tab placeholder; false: explicit title; nil: legacy peer
	PermissionMode          string                     `json:"permission_mode"`
	EnforceReadonly         bool                       `json:"enforce_readonly"` // hub-resolved readonly capability, independent of the legacy permission mode (Y1)
	SkipLiveReplies         bool                       `json:"skip_live_replies,omitempty"`
	PlanThen                string                     `json:"plan_then"`     // session.start in plan mode: the mode after its plan (planthen.go)
	SecretTicket            string                     `json:"secret_ticket"` // session.start: a hand-off's values for this new Claude Code start (secgate/secrets)
	Effort                  string                     `json:"effort"`
	Orchestrator            *proto.OrchestratorConfig  `json:"orchestrator"`
	Speed                   string                     `json:"speed"`
	ServiceTier             string                     `json:"service_tier"`
	Ultracode               *bool                      `json:"ultracode"`
	TaskAttachments         string                     `json:"task_attachments"`
	TaskInstructions        string                     `json:"task_instructions"`
	Goal                    string                     `json:"goal"` // session.start: a /goal typed after the first message is in (startgoal.go)
	MessageSource           *proto.MessageSource       `json:"message_source"`
	ClientMsgID             string                     `json:"client_msg_id"`
	Configured              bool                       `json:"configured"` // launchers.models, .probe, .http, .model.check: hub.json names this launcher

	// Optional guest fields of the assistant.send wire request.
	Guest *struct {
		Tools   []string `json:"tools"`
		Kind    string   `json:"kind,omitempty"`
		WebRead *bool    `json:"web_read,omitempty"`
	} `json:"guest"`

	ModelSource     modelhttp.Source `json:"model_source"`
	VisitorBind     string           `json:"visitor_bind"`
	VisitorRuntime  string           `json:"visitor_runtime"`  // the runtime a visitor's start is for, under the id given
	Visitor         bool             `json:"visitor"`          // manager-vouched visitor-tree session
	NewSessionID    string           `json:"new_session_id"`   // assistant.send: start the new conversation under this id
	ConfiguredAgent string           `json:"configured_agent"` // strict work-session options: hub.json specifies the harness
	IsSubagent      bool             `json:"is_subagent"`
	ParentSessionID string           `json:"parent_session_id"`
	ParentMachineID string           `json:"parent_machine_id"`
	SubagentOrigin  string           `json:"subagent_origin"`
}
