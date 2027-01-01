package hub

import (
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// What an extension's token never sees of the conversations, whatever scopes it was granted (docs/extensions/extensions.md
// "Never shown to extensions"): a space's conversations (the health space's and any other) are not listed (the legacy list, the paged
// list, its totals and counts) and their items, images, info and screen are not read. A conversation the hub does not
// know is not read either: its space cannot be told. The extensions' agent.needs_you and agent.finished are not sent
// of a card or a session they are not shown (notifyws.go), nor is agent.changed (agent_changed.go).

func (h *Hub) sessionAccess() httpauth.SessionAccess {
	return httpauth.SessionAccess{Principal: func(r *http.Request) httpauth.Principal { return principalOf(r.Context()).facts() }, Owner: h.ownerExtension}
}

func (h *Hub) privateSessions() sessioncache.PrivateSessions[Machine] {
	access := h.sessionAccess()
	return sessioncache.PrivateSessions[Machine]{Restricted: access.Restricted, HideSpaces: access.HideSpaces,
		Machine: h.reg().MachineByID, ID: func(m *Machine) string { return m.cfg.ID }, Session: (*Machine).session, Deletions: h.deletions, History: h.historyReads.Readable,
		ResumeCheck: func(m *Machine) bool { return m.announces(nodeproto.ResumeOutsideHealth) }, HadList: (*Machine).hadList, Reported: (*Machine).nodeReported}
}

// ownerExtension checks the owner's trust verdict from the connection that authenticated the extension and its route.
// A legacy Assistant can confirm owner trust through a snapshot it sent on that same connection.
func (h *Hub) ownerExtension(r *http.Request) bool {
	p := principalOf(r.Context())
	c := p.extAuthConn
	if c == nil {
		return false
	}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if h.bus.current[p.Manager] != c {
		return false
	}
	select {
	case <-c.peer.Done():
		return false
	default:
	}
	return p.facts().OwnerTrust(p.extOwner, c.presence.Capabilities, func() []string {
		if profile := c.extensionOwnerProfile.Load(); profile != nil {
			return profile.ExtensionOwners
		}
		return nil
	})
}

// extensionSessionSpace reports whether machine lists conversation sid and whether it runs in a space.
func (h *Hub) extensionSessionSpace(machine, sid string) (listed, inSpace bool) {
	m := h.reg().MachineByID(machine)
	if m == nil {
		return false, false
	}
	s, ok := m.session(sid)
	return ok, ok && sessionlist.SpaceSession(&s)
}

// socketSubscribed reports whether the connection subscribes to conversation sid on machine.
func (c *client) socketSubscribed(machine, sid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subs[[2]string{machine, sid}]
}

// toldTo is what r's token reads of the to-dos on rows, cards and chats: about no to-do it may not be told of by name for an
// extension's token (extsocket.ToldBook), nil for any other reader and for an extension of the user's own (ownerExtension), which
// is shown every space.
func (h *Hub) toldTo(r *http.Request) *extsocket.ToldView {
	if !h.sessionAccess().NeedsToldView(r) {
		return nil
	}
	return h.reported.told.View(toldHost{h})
}

// toldHost is the hub as the book of what extensions may be told of asks it (extsocket.ToldHost).
type toldHost struct{ h *Hub }

func (t toldHost) Owner(machine string) (string, bool) {
	m := t.h.reg().MachineByID(machine)
	return t.h.reg().MachineOwner(machine), m != nil && m.cfg.ID == machine
}

func (t toldHost) Current(manager string, conn *byte) bool {
	return conn == nil || t.h.busConnOf(manager).listEpoch() == conn
}

func (t toldHost) Rows(machine string) []proto.Session {
	if m := t.h.reg().MachineByID(machine); m != nil {
		return m.keptSessions()
	}
	return nil
}

func (t toldHost) Cards() []proto.Interaction {
	cards, _ := t.h.reported.cards.Snapshot()
	return cards
}

func (t toldHost) Sent(machine string) []sentSession {
	t.h.sessionsMu.Lock()
	defer t.h.sessionsMu.Unlock()
	return t.h.sessionsSent[machine]
}

func (t toldHost) sockets() (out []*client) {
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	for c := range t.h.clients {
		if httpauth.Socket(c.role).Apart(c.extSocket.Apart) {
			out = append(out, c)
		}
	}
	return out
}

func (t toldHost) SendSessions(machine string) {
	h := t.h
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	if m := h.reg().MachineByID(machine); m != nil && h.listCache.Enabled() {
		h.reindexLocked(m)
	}
	rows, sent := h.sessionsSent[machine]
	sockets := t.sockets()
	if !sent || len(sockets) == 0 {
		return
	}
	full := sessioncache.SessionsMessage(machine, rows)
	var localized sessioncache.AttentionFrames
	for _, c := range sockets {
		c.queueProjected(localized.For(c.lang(), compat.ProjectJSON(full, c.canonical())))
	}
}

func (t toldHost) EndCursors() { t.h.listCache.ToldIndex().EndCursors() }

func (t toldHost) SendCard(ix proto.Interaction) {
	t.h.bus.audience.broadcast.Lock() // in the order of what else is told of the card
	defer t.h.bus.audience.broadcast.Unlock()
	kept, pending := t.h.reported.cards.Find(ix.ID)
	frame, err := json.Marshal(proto.NewInteractionEvent(kept)) // the card as it is by now
	if !pending || !kept.CreatedAt.Equal(ix.CreatedAt) || err != nil {
		return
	}
	for _, c := range t.sockets() {
		c.mu.Lock()
		if (ix.Kind != proto.IxElicitation || c.meta.features["elicitation"]) &&
			(ix.MirrorOf == "" || c.meta.features[featureApprovalMirrors] || c.urlFeatures[featureApprovalMirrors]) {
			c.queueProjected(compat.ProjectJSON(i18n.ExtensionEvent(c.frameLangLocked(), frame), c.canonical()))
		}
		c.mu.Unlock()
	}
}
