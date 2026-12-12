// Package navprefshttp serves the original navigation setting and its partial writes.
//
//persona:layer application
package navprefshttp

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
)

// Key holds start, pages, Overview and phone tabs.
const Key = "navigation"

const sidebarOmittedKey = "navigation.sidebar_omitted"

type Store interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

type SidebarStore interface {
	Store
	PutSettings(context.Context, map[string]any) error
}

type handler struct {
	store   func() Store
	mu      *sync.Mutex
	publish func(context.Context, navprefs.Record)
}

// Routes binds the original navigation contract. The mutex also covers the assistant's sidebar updates.
func Routes(bind func(string, http.HandlerFunc), store func() Store, mu *sync.Mutex, publish func(context.Context, navprefs.Record)) {
	h := handler{store: store, mu: mu, publish: publish}
	bind("GET /api/v1/navigation", h.get)
	bind("PUT /api/v1/navigation", h.put)
}

func (h handler) get(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	n, err := load(r.Context(), h.store())
	h.mu.Unlock()
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, n)
}

func load(ctx context.Context, store Store) (navprefs.Record, error) {
	var record navprefs.Record
	if store == nil {
		return record, nil
	}
	if _, err := store.Setting(ctx, Key, &record); err != nil {
		return navprefs.Record{}, err
	}
	var omitted []string
	if _, err := store.Setting(ctx, sidebarOmittedKey, &omitted); err != nil {
		return navprefs.Record{}, err
	}
	record.SidebarOmitted = navprefs.ProjectSidebarOmitted(omitted)
	return record, nil
}

func save(ctx context.Context, store Store, record, changed navprefs.Record) error {
	record.SidebarOmitted = nil
	if changed.SidebarOmitted == nil {
		return store.PutSetting(ctx, Key, record)
	}
	if !changed.HasLegacyFields() {
		return store.PutSetting(ctx, sidebarOmittedKey, changed.SidebarOmitted)
	}
	batch, ok := store.(SidebarStore)
	if !ok {
		return errors.New("navigation requires atomic settings writes")
	}
	return batch.PutSettings(ctx, map[string]any{Key: record, sidebarOmittedKey: changed.SidebarOmitted})
}

func (h handler) put(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only a device with full access may change the start page"))
		return
	}
	var body navprefs.Record
	if err := reqbody.Decode(w, r, &body, 64<<10); err != nil {
		reqbody.WriteErr(w, err, errors.New("invalid navigation preferences"))
		return
	}
	if err := body.Check(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	st := h.store()
	if st == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("the start page needs a database"))
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n, err := load(r.Context(), st)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	changed := n.Apply(body)
	if changed.Pages != body.Pages {
		if err := changed.Pages.Check(); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if err := save(r.Context(), st, n, changed); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	h.publish(r.Context(), changed)
	apierr.WriteJSON(w, n)
}
