package organize

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Organizer) RegisterList(handle func(string, http.HandlerFunc)) {
	// Items of connectors (GitHub…) only go to apps that draw them (?sources=all): an older app would show a PR as
	// a mail and send a reply as one. triage says how many new items wait for the model, and why (inbox_admit.go).
	handle("GET /api/v1/inbox", func(w http.ResponseWriter, r *http.Request) {
		if !s.host.Up(w, r) {
			return
		}
		q := r.URL.Query()
		filter, err := sourceFilter(q)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		filtered := filter != (db.InboxSourceFilter{})
		all := filtered || q.Get("sources") == "all"
		if id := q.Get("scope"); id != "" { // always a whole scope (scope.go)
			s.writeInboxScoped(w, r, all, id, filter, inboxcontext.IsExtensionRequest(r) || q.Get("ai_visible") == "1")
			return
		}
		omitFolded := q.Get("folded") == "omit"
		aiVisible := inboxcontext.IsExtensionRequest(r) || q.Get("ai_visible") == "1"
		if filtered || aiVisible {
			s.writeFiltered(w, r, all, omitFolded, filtered, aiVisible, q.Get("chain") == "last", filter)
			return
		}
		if q.Has("since") { // only what changed since a list it had (inbox_delta.go)
			s.writeInboxSince(w, r, all, q.Get("chain") == "last", omitFolded, q.Get("since"))
			return
		}
		s.writeInboxList(w, r, all, omitFolded)
	})
	handle("POST /api/v1/inbox/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !s.host.Up(w, r) {
			return
		}
		in, err := inboxcontext.DecodeRefreshRequest(http.MaxBytesReader(w, r.Body, 8192))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.host.Collect(r.Context(), in); err != nil {
			s.host.Logf("inbox: refresh: %v", err)
			inboxcontext.WriteInboxRefreshError(w, err)
			return
		}
		if all := r.URL.Query().Get("sources") == "all"; inboxcontext.IsExtensionRequest(r) {
			s.writeFiltered(w, r, all, false, false, true, false, db.InboxSourceFilter{})
		} else {
			s.writeInboxList(w, r, all, false)
		}
	})
}

func (s *Organizer) writeFiltered(
	w http.ResponseWriter, r *http.Request,
	all, omitFolded, filtered, aiVisible, lean bool, filter db.InboxSourceFilter,
) {
	visCfg, providerAllowed, ok := s.gate.FilterConfig(w, r.Context(), aiVisible)
	if !ok {
		return
	}
	r, collected := inboxview.StartList(r)
	q := ledger.NewListQuery(all)
	if omitFolded {
		q = q.WithOmitFolded()
	}
	if filtered {
		q = q.WithSourceFilter(filter.Source, filter.SourceLabel)
	}
	if aiVisible {
		q = q.WithVisibility(visCfg, providerAllowed)
	}
	res := s.book.List(q)
	items, asOf := res.Items(), res.AsOf()
	collected(len(items))
	if lean {
		inboxview.ReplaceItems(items, (*record.InboxItem).Lean)
	}
	if s.projectItems(w, r, items) {
		apierr.WriteJSON(w, listResponse{AsOf: asOf, Items: items, Triage: s.host.Triage(), AIVisible: aiVisible})
	}
}

// GET /api/v1/inbox?since=<cursor> (#4740, docs/protocol/protocol.md "Inbox delta"): the items added or changed since
// the list the cursor names, and the ids gone from it, instead of the whole list.

