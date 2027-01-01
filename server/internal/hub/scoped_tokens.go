package hub

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

func (h *Hub) scopedQuestion(ix proto.Interaction) bool {
	return ix.Kind == proto.IxQuestion && ix.ToolName != proto.SecretHandoffTool && !extsocket.HiddenFromExtensions(ix, h.extensionSessionSpace)
}

func (h *Hub) scopedPublicSession(machine, session string) bool {
	m := h.reg().MachineByID(machine)
	if m == nil {
		return false
	}
	s, ok := m.session(session)
	return ok && !sessionlist.SpaceSession(&s)
}

func scopedSendNeedsPermissionMode(s proto.Session, fields map[string]any) bool {
	for key := range fields {
		if strings.EqualFold(key, "permission_mode") {
			return true
		}
	}
	switch s.Status {
	case proto.StatusIdle, proto.StatusWorking, proto.StatusBlocked, proto.StatusDone, proto.StatusInterrupted:
		return false
	}
	return true
}

type scopedSessionSummary struct {
	SessionID string `json:"session_id"`
	MachineID string `json:"machine_id"`
	Title     string `json:"title"`
	Agent     string `json:"agent,omitempty"`
	Status    string `json:"status"`
}

type scopedChatItem struct {
	ID   string    `json:"id"`
	Seq  int       `json:"seq"`
	TS   time.Time `json:"ts"`
	Role string    `json:"role"`
	Kind string    `json:"kind"`
	Text string    `json:"text,omitempty"`
}

// Scoped sockets never replay the owner event log. Project the initial session
// snapshot and the connection's subscribed chat frames into their public shape.
func (c *client) scopedSocketFrame(data []byte) []byte {
	var frame map[string]json.RawMessage
	if json.Unmarshal(data, &frame) != nil {
		return nil
	}
	var kind string
	if json.Unmarshal(frame["type"], &kind) != nil || !httpauth.ScopedSocketEvent(kind) {
		return nil
	}
	out := map[string]any{"type": kind}
	copyFields := func(keys ...string) {
		for _, key := range keys {
			if value, exists := frame[key]; exists {
				out[key] = value
			}
		}
	}
	switch kind {
	case "hello":
		copyFields("server_version", "protocol", "client_id")
	case "pong":
		copyFields("id")
	case "sessions":
		var rows []proto.Session
		if json.Unmarshal(frame["sessions"], &rows) != nil {
			return nil
		}
		summaries := make([]scopedSessionSummary, 0, len(rows))
		for _, row := range rows {
			if !sessionlist.SpaceSession(&row) && !row.Archived {
				summaries = append(summaries, scopedSessionSummary{row.SessionID, row.MachineID, row.Title, row.Agent, row.Status})
			}
		}
		out["sessions"] = summaries
		copyFields("machine_id")
	default:
		var mid, sid string
		if json.Unmarshal(frame["machine_id"], &mid) != nil || json.Unmarshal(frame["session_id"], &sid) != nil ||
			!c.hub.scopedPublicSession(mid, sid) {
			return nil
		}
		c.mu.Lock()
		subscribed := c.subs[[2]string{mid, sid}]
		c.mu.Unlock()
		if !subscribed {
			return nil
		}
		copyFields("machine_id", "session_id")
		switch kind {
		case "items":
			var items []proto.Item
			if json.Unmarshal(frame["items"], &items) != nil {
				return nil
			}
			chat := make([]scopedChatItem, 0, len(items))
			for _, item := range items {
				visible := scopedChatItem{ID: item.ID, Seq: item.Seq, TS: item.TS, Role: item.Role, Kind: item.Kind}
				if item.Kind == "text" && (item.Role == "user" || item.Role == "assistant") && item.Injected == nil && item.Source == nil {
					visible.Text = item.Text
				}
				chat = append(chat, visible)
			}
			out["items"] = chat
			copyFields("history", "from_seq", "to_seq", "backlog", "has_more", "more_after", "fallback", "partial", "stale")
		case "delta":
			copyFields("text")
		case "live":
			var live *proto.SessionLive
			if json.Unmarshal(frame["live"], &live) != nil {
				return nil
			}
			out["live"] = live
		}
	}
	projected, _ := json.Marshal(out)
	return projected
}

func validDeviceScopes(scopes []string) bool {
	if len(scopes) == 0 {
		return false
	}
	for index, scope := range scopes {
		if !httpauth.DeviceAgentScope(scope) || slices.Contains(scopes[:index], scope) {
			return false
		}
	}
	return true
}
