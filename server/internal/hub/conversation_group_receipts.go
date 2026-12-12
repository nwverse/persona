package hub

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Conversation-group writes are manager-owned mutations. A receipt is claimed only after the hub has resolved the
// effective manager, so a retry using a different selector still replays the same manager's answer while a selector
// that resolves elsewhere cannot reuse the operation id.
const (
	conversationGroupsOp      = "conversation_groups"
	conversationGroupOp       = "conversation_group"
	conversationGroupRenameOp = "conversation_group_rename"
)

func conversationGroupOpKind(pattern string) string {
	switch pattern {
	case assistantwire.RouteConversationGroups:
		return conversationGroupsOp
	case assistantwire.RouteConversationGroup:
		return conversationGroupOp
	case assistantwire.RouteConversationGroupRename:
		return conversationGroupRenameOp
	default:
		return ""
	}
}

// conversationGroupWrite resolves ownership before entering withClientOp. This preserves the route's existing manager
// admission and role checks, and lets the receipt digest bind to the effective manager rather than an untrusted header.
func (h *Hub) conversationGroupWrite(kind string, by ownerOf) http.HandlerFunc {
	receipt := h.withClientOp(kind, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Persona-Op-Id") != "" {
			// The app disconnecting does not cancel the write. Losing the manager's reply after dispatch is a
			// different failure: keep the unknown outcome, since the manager may already have committed.
			r = r.WithContext(context.WithoutCancel(r.Context()))
			h.forwardSend(w, r, managerOfContext(r))
			return
		}
		h.forwardHTTP(w, r, managerOfContext(r))
	})
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := h.owner(w, r, by)
		if !ok {
			return
		}
		receipt(w, withManager(r, id))
	}
}

func conversationGroupOpKindIs(kind string) bool {
	switch kind {
	case conversationGroupsOp, conversationGroupOp, conversationGroupRenameOp:
		return true
	default:
		return false
	}
}
