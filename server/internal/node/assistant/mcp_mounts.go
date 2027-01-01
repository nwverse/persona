package assistant

import (
	"path/filepath"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// MCPMountBook owns the per-directory assistant.prepare custom MCP mount registrations.
// Its zero value is ready for use and safe for concurrent callers.
type MCPMountBook struct {
	mu     sync.Mutex
	mounts map[string]assistantwire.AssistantMCPMounts
}

func mcpMountKey(cwd string) string {
	if cwd == "" {
		return ""
	}
	return realPath(filepath.Clean(cwd))
}

// Set stores mounts for cwd, replacing any earlier preparation for the same directory.
func (b *MCPMountBook) Set(cwd string, mounts assistantwire.AssistantMCPMounts) {
	key := mcpMountKey(cwd)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.mounts == nil {
		b.mounts = map[string]assistantwire.AssistantMCPMounts{}
	}
	b.mounts[key] = mounts
}

// Get returns the prepared MCP mounts for cwd.
func (b *MCPMountBook) Get(cwd string) assistantwire.AssistantMCPMounts {
	key := mcpMountKey(cwd)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mounts[key]
}

// Revision returns the prepared MCP mount revision for cwd.
func (b *MCPMountBook) Revision(cwd string) string {
	return b.Get(cwd).Revision
}
