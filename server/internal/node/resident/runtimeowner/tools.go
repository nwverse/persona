package runtimeowner

import (
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
)

func (b *Directory) WorkerSnapshot(closed, active bool, parent func(int) (int, error)) []toolgate.Worker[Conn] {
	if parent == nil {
		parent = parentPID
	}
	workers := b.assistantWorkersFiltered(closed, active, parent)
	out := make([]toolgate.Worker[Conn], len(workers))
	for i, w := range workers {
		out[i] = w.Identity()
	}
	return out
}

func (w AssistantWorker) Identity() toolgate.Worker[Conn] {
	return toolgate.NewWorker(w.host, w.runtimePID, w.pid, w.procID, w.session)
}

func (b *Directory) SessionOwner(id string) (*Conn, bool) {
	h, _, known := b.Belongs(id)
	return h, known
}

func (b *Directory) HostStatus(h *Conn) (int, bool) {
	if h == nil {
		return 0, false
	}
	// Retain the PID for lineage checks, but only a live member can
	// supply assistant authority.
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pid, b.readyMemberLocked(h) && h.hello.Caps.Assistant
}

// The registry provides observations. It does not choose a caller or resolve
// competing claims to a session.
func (b *Directory) LocalProcess(line, desktopPIDs []int) (*Conn, int, string, toolgate.RuntimeKind) {
	var h *Conn
	var at int
	if len(desktopPIDs) == 0 {
		h, at = b.LocalIn(line)
	} else {
		h, at = b.LocalAgyDesktopIn(line, desktopPIDs)
	}
	if h == nil || at <= 0 {
		return nil, at, "", toolgate.RuntimeKind{}
	}
	pinned := b.SessionForPID(h, line[at])
	h.mu.Lock()
	kind := toolgate.NewRuntimeKind(h.hello.Runtime, h.hello.Agent, h.daemon != "")
	h.mu.Unlock()
	return h, at, pinned, kind
}

func (b *Directory) SessionWithSuffix(h *Conn, suffix string, live bool) string {
	if live {
		return b.UniqueLiveSessionWithSuffix(h, suffix)
	}
	return b.uniqueSessionWithSuffix(h, suffix)
}
