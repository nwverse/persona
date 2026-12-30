package extmgr

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
)

// The chats of an Orca bot (docs/integrations/orca.md "A bot's chats", #50238). A bot works with its owner's rights on
// their computer, and a new chat is its owner's: only their own apps open and start one, never an extension or a device
// that may only read and answer.

// ownsBots: the caller is one of the user's own apps with full access.
func ownsBots(ctx context.Context) bool {
	p := principalOf(ctx)
	return p.Role == roleFull && !p.Paired && p.Extension == ""
}

func (h *Manager) botChatRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/agents/sessions/{id}/chats", func(w http.ResponseWriter, r *http.Request) {
		if principalOf(r.Context()).Extension != "" {
			writeErr(w, http.StatusForbidden, errors.New("an extension cannot read a bot's chats"))
			return
		}
		chats, err := h.agents.BotChats(r.Context(), r.PathValue("id"), ownsBots(r.Context()))
		if err != nil {
			agentsErr(w, err)
			return
		}
		writeJSON(w, chats)
	})
	write := func(what string, do func(context.Context, string, proto.SessionBotChatRequest) (*proto.SessionBotChatReceipt, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !ownsBots(r.Context()) {
				writeErr(w, http.StatusForbidden, errors.New("this device cannot open a bot's chats"))
				return
			}
			var in proto.SessionBotChatRequest
			if err := decodeJSONBody(w, r, &in, 1<<14); err != nil {
				writeBodyErr(w, err, err)
				return
			}
			receipt, err := do(r.Context(), r.PathValue("id"), in)
			if err != nil {
				h.logf("agents: %s a chat of %s: %s", what, r.PathValue("id"), agents.ErrorCode(err))
				agentsErr(w, err)
				return
			}
			h.logf("agents: %s a chat of %s: session %s", what, r.PathValue("id"), receipt.SessionID)
			writeJSON(w, receipt)
		}
	}
	api.HandleFunc("POST /api/v1/agents/sessions/{id}/chats", write("start", func(ctx context.Context, id string, in proto.SessionBotChatRequest) (*proto.SessionBotChatReceipt, error) {
		return h.agents.StartBotChat(ctx, id, in)
	}))
	api.HandleFunc("POST /api/v1/agents/sessions/{id}/chats/open", write("open", func(ctx context.Context, id string, in proto.SessionBotChatRequest) (*proto.SessionBotChatReceipt, error) {
		return h.agents.OpenBotChat(ctx, id, in)
	}))
}
