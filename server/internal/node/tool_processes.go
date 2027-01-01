package node

import (
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
)

func (n *Node) assistantCallers() toolgate.Assistants[runtimeConn] {
	return toolgate.NewAssistants(n.Assistants(), &n.cursor.roots, n.cursorACPEnabled(), n.runtimes, assistantRuntimeDriver{n}, n.guests(nil), n.logger, procStartMarkOf)
}

func (d assistantRuntimeDriver) CanonicalSession(id string) string {
	return d.n.canonicalAssistantSession(id)
}
func (d assistantRuntimeDriver) ReconnectingAgy(line []int) bool {
	return d.n.runtimeHost != nil && d.n.runtimeHost.reconnectingAgy(line)
}

func (d assistantRuntimeDriver) RuntimeSupportsGuest(h *runtimeConn) bool {
	return d.n.runtimeSupportsGuest(h)
}
func (d assistantRuntimeDriver) RuntimeSessionID(id string) bool   { return runtimeSessionID(id) }
func (d assistantRuntimeDriver) IsAssistantSession(id string) bool { return d.n.isAssistantSession(id) }

func (b *runtimeRegistry) WorkerSnapshot(closed, active bool, parent func(int) (int, error)) []toolgate.Worker[runtimeConn] {
	if parent == nil {
		parent = parentPID
	}
	return workerSnapshot(b.assistantWorkersFiltered(closed, active, parent))
}

func workerSnapshot(workers []runtimeAssistantWorker) []toolgate.Worker[runtimeConn] {
	out := make([]toolgate.Worker[runtimeConn], len(workers))
	for i, w := range workers {
		out[i] = w.identity()
	}
	return out
}

func (w runtimeAssistantWorker) identity() toolgate.Worker[runtimeConn] {
	return toolgate.NewWorker(w.host, w.runtimePID, w.pid, w.procID, w.session)
}

func (b *runtimeRegistry) SessionOwner(id string) (*runtimeConn, bool) {
	h, _, known := b.belongs(id)
	return h, known
}

func (b *runtimeRegistry) HostStatus(h *runtimeConn) (int, bool) {
	if h == nil {
		return 0, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pid, h.hello.Caps.Assistant
}