// writeInboxSince answers GET /api/v1/inbox?since=: the delta from the list since names, or the whole list, either with
// the cursor of the list now. Without the memo's bytes it answers the whole list as before, with no cursor (and every
// chain whole).
func (s *Organizer) writeInboxSince(w http.ResponseWriter, r *http.Request, all, lean, omitFolded bool, since string) {
	owner := requestrole.Full(r)
	read := inboxview.StartRead(since == "0" && all && !lean && !omitFolded && r.URL.Query().Get("first") == "50")
	var hints inboxview.Hints
	r, collected := inboxview.StartList(r)
	listing := s.host.Listing(all).Lean(lean).Owner(owner).WithoutFolded(omitFolded).In(responseLang(w, r).Or(i18n.Default)).Reading(read)
	raws, ids, asOf, ok := s.book.ListBytes(listing, true, &hints)
	collected(len(raws))
	if !ok {
		s.writeInboxList(w, r, all, omitFolded)
		return
	}
	read.Listed()
	if owner && len(ids) != 0 && !read.Projected(s.projection(w, r, ids, hints)) {
		return
	}
	presence := s.inboxPresence(r)
	read.Answer(w, s.book.Answered(), listing.Shape(), since, ids, raws, asOf, s.inboxTriageJSON(), presence)
}

// listResponse is GET /api/v1/inbox's typed answer when the item memo is off. stored_sources is unknown when the
// store could not supply it; an older client ignores it either way.
type listResponse struct {
	AsOf          time.Time                         `json:"as_of"`
	Items         []record.InboxItem                `json:"items"`
	StoredSources *assistantwire.InboxStoredSources `json:"stored_sources,omitempty"`
	Triage        assist.TriageStatus               `json:"triage"`
	AIVisible     bool                              `json:"ai_visible,omitempty"`
}

// writeInboxList writes GET /api/v1/inbox's answer for all (and POST /api/v1/inbox/refresh's): the bytes
// apierr.WriteJSON writes of listResponse, its keys in declaration order, HTML escaped as encoding/json escapes
// them and a newline at the end, with each item's kept bytes in place.
func (s *Organizer) writeInboxList(w http.ResponseWriter, r *http.Request, all, omitFolded bool) {
	presence := s.inboxPresence(r)
	r, collected := inboxview.StartList(r)

	var hints inboxview.Hints
	owner := requestrole.Full(r)
	raws, ids, asOf, ok := s.book.ListBytes(s.host.Listing(all).Owner(owner).WithoutFolded(omitFolded), owner && s.host.LinkReader() != nil, &hints)
	collected(len(raws))
	if ok && (!s.projectInboxBytes(w, r, ids, hints, raws) || inboxview.WriteList(w, raws, asOf, s.inboxTriageJSON(), presence)) {
		return
	}
	q := ledger.NewListQuery(all)
	if omitFolded {
		q = q.WithOmitFolded()
	}
	res := s.book.List(q)
	items, asOf := res.Items(), res.AsOf()
	if s.projectItems(w, r, items) {
		apierr.WriteJSON(w, listResponse{AsOf: asOf, Items: items, StoredSources: presence, Triage: s.host.Triage()})
	}
}

func (s *Organizer) inboxTriageJSON() json.RawMessage {
	raw, _ := json.Marshal(s.host.Triage()) // Triage contains only strings and counts.
	return raw
}

func (s *Organizer) projectInboxBytes(w http.ResponseWriter, r *http.Request, ids []string, hints inboxview.Hints, raws [][]byte) bool {
	if len(ids) == 0 || !requestrole.Full(r) {
		return true
	}
	projected, ok := s.projection(w, r, ids, hints)
	inboxview.AppendProjections(raws, ids, projected)
	return ok
}

func (s *Organizer) inboxPresence(r *http.Request) *assistantwire.InboxStoredSources {
	stored, known := s.StoredSources(r.Context())
	if !known {
		return nil
	}
	return &stored
}

// StoredSources reports every built-in source the manager retains, not only the sources in the bounded list.
// Memory covers changes not saved yet; the store also covers completed history memory no longer holds. A failed store
// read makes the answer unknown, never an empty archive, so clients keep their previous source entries visible.
func (s *Organizer) StoredSources(ctx context.Context) (assistantwire.InboxStoredSources, bool) {
	out := s.book.SourcePresence()
	if st := s.rows(); st != nil {
		stored, err := ledger.StoredSourcesFromStore(ctx, st)
		if err != nil {
			s.host.Logf("inbox: stored sources: %v", err)
			return assistantwire.InboxStoredSources{}, false
		}
		out.Lark = out.Lark || stored.Lark
		out.Mail = out.Mail || stored.Mail
	}
	return out, true
}
