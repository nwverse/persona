package organize

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func responseLang(w http.ResponseWriter, r *http.Request) i18n.Lang {
	return i18n.OfWriter(w).Or(i18n.FromRequest(r))
}

func (s *Organizer) projection(w http.ResponseWriter, r *http.Request, ids []string, hints inboxview.Hints) (map[string]assistantwire.InboxItemProjection, bool) {
	projected, err := inboxview.Project(r.Context(), responseLang(w, r), ids, hints, s.host.LinkReader(), inboxview.BindingsReader(s.host.Store()), s.host.TaskSummaries)
	if err != nil {
		s.host.Logf("inbox: read item associations: %v", err)
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, s.unavailable)
	}
	return projected, err == nil
}

func (s *Organizer) projectItems(w http.ResponseWriter, r *http.Request, items []record.InboxItem, others ...*record.InboxItem) bool {
	if !requestrole.Full(r) || len(items)+len(others) == 0 {
		return true
	}
	ids := make([]string, 0, len(items)+len(others))
	var hints inboxview.Hints
	capture := func(item *record.InboxItem) {
		ids = append(ids, item.ID)
		hints.Capture(item.ID, item.Viewed())
	}
	for i := range items {
		capture(&items[i])
	}
	for _, item := range others {
		capture(item)
	}
	projected, ok := s.projection(w, r, ids, hints)
	if !ok {
		return false
	}
	for i := range items {
		items[i].InboxItemProjection = projected[items[i].ID]
	}
	for _, item := range others {
		item.InboxItemProjection = projected[item.ID]
	}
	return true
}
