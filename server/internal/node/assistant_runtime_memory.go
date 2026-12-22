package node

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	toolMemoryRead  = "memory_read"
	toolMemoryWrite = "memory_write"
	memoryToolCap   = 64 * 1024
)

func isMemoryTool(name string) bool {
	return name == toolMemoryRead || name == toolMemoryWrite
}

func (n *Node) recordedRuntimeSessionCwd(session string) string {
	if n == nil || session == "" {
		return ""
	}
	if n.state != nil {
		if st, ok := n.state.get(session); ok && st.Cwd != "" {
			return st.Cwd
		}
	}
	if n.runtimes != nil {
		if row, _, ok := n.runtimes.rowOf(session); ok && row.Cwd != "" {
			return row.Cwd
		}
	}
	return ""
}

func (n *Node) sessionAllowsMemoryTools(session string) (string, bool) {
	if n == nil || session == "" || n.assistantOrigin(session) == originInbox || n.isVisitorSession(session) {
		return "", false
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(session, ""); isGuest {
		return "", false
	}
	cwd := n.recordedRuntimeSessionCwd(session)
	if cwd == "" || !identity.IsAssistantDir(filepath.Clean(cwd)) || (oneMemory(cwd) && n.assistantLark(context.Background()).AutoMemoryOff) {
		return "", false
	}
	return cwd, true
}

func (n *Node) memoryTools() []proto.Tool {
	return nodekit.MemoryTools(toolMemoryRead, toolMemoryWrite)
}

func (n *Node) assistantMemoryTool(_ context.Context, tool, session string, raw json.RawMessage) proto.ToolResult {
	if n == nil || session == "" {
		return proto.TextResult("Memory tools require an assistant session", true)
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(session, ""); isGuest {
		return proto.TextResult("Memory tools are not available in guest sessions", true)
	}
	if n.isVisitorSession(session) {
		return proto.TextResult("Memory tools are not available in visitor sessions", true)
	}
	if n.assistantOrigin(session) == originInbox {
		return proto.TextResult(inboxMemoryWriteRefusal, true)
	}
	cwd, ok := n.sessionAllowsMemoryTools(session)
	if !ok {
		return proto.TextResult("Memory tools are available only in the assistant workspace", true)
	}
	mode, _ := n.modesOf(session)
	argName, argContent, errMsg := nodekit.ParseMemoryToolArgs(tool, toolMemoryWrite, raw, memoryToolCap, memoryNameRe.MatchString, mode == proto.ModePlan)
	if errMsg != "" {
		return proto.TextResult(errMsg, true)
	}
	n.memoryMu.Lock()
	defer n.memoryMu.Unlock()
	dir := n.mergedMemoryDir(cwd)
	if dir == "" {
		return proto.TextResult("Assistant memory directory is unavailable", true)
	}
	return nodekit.ExecuteMemoryFileOp(dir, tool, toolMemoryRead, argName, argContent, memoryToolCap, openKnowledgeFile)
}
