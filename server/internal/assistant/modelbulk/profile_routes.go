package modelbulk

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ProfileRoutesHost is the minimal surface modelbulk uses to serve the existing /api/v1/model-profiles routes through
// the assistant kernel while keeping profile business logic in the assistant service.
type ProfileRoutesHost interface {
	ProfileStatus(err error) int
	ProfilesView(ctx context.Context) (any, error)
	ProfileCandidates(ctx context.Context, id string) (any, error)
	PutProfile(w http.ResponseWriter, r *http.Request) error
	DeleteProfile(ctx context.Context, revision *int64, id, actorKind, actorName string) error
	ClearProfiles(ctx context.Context, revision *int64, actorKind, actorName string) error
	DeactivateProfile(ctx context.Context, actorKind, actorName string) error
	ApplyProfile(ctx context.Context, id, actorKind, actorName string) error
	RollbackProfile(ctx context.Context, targetID, actorKind, actorName string) error
}

// ProfileErrorStatus maps model-profile domain errors to HTTP status codes.
func ProfileErrorStatus(err, atomicErr, notFoundErr, conflictErr, noRollbackErr error, badInput bool) int {
	var m *i18n.Message
	switch {
	case errors.Is(err, atomicErr):
		return http.StatusInternalServerError
	case errors.Is(err, notFoundErr):
		return http.StatusNotFound
	case errors.Is(err, conflictErr), errors.Is(err, noRollbackErr):
		return http.StatusConflict
	case badInput:
		return http.StatusBadRequest
	case errors.As(err, &m) && (strings.HasPrefix(m.Key, "assistant-model_profiles.") ||
		m.Key == "assistant-models.err_permission_mode_launcher_only" ||
		m.Key == "assistant-models.err_permission_mode_unsupported"):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

type rollbackBody struct {
	ID assistantwire.ModelRollbackID `json:"id"`
}

func (c *Component) registerProfileRoutes(p ProfileRoutesHost) {
	if p == nil {
		return
	}
	view := func(w http.ResponseWriter, r *http.Request) {
		v, err := p.ProfilesView(r.Context())
		if err != nil {
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		apierr.WriteJSON(w, v)
	}
	full := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !c.full(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_profiles.err_role"))
				return
			}
			fn(w, r)
		}
	}
	c.route("GET /api/v1/model-profiles", view)
	c.route("GET /api/v1/model-profiles/{id}/candidates", func(w http.ResponseWriter, r *http.Request) {
		v, err := p.ProfileCandidates(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		apierr.WriteJSON(w, v)
	})
	c.route("PUT /api/v1/model-profiles/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		if err := p.PutProfile(w, r); err != nil {
			if errors.Is(err, errAlreadyWritten) {
				return
			}
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		view(w, r)
	}))
	c.route("DELETE /api/v1/model-profiles/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		rev, err := DeleteRevision(r)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		k, n := RequestActor(r)
		if err := p.DeleteProfile(r.Context(), rev, r.PathValue("id"), k, n); err != nil {
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		view(w, r)
	}))
	c.route("DELETE /api/v1/model-profiles", full(func(w http.ResponseWriter, r *http.Request) {
		rev, err := DeleteRevision(r)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		k, n := RequestActor(r)
		if err := p.ClearProfiles(r.Context(), rev, k, n); err != nil {
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		view(w, r)
	}))
	c.route("POST /api/v1/model-profiles/deactivate", full(func(w http.ResponseWriter, r *http.Request) {
		k, n := RequestActor(r)
		if err := p.DeactivateProfile(r.Context(), k, n); err != nil {
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		view(w, r)
	}))
	c.route("POST /api/v1/model-profiles/{id}/apply", full(func(w http.ResponseWriter, r *http.Request) {
		k, n := RequestActor(r)
		if err := p.ApplyProfile(r.Context(), r.PathValue("id"), k, n); err != nil {
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		view(w, r)
	}))
	c.route("POST /api/v1/model-profiles/rollback", full(func(w http.ResponseWriter, r *http.Request) {
		var in rollbackBody
		if err := DecodeSingleJSONObject(w, r, &in, 4096, true, nil); err != nil {
			c.bodyError(w, err, err)
			return
		}
		k, n := RequestActor(r)
		if err := p.RollbackProfile(r.Context(), strings.TrimSpace(string(in.ID)), k, n); err != nil {
			apierr.Write(w, p.ProfileStatus(err), err)
			return
		}
		view(w, r)
	}))
}

// ErrResponseWritten signals PutProfile already wrote an HTTP error response (e.g. body decode error).
var ErrResponseWritten = errors.New("response already written")

var errAlreadyWritten = ErrResponseWritten
