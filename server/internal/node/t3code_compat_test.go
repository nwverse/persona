package node

import (
	"net"

	"github.com/nwverse/persona/server/internal/agentexec/t3code"
)

// Test-only compatibility aliases so the existing node harness/integration tests keep
// compiling against the bridge implementation now in agentexec/t3code. White-box unit
// tests that set unexported fields or call unexported methods live in the t3code package.

type t3codeBridge = t3code.Bridge
type t3codeQuestion = t3code.Question
type t3codeWaitingFileBody = t3code.WaitingFileBody
type t3codeWaiting = t3code.Waiting
type t3codeThreadListed = t3code.ThreadListed

var t3codeModes = t3code.Modes

func newT3CodeMCP(endpoint, token string) *t3code.MCP { return t3code.NewMCP(endpoint, token) }

func newT3CodeBridge(mcp *t3code.MCP, conn net.Conn, logf func(string, ...any)) *t3code.Bridge {
	return t3code.NewBasicBridge(mcp, conn, logf)
}

const (
	t3codeStateDB     = t3code.StateDB
	t3codeWaitingFile = t3code.WaitingFile
)

func newT3CodeWaitingForTest(thread t3codeThreadListed) *t3codeWaiting {
	return t3code.NewWaitingForTest(thread)
}
func t3codeWithinCeiling(m string) bool { return t3code.WithinCeiling(m) }

const t3codeAttachmentOnly = t3code.AttachmentOnly

var (
	t3codeAgent       = t3code.AgentForTest
	t3codeAnswers     = t3code.AnswersForTest
	t3codeAskID       = t3code.AskIDForTest
	t3codeInteraction = t3code.InteractionForTest
	t3codeItem        = t3code.ItemForTest
	t3codeLaunchTitle = t3code.LaunchTitleForTest
	t3codeLive        = t3code.LiveForTest
	t3codeMCPEndpoint = t3code.MCPEndpointForTest
	t3codeMode        = t3code.ModeForTest
	t3codeSessionID   = t3code.SessionIDForTest
)
var t3codeRuntimeModes = t3code.RuntimeModes

const t3codeMCPProtocol = t3code.MCPProtocol

type (
	t3codeClaude    = t3code.Claude
	t3codeToolError = t3code.ToolError
)

func newT3CodeBridgeForTest(stateDB string, logf func(string, ...any)) *t3code.Bridge {
	return t3code.NewBridgeForTestState(stateDB, logf)
}

type t3codeProject = t3code.Project
type t3codeTimelineItem = t3code.TimelineItem

const t3codeWaitingPrefix = t3code.WaitingPrefix

func newT3CodeClaude(session string, earlier []string, codex string) t3codeClaude {
	return t3code.NewClaudeForTest(session, earlier, codex)
}
