package hub

import (
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h *Hub) deletions() sessioncache.Deletions {
	return h.deleted.Bind(h.store, h.logf, h.deletedSessionsChanged)
}

// deleteSession is DELETE /api/v1/sessions/{mid}/{sid}: take an offline session out of the apps' lists.
func (h *Hub) deleteSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	if principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("read-only role cannot delete conversations"))
		return
	}
	id := r.PathValue("sid")
	s, found := h.decoratedSession(m, id)
	if status, err := h.deletions().Hide(r.Context(), m.cfg.ID, s, found); err != nil {
		writeErr(w, status, err)
		return
	}
	h.sessionCache.Invalidate(m.cfg.ID, id)
	h.listCache.RecentStarts().Forget(m.cfg.ID, id)
	h.sessionsChanged(m) // the apps get the list without it now
	writeJSON(w, map[string]any{"ok": true})
}

// The assistant manager owns deletion. The hub enforces the scrubbed tombstone
// it receives through fleet.sessions at its transport boundaries.
func (m *Machine) conversationDeleted(id string) bool {
	row, ok := m.session(id)
	return ok && row.IsDeleted()
}

func (h *Hub) conversationDeleted(machine, id string) bool {
	m := h.reg().MachineByID(machine)
	return m != nil && m.conversationDeleted(id)
}

// forgetChats drops what is kept of the chats ids: their pages and the text that was coming in.
func (m *Machine) forgetChats(ids []string) {
	for _, id := range ids {
		if m.hub == nil {
			return
		}
		m.hub.sessionCache.Invalidate(m.cfg.ID, id)
		m.hub.mu.Lock()
		delete(m.hub.deltas, [2]string{m.cfg.ID, id})
		delete(m.hub.deltaItems, [2]string{m.cfg.ID, id})
		m.hub.mu.Unlock()
		m.mu.Lock()
		delete(m.liveTools, id)
		m.mu.Unlock()
	}
}

func (h *Hub) conversationDeletedPush(m *Machine, id string) {
	m.forgetChats([]string{id})
	key, owner := [2]string{m.cfg.ID, id}, h.reg().MachineOwner(m.cfg.ID)
	h.mu.Lock()
	h.replay.DeleteConversation(owner, m.cfg.ID, id)
	watchers := 0
	for c := range h.clients {
		c.mu.Lock()
		if c.subs[key] {
			delete(c.subs, key)
			watchers++
		}
		c.mu.Unlock()
	}
	h.mu.Unlock()
	for i := 0; i < watchers; i++ {
		m.watcherLeft(id)
	}
	if watchers > 0 {
		go m.syncUnwatch(id)
	}
	h.broadcast(sessioncache.DeletedConversationEvent(m.cfg.ID, id))
}

// Sync the local mirror under the same response fence as fleet ingestion.
func (m *Machine) rememberConversationDeleted(row proto.Session) {
	m.conversations.Acknowledge(&m.mu, row, &m.sessions, func() {
		delete(m.liveTools, row.SessionID)
		m.raws, m.rawsOf = nil, keptList{}
	})
}

func (h *Hub) acceptConversationDeletionReply(manager string, r *http.Request, requestBody []byte, res assistantwire.HTTPResponse) error {
	var m *Machine
	row, ok, err := sessioncache.DeletionReply(manager, r, requestBody, res, func(mid string) (string, string) {
		m = h.reg().MachineByID(mid)
		if m == nil {
			return "", ""
		}
		return m.cfg.ID, h.reg().MachineOwner(m.cfg.ID)
	}, h.requestLang)
	if !ok {
		return err
	}
	m.rememberConversationDeleted(row)
	h.listCache.RecentStarts().Forget(m.cfg.ID, row.SessionID)
	h.conversationDeletedPush(m, row.SessionID)
	h.broadcastSessions(m, m.keptSessions())
	return nil
}
