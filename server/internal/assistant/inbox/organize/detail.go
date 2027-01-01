package organize

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// RegisterDetail adds the per-item read and filing routes. The chat remains
// the knowledge base's response type and is looked up only for a full device.
func RegisterDetail[Chat any](s *Organizer, handle func(string, http.HandlerFunc),
	chatOf func(context.Context, *record.InboxItem) *Chat,
	offers func(context.Context, *record.InboxItem, i18n.Lang, url.Values) (*assistantwire.InboxHandoffOffers, inboxreconcile.UnavailableChats),
	file func(context.Context, string, bool, bool) (record.InboxItem, error)) {
	handle("GET /api/v1/inbox/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !s.host.Up(w, r) {
			return
		}
		extVis := inboxcontext.IsExtensionRequest(r)
		visCfg, providerAllowed, visOK := s.gate.FilterConfig(w, r.Context(), extVis)
		if !visOK {
			return
		}
		c, exists, visible := s.book.DetailShown(r.PathValue("id"), visCfg, providerAllowed, extVis)
		if exists && extVis && !visible {
			apierr.Write(w, http.StatusNotFound, ledger.ErrNoItem)
			return
		}
		ok := exists
		if !ok { // a done item of the history memory no longer holds (history.go)
			var err error
			if c, ok, err = s.StoredItem(r.Context(), r.PathValue("id")); err != nil {
				s.host.Logf("inbox: read a done item: %v", err)
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, s.unavailable)
				return
			}
			if ok && extVis {
				ok = s.book.VisibleCopy(&c, visCfg, providerAllowed)
			}
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, ledger.ErrNoItem)
			return
		}
		// Its knowledge base chat (inbox_kb_chat.go) and how it can be handed off (inbox_offers.go), for the user's own
		// apps: an extension reading the item learns nothing of the user's Agents.
		var chat *Chat
		var handoff *assistantwire.InboxHandoffOffers
		var unavailable inboxreconcile.UnavailableChats
		if !s.projectItems(w, r, nil, &c) {
			return
		}
		if requestrole.Full(r) {
			chat = chatOf(r.Context(), &c)
			handoff, unavailable = offers(r.Context(), &c, responseLang(w, r), r.URL.Query())
		}
		apierr.WriteJSON(w, struct {
			record.InboxItem
			ReplyTarget *record.InboxMailTarget           `json:"reply_target,omitempty"`
			KBChat      *Chat                             `json:"kb_chat,omitempty"`
			Handoff     *assistantwire.InboxHandoffOffers `json:"handoff,omitempty"`
			Unavailable inboxreconcile.UnavailableChats   `json:"handoff_unavailable,omitempty"`
		}{c, record.MailTargetOf(c.Mail), chat, handoff, unavailable})
	})
	handle("POST /api/v1/inbox/{id}/done", func(w http.ResponseWriter, r *http.Request) {
		if !s.gate.ItemUp(w, r) {
			return
		}
		done, dismiss, err := inboxcontext.DecodeDoneRequest(r.Body)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		it, err := file(r.Context(), r.PathValue("id"), done, dismiss)
		if err != nil {
			inboxcontext.WriteSetInboxDoneError(w, err, errors.Is(err, ledger.ErrNoItem))
			return
		}
		apierr.WriteJSON(w, it)
	})
}

// StoredItem is a done item memory no longer holds, as GET /api/v1/inbox/{id} answers it (listed, with its
// context), read from its row; false when there is none (or no database). It is not taken back into memory.
func (s *Organizer) StoredItem(ctx context.Context, id string) (record.InboxItem, bool, error) {
	st := s.rows()
	if st == nil {
		return record.InboxItem{}, false, nil
	}
	rows, err := st.DoneInboxItemsByID(ctx, []string{id})
	if err != nil || len(rows) == 0 {
		return record.InboxItem{}, false, err
	}
	var it record.InboxItem
	if json.Unmarshal(rows[0], &it) != nil || it.ID != id {
		return record.InboxItem{}, false, nil
	}
	return s.book.StoredShown(&it), true, nil
}

// Restore takes the done items of ids that only the database holds back into memory, so a reopen finds them.
func (s *Organizer) Restore(ctx context.Context, ids []string) {
	s.host.SyncHandoff(ctx)
	s.book.RestoreDone(ctx, ids)
}
