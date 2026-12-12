package node

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// localSystemLayer changes only the launch text. Keep the manager's policy
// intact in process fingerprints, persisted sessions and role comparisons.
func (n *Node) localSystemLayer(cwd string, m modelExecution) string {
	if m.IsMain && m.Origin != originInbox && m.External == nil {
		m.SupervisionInstructions = n.guidedMainPolicy(cwd, m.SupervisionRole, m.SupervisionInstructions)
	}
	return m.systemLayer()
}

// A stale directory or a policy from a different manager cannot select the guide.
func (n *Node) guidedMainPolicy(cwd string, role assistantwire.SupervisionRole, policy string) string {
	if role != assistantwire.SupervisionRoleMain || policy == "" || cwd == "" {
		return policy
	}
	key := assistantPrepareDir(cwd)
	n.mu.Lock()
	prepared := n.assistantPrepared[key].guidedReference
	n.mu.Unlock()
	if prepared != policy {
		return policy
	}
	data, err := os.ReadFile(filepath.Join(cwd, prompts.SupervisionReferenceFile))
	if err != nil || string(data) != policy {
		return policy
	}
	return prompts.RenderGuidedSupervisionPointer()
}
