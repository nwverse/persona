// Package recovery serves the owner-confirmed Mail display-name restoration.
//
//persona:layer application
package recovery

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Store reads matching snapshots and restores the current Mail account name.
type Store interface {
	DisplayNameRecoveryAccounts(context.Context, extension.Record) (db.MailNameRecoveryView, error)
	RestoreDisplayNameRecovery(context.Context, extension.Record, string, time.Time) error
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

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, db.ErrMailNameRecoveryMissing):
		apierr.WriteCode(w, http.StatusNotFound, "mail_name_recovery_missing",
			i18n.Err("extension-storage.restore_missing"))
	case errors.Is(err, db.ErrMailNameRecoveryAmbiguous):
		apierr.WriteCode(w, http.StatusConflict, "mail_name_recovery_ambiguous",
			i18n.Err("extension-storage.mail_name_ambiguous"))
	case errors.Is(err, db.ErrMailNameRecoveryChanged), errors.Is(err, extension.ErrIdentity):
		apierr.WriteCode(w, http.StatusConflict, "restore_changed",
			i18n.Err("extension-storage.restore_changed"))
	default:
		code, key, status := storage.Classify(err)
		apierr.WriteCode(w, status, code, i18n.Err("extension-storage."+key))
	}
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
		writeError(w, r, storage.ErrNotFound)
		return
	}
	if h.store == nil {
		writeError(w, r, storage.ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	view, err := h.store.DisplayNameRecoveryAccounts(ctx, record)
	if err != nil {
		writeError(w, r, err)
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
		writeError(w, r, storage.ErrInvalid)
		return
	}
	generation, err := time.Parse(time.RFC3339Nano, in.Generation)
	if err != nil {
		writeError(w, r, storage.ErrInvalid)
		return
	}
	record, ok := h.record(r)
	if !ok {
		writeError(w, r, storage.ErrNotFound)
		return
	}
	if h.store == nil || h.run == nil {
		writeError(w, r, storage.ErrUnavailable)
		return
	}
	err = h.run(r.Context(), func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		return h.store.RestoreDisplayNameRecovery(ctx, record, in.AccountID, generation)
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	apierr.WriteJSON(w, map[string]bool{"restored": true})
}
