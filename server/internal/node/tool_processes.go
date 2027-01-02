package node

import (
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
)

func (n *Node) assistantCallers() toolgate.Assistants[runtimeowner.Conn] {
	return toolgate.NewAssistants(n.Assistants(), n.cursor.AssistantRootStore(), n.cursorACPEnabled(), n.runtimes, assistantRuntimeDriver{n}, n.guests(nil), n.logger, procStartMarkOf)
}

func (d assistantRuntimeDriver) CanonicalSession(id string) string {
	return d.n.canonicalAssistantSession(id)
}
func (d assistantRuntimeDriver) ReconnectingAgy(line []int) bool {
	return d.n.runtimeHost != nil && d.n.runtimeHost.Companions().ReconnectingAgy(line)
}

func (d assistantRuntimeDriver) RuntimeSupportsGuest(h *runtimeowner.Conn) bool {
	return d.n.runtimeSupportsGuest(h)
}
func (d assistantRuntimeDriver) RuntimeSessionID(id string) bool   { return runtimeowner.SessionID(id) }
func (d assistantRuntimeDriver) IsAssistantSession(id string) bool { return d.n.isAssistantSession(id) }
