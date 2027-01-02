package assistant

import (
	"maps"
	"path/filepath"
	"slices"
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

// A caller must not be able to replace a prepared command or its environment
// by mutating a slice or map after prepare, or through a previous read.
func copyMounts(m assistantwire.AssistantMCPMounts) assistantwire.AssistantMCPMounts {
	m.ExtensionPins = slices.Clone(m.ExtensionPins)
	m.Servers = slices.Clone(m.Servers)
	for i := range m.Servers {
		s := &m.Servers[i]
		s.Args = slices.Clone(s.Args)
		s.Env = maps.Clone(s.Env)
	}
	return m
}

// Set stores mounts for cwd, replacing any earlier preparation for the same directory.
func (b *MCPMountBook) Set(cwd string, mounts assistantwire.AssistantMCPMounts) {
	key := mcpMountKey(cwd)
	mounts = copyMounts(mounts)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.mounts == nil {
		b.mounts = map[string]assistantwire.AssistantMCPMounts{}
	}
	b.mounts[key] = mounts
}

func (b *MCPMountBook) snapshot(cwd string) assistantwire.AssistantMCPMounts {
	key := mcpMountKey(cwd)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mounts[key]
}

// Get returns the prepared MCP mounts for cwd.
func (b *MCPMountBook) Get(cwd string) assistantwire.AssistantMCPMounts {
	return copyMounts(b.snapshot(cwd))
}

// Revision returns the prepared MCP mount revision for cwd.
func (b *MCPMountBook) Revision(cwd string) string {
	return b.snapshot(cwd).Revision
}
