package runtimeowner

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func ConnClosed(h *Conn) bool {
	if h == nil || h.peer == nil {
		return false
	}
	select {
	case <-h.peer.Done():
		return true
	default:
		return false
	}
}

func (b *Directory) HasUnlistedAgyRuntime(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded || ConnClosed(h) {
			continue
		}
		h.mu.Lock()
		pending := h.ready && agy.IdleRuntime(cmp.Or(h.hello.Agent, h.hello.Runtime)) && h.hello.Runtime == rt && !h.sessionsListed
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

// AgyPaneRuntimeRow reads the companion row and its pane inventory from the same list update.
func (b *Directory) AgyPaneRuntimeRow(id string) (proto.Session, agyPreview, bool) {
	h := b.OwnerOf(id)
	if h == nil {
		return proto.Session{}, *newAgyPreview(), false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent) {
		return proto.Session{}, *newAgyPreview(), false
	}
	row, ok := h.rowLocked(id)
	row = cloneSession(row)
	if tasks := h.agyPaneBackground[id]; len(row.Background) == 0 && len(tasks) > 0 {
		row.Background = slices.Clone(tasks)
	}
	return row, h.agyPreviews[id], ok
}

// agyWorkEntryLocked returns the registry's turn entry for conversation, creating it. Callers hold b.mu.
func (b *Directory) agyWorkEntryLocked(conversation string) *agy.WorkTurn {
	if b.agyWork == nil {
		b.agyWork = map[string]*agy.WorkTurn{}
	}
	e := b.agyWork[conversation]
	if e == nil {
		e = &agy.WorkTurn{}
		b.agyWork[conversation] = e
	}
	return e
}

// AgyWorkBegin records an in-flight driving call to the Antigravity companion for session id.
func (b *Directory) AgyWorkBegin(h *Conn, method, id string) func(err error, settled bool) {
	if b == nil || h == nil || (!agy.MethodWritesTranscript(method) && method != "session.close") {
		return func(error, bool) {}
	}
	if h.Agent() != agyAgent {
		return func(error, bool) {}
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return func(error, bool) {}
	}
	b.mu.Lock()
	if !b.memberLocked(h) {
		b.mu.Unlock()
		return func(error, bool) {}
	}
	e := b.agyWorkEntryLocked(conversation)
	callSeq := e.BeginCall(method)
	b.mu.Unlock()

	return func(err error, settled bool) {
		now := b.presenceClock()
		b.mu.Lock()
		defer b.mu.Unlock()
		e := b.agyWork[conversation]
		if e == nil {
			return
		}
		e.Finish(method, callSeq, err, settled, h.serial, h.works(id), now)
		b.pruneAgyWorkLocked(now)
	}
}

// AgyWorkDelta records live streaming output from the Antigravity companion's own turn.
func (b *Directory) AgyWorkDelta(h *Conn, id string) {
	if b == nil || h == nil || h.Agent() != agyAgent {
		return
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return
	}
	now := b.presenceClock()
	b.mu.Lock()
	if !b.memberLocked(h) {
		b.mu.Unlock()
		return
	}
	e := b.agyWorkEntryLocked(conversation)
	e.MarkDelta(now)
	b.pruneAgyWorkLocked(now)
	b.mu.Unlock()
}

// agyWorkObserveSessionsLocked updates active companion turns from a runtime.sessions list. Callers hold b.mu.
func (b *Directory) agyWorkObserveSessionsLocked(h *Conn, agent string, list []proto.Session, now time.Time) {
	if agent != agyAgent || len(b.agyWork) == 0 {
		return
	}
	statusByConv := make(map[string]string, len(list))
	for _, s := range list {
		if conv, ok := agyConversationID(s.SessionID); ok {
			statusByConv[conv] = s.Status
		}
	}
	for conv, e := range b.agyWork {
		if !e.Active || e.OwnerSerial != h.serial {
			continue
		}
		status, listed := statusByConv[conv]
		e.Observe(status, listed, now, panebind.ExportSettleWindow)
	}
	b.pruneAgyWorkLocked(now)
}

// agyWorkRemoveConnLocked clears active turns owned by a disconnecting companion connection. Callers hold b.mu.
func (b *Directory) agyWorkRemoveConnLocked(h *Conn, now time.Time) {
	for _, e := range b.agyWork {
		e.DisconnectOwner(h.serial, now)
	}
}

func (b *Directory) pruneAgyWorkLocked(now time.Time) {
	agy.PruneWork(b.agyWork, now, panebind.PresenceActiveWindow, panebind.ExportSettleWindow, maxStarted)
}

// AgyCompanionOwnsWrite reports whether a transcript write at writtenAt is attributable to the companion's own active turn.
func (b *Directory) AgyCompanionOwnsWrite(conversation string, writtenAt, now time.Time) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.agyWork[conversation]
	if e == nil {
		return false
	}
	return e.OwnsWrite(writtenAt, now, panebind.ExportSettleWindow)
}

