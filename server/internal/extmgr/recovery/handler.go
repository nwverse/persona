// Package recovery serves owner-confirmed restoration of one extension's storage recovery data.
// The extension-specific store and error mapping are supplied by the composition root; the
// manager only mounts the routes behind its admin authorization.
//
//persona:layer application
package recovery

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Store reads matching snapshots and restores one current account's recovery data. The returned
// value is the extension's own JSON view and is written through unchanged.
type Store interface {
	List(context.Context, extension.Record) (any, error)
	Restore(context.Context, extension.Record, string, time.Time) error
}

// HTTPError maps an extension-domain error to the admin API response. Key is an i18n message key
// under the extension-storage namespace.
type HTTPError struct {
	status int
	code   string
	key    string
}

// NewHTTPError builds the mapped error response.
func NewHTTPError(status int, code, key string) HTTPError {
	return HTTPError{status: status, code: code, key: key}
}

// ErrorMapper optionally translates the extension's typed errors before the generic storage
// classification. Implementations live with the extension adapter in the composition root.
type ErrorMapper interface {
	MapRecoveryError(error) (HTTPError, bool)
}

// Registry resolves the exact currently installed package from the route ID.
type Registry interface {
	SnapshotExact(string) *extension.Extension
}

// Handler serves admin requests; route registration enforces owner authorization.
type Handler struct {
	extensionID string
	store       Store
	registry    Registry
	run         func(context.Context, func() error) error
}

func NewHandler(extensionID string, store Store, registry Registry, run func(context.Context, func() error) error) *Handler {
	return &Handler{extensionID: extensionID, store: store, registry: registry, run: run}
}

func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if mapper, ok := h.store.(ErrorMapper); ok {
		if mapped, ok := mapper.MapRecoveryError(err); ok {
			apierr.WriteCode(w, mapped.status, mapped.code, i18n.Err(mapped.key))
			return
		}
	}
	code, key, status := storage.Classify(err)
	apierr.WriteCode(w, status, code, i18n.Err("extension-storage."+key))
}

func (h *Handler) record(r *http.Request) (extension.Record, bool) {
	if h.registry == nil {
		return extension.Record{}, false
	}
	p := h.registry.SnapshotExact(r.PathValue("id"))
	if p == nil || p.Record.ID != h.extensionID {
		return extension.Record{}, false
	}
	return p.Record, true
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	record, ok := h.record(r)
	if !ok {
		h.writeError(w, r, storage.ErrNotFound)
		return
	}
	if h.store == nil {
		h.writeError(w, r, storage.ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	view, err := h.store.List(ctx, record)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	apierr.WriteJSON(w, view)
}

func (h *Handler) Restore(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccountID  string `json:"account_id"`
		Generation string `json:"generation"`
		Confirm    bool   `json:"confirm_same_account"`
	}
	if !storage.ReadRequest(w, r, &in) || in.AccountID == "" || len(in.AccountID) > 128 ||
		len(in.Generation) > 64 || !in.Confirm {
		h.writeError(w, r, storage.ErrInvalid)
		return
	}
	generation, err := time.Parse(time.RFC3339Nano, in.Generation)
	if err != nil {
		h.writeError(w, r, storage.ErrInvalid)
		return
	}
	record, ok := h.record(r)
	if !ok {
		h.writeError(w, r, storage.ErrNotFound)
		return
	}
	if h.store == nil || h.run == nil {
		h.writeError(w, r, storage.ErrUnavailable)
		return
	}
	err = h.run(r.Context(), func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		return h.store.Restore(ctx, record, in.AccountID, generation)
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	apierr.WriteJSON(w, map[string]bool{"restored": true})
}
