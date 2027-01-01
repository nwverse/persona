package node

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/proto"
)

// runtimeLiveEvent handles a runtime's "session.live" push for one of its working, watched sessions.
// Claude terminal panes remain owned by claudestatus.go and ignore runtime live pushes.
func (n *Node) runtimeLiveEvent(h *runtimeowner.Conn, params json.RawMessage) {
	var p struct {
		SessionID string             `json:"session_id"`
		Live      *proto.SessionLive `json:"live"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" {
		return
	}
	if !n.runtimes.Owns(h, p.SessionID) || n.livePane(p.SessionID) != "" {
		return
	}
	sanitized := runtimereg.SanitizeLive(p.Live, time.Now())
	if n.runtimes.AcceptLive(n.hubWatches(), h, p.SessionID, sanitized) {
		n.pushLive(p.SessionID, sanitized)
	}
}

// acceptLive records in book what h says session id is doing and reports whether the hub is to be told. A status counts
// only from the runtime answering for a session that works; its end (nil) only for the status h gave itself.

// worksLocked: h is the connected runtime answering for session id and lists it working. Callers hold b.mu.

// reconcileLive ends the live statuses in book whose session is no longer owned by the same connected runtime, is no longer
// watched, or is no longer working, returning the session IDs that need a live: null push.
