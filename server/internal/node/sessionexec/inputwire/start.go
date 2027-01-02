package inputwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WorkOptions describes the exact path session.start.work will take. A runtime
// advertising a launcher or a model list does not promise to apply a model override.
type WorkOptions struct {
	AgentType      assistantwire.AgentRuntime `json:"agent_type"`
	ModelMode      string                     `json:"model_mode"` // selectable, fixed, default
	Models         []proto.AgentModel         `json:"models,omitempty"`
	FixedModel     string                     `json:"fixed_model,omitempty"`
	InlinePrompt   bool                       `json:"inline_prompt"`
	PromptRequired bool                       `json:"prompt_required"`
	Attachments    bool                       `json:"attachments"`
}

// ArchiveResult is what session.archive / session.unarchive answer.
type ArchiveResult struct {
	Native  string `json:"native"`            // done | unsupported
	Already bool   `json:"already,omitempty"` // it was so before the call
	Via     string `json:"via,omitempty"`     // app_server | cli | runtime
	Reason  string `json:"reason,omitempty"`  // why unsupported
}

// ScriptKind records which part of a failed launch the local bundle retained.
type ScriptKind string

const (
	ScriptFile   ScriptKind = "file"
	ScriptInline ScriptKind = "inline"
)

// StartErrorText is the original diagnostic kept alongside the RPC code.
type StartErrorText string

type StartEvidence struct {
	At         time.Time      `json:"at"`
	Engine     string         `json:"engine,omitempty"`
	Pane       string         `json:"pane,omitempty"`
	Workspace  string         `json:"workspace,omitempty"`
	Cwd        string         `json:"cwd,omitempty"`
	Launcher   string         `json:"launcher,omitempty"`
	Code       string         `json:"code,omitempty"`
	Error      StartErrorText `json:"error,omitempty"`
	ScriptKind ScriptKind     `json:"script_kind,omitempty"`
}

type DialogPolicy struct {
	AcceptBypass           bool
	DeclineExternalImports bool
}

// StartReply is settled before a waiter observes the session or a keyed request is saved.
type StartReply struct {
	Session            *proto.Session           `json:"session"`
	Creation           string                   `json:"creation_id,omitempty"`
	Incarnation        string                   `json:"incarnation,omitempty"`
	Instead            *proto.StartInstead      `json:"instead,omitempty"`
	TaskTerminal       *devicewire.TaskTerminal `json:"task_terminal,omitempty"`
	Workspace          *StartWorkspace          `json:"task_workspace,omitempty"`
	Verified           proto.OptionalBool       `json:"readonly_report_channel_verified,omitempty"`
	InstructionChannel string                   `json:"task_instruction_channel,omitempty"`
}

type StartWorkspace struct {
	Task      string `json:"task_id"`
	Workspace string `json:"workspace_id"`
	Label     string `json:"label"`
}

// ClearSettings carries the terminal choices made by the CLI during a clear.
type ClearSettings struct {
	Cwd, Mode, Effort, Title string
	FreshID                  wireids.SessionID
	SameID                   bool
	Conversation             string
	Excluded                 []string
}