// AgyTurnActive reports whether the node currently has an in-flight or unsettled companion driving call for id.
func (b *Directory) AgyTurnActive(h *Conn, id string) bool {
	if b == nil || h == nil || h.Agent() != agyAgent {
		return false
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return false
	}
	now := b.presenceClock()
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.agyWork[conversation]
	if e == nil {
		return false
	}
	return e.IsActive(h.serial, now, panebind.ExportSettleWindow)
}

// UsageAgent resolves ownership, the listed row and its authorized attribution at one registry snapshot.
func (b *Directory) UsageAgent(h *Conn, id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner[id] != h || h == nil || h.superseded {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	defaultAgent := h.hello.Agent
	if defaultAgent == "" {
		defaultAgent = h.hello.Runtime
	}
	for _, row := range h.sessions {
		if row.SessionID != id {
			continue
		}
		if row.Agent == defaultAgent {
			return row.Agent
		}
		for _, launcher := range h.hello.Launchers {
			if launcher.Agent == row.Agent {
				return row.Agent
			}
		}
	}
	return ""
}

// noteLocked keeps what h's rows said beside themselves. Callers hold h.mu.
func (h *Conn) noteLocked(notes RowNotes) {
	if h.panes == nil {
		h.panes = map[string]string{}
	}
	maps.Copy(h.panes, notes.panes)
	for _, c := range notes.causes {
		if !c.stopped {
			delete(h.stopCauses, c.id)
			continue
		}
		if h.stopCauses == nil {
			h.stopCauses = map[string]proto.StopCause{}
		}
		h.stopCauses[c.id] = c.cause
	}
}

func (h *Conn) Note(notes RowNotes) {
	h.mu.Lock()
	h.noteLocked(notes)
	h.mu.Unlock()
}

// AcceptItems moves the cursor of session id to the end of a push from h, made while h answered for id under gen.
func (b *Directory) AcceptItems(book *runtimereg.Watches, h *Conn, id string, gen uint64, seq int, history string, reset bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now, ok := b.ownsGenLocked(h, id); !ok || now != gen {
		return false
	}
	book.Advance(id, seq, history, reset)
	return true
}

// AcceptLive records in book what h says session id is doing and reports whether the hub is to be told.
func (b *Directory) AcceptLive(book *runtimereg.Watches, h *Conn, id string, live *proto.SessionLive) bool {
	if live == nil {
		return book.EndLiveFrom(h.serial, id)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.worksLocked(h, id) && book.ShowLive(h.serial, id, *live)
}

// worksLocked: h is the connected runtime answering for session id and lists it working. Callers hold b.mu.
func (b *Directory) worksLocked(h *Conn, id string) bool {
	if h == nil || !b.memberLocked(h) || b.owner[id] != h {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	row, ok := h.rowLocked(id)
	return ok && row.Status == proto.StatusWorking
}

// ReconcileLive ends live statuses whose session is no longer owned by the same active runtime or no longer working.
func (b *Directory) ReconcileLive(book *runtimereg.Watches) []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var ended []string
	for id, serial := range book.LiveFrom() {
		if !(book.On(serial, id) && b.worksLocked(b.conns[serial], id)) && book.EndLiveFrom(serial, id) {
			ended = append(ended, id)
		}
	}
	return ended
}

// SwitchPeers captures the exact runtime authorities. Nil means uncertain.
func (b *Directory) SwitchPeers() map[*Conn]*rpc.Peer {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, turn := range b.agyWork {
		if turn.InFlight != 0 || turn.Active {
			return nil
		}
	}
	peers := make(map[*Conn]*rpc.Peer, len(b.conns))
	for _, c := range b.conns {
		c.mu.Lock()
		p := c.peer
		packageOnly := c.updateOnly && !c.ready && len(c.sessions) == 0
		ready := !c.updateOnly && c.ready && c.sessionsListed && c.hello.Caps.CheckIdle && !slices.ContainsFunc(c.sessions, proto.BlocksHubSwitch)
		c.mu.Unlock()
		if c.superseded || (!packageOnly && !ready) || p == nil || c.Quarantined() || !p.Quiescent() {
			return nil
		}
		if !packageOnly {
			peers[c] = p
		}
	}
	return peers
}
