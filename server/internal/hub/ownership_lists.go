package hub

import (
	"bytes"
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/hub/routeowner/lists"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ---- merged lists ----

// mergedLists are the list routes whose answer the hub merges over every manager (route → the array that is the
// list); each item gets "manager". The rest of the answer is the default manager's.
var mergedLists = map[string]string{
	"GET /api/v1/inbox":                   "items",
	"GET /api/v1/inbox/sources":           "source_options",
	"GET /api/v1/todos":                   "todos",
	"GET /api/v1/extensions":              "extensions",
	"GET /api/v1/extensions/-/web-shells": "web_shells",
	"GET /api/v1/plugins":                 "plugins",
	"GET /api/v1/connectors":              "connectors",
}

// pagedLists are list routes paged by a cursor (route → the array that is the list): a cursor is one manager's, so
// these are never merged. The manager the request names answers, else the default (pagedList); each item gets
// "manager" as in a merged list, so it is reached the same way. The apps ask each manager and merge the pages.
var pagedLists = map[string]string{
	"GET /api/v1/inbox/done": "items",
}

// listHost supplies live connections, identity and the normal HTTP relay. The
// list reader owns participant order, response composition and reuse.
type listHost struct{ h *Hub }

func (h *Hub) lists() lists.Reader {
	return h.listReads.Reader(listHost{h}, h.managerSelector(), gzipWanted, &gzipWriters)
}

func (a listHost) DefaultOwner(ctx context.Context) string { return a.h.defaultOwner(ctx) }
func (a listHost) DefaultOwnerOrErr(ctx context.Context) (string, error) {
	return a.h.defaultOwnerOrErr(ctx)
}
func (a listHost) Connected() []string {
	var ids []string
	for _, p := range a.h.busRoster() {
		if p.Role == bus.RoleManager {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

func (a listHost) Installed(ctx context.Context) ([]string, error) {
	var ids []string
	if a.h.builtinManager(assistantwire.AssistantID) {
		ids = append(ids, assistantwire.AssistantID)
	}
	if store := a.h.busStore(); store != nil {
		idents, err := a.h.busIdentities(ctx, store)
		if err != nil {
			return nil, err
		}
		for _, p := range idents {
			if p.Role == bus.RoleManager {
				ids = append(ids, p.ID)
			}
		}
	}
	return ids, nil
}

func (a listHost) RequestOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	return a.h.owner(w, r, a.h.byRequest)
}
func (a listHost) Caller(r *http.Request) (string, string, bool) {
	p := principalOf(r.Context())
	return p.Role, p.Extension, p.Role == roleExtension
}
func (a listHost) Language(r *http.Request) i18n.Lang { return a.h.requestLang(r) }
func (a listHost) Revoked(id string) bool {
	conn := a.h.busConnOf(id)
	return conn != nil && conn.tokenRevoked.Load()
}
func (a listHost) Capability(id, capability string) int { return a.h.archiveManagerHas(id, capability) }
func (a listHost) Forward(w http.ResponseWriter, r *http.Request, id string) {
	a.h.forwardHTTP(w, r, id)
}
func (listHost) RelayQuery(raw string) string { return relayQuery(raw) }

// ReadBody reads r's body (a list request has none, or a small one) so every manager can be asked with it; it
// answered when it fails.
func (listHost) ReadBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	var b bytes.Buffer
	if _, err := b.ReadFrom(http.MaxBytesReader(w, r.Body, busHTTPLimit)); err != nil {
		writeBodyErr(w, err, err)
		return nil, err
	}
	return b.Bytes(), nil
}

// notifyManagers sends every connected manager a one-way event (what the hub saw that is no one manager's: the apps
// it has, a mute, a source with something new); errBusOffline when none is connected.
func (h *Hub) notifyManagers(event string, params any) error {
	sent := false
	for _, p := range h.busRoster() {
		if p.Role == bus.RoleManager && h.notifyBus(p.ID, event, params) == nil {
			sent = true
		}
	}
	if !sent {
		return errBusOffline
	}
	return nil
}
