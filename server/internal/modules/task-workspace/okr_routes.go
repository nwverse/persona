package taskworkspace

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func okrRoutes(store *okrStore) []workspaceRoute {
	return []workspaceRoute{
		{
			// Cross-direction summary for the default all-directions overview. It lists only active directions with
			// OKR enabled and never reads per-direction notes, observations or task details.
			"GET", "/okr/overview",
			serveWorkspace(store, func(r *http.Request) (any, error) {
				return store.overview(r.Context())
			}),
		},
		{
			"GET", "/directions/{id}/okr",
			serveWorkspace(store, func(r *http.Request) (any, error) {
				directionID, err := okrPathDirection(r, "")
				if err != nil {
					return nil, err
				}
				direction, err := store.requireDirection(r.Context(), string(directionID))
				if err != nil {
					return nil, err
				}
				if _, err := store.ensureLegacyImport(r.Context(), direction); err != nil {
					return nil, err
				}
				var in okrGetInput
				query := r.URL.Query()
				in.KRID = query.Get("kr_id")
				in.MetricID = query.Get("metric_id")
				in.Cursor = query.Get("cursor")
				if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
					limit, err := strconv.Atoi(raw)
					if err != nil {
						return nil, okrInvalid("limit must be an integer")
					}
					in.Limit = limit
				}
				return store.getOKR(r.Context(), direction, in)
			}),
		},
		{
			// Deprecated compatibility route for old phone clients. It is projected from the new collections and
			// ignores all legacy query parameters (tenure_id/presentation/view/page/observation_id).
			"GET", "/okr/directions/{id}",
			serveWorkspace(store, func(r *http.Request) (okrwire.Board, error) {
				directionID, err := okrPathDirection(r, "")
				if err != nil {
					return okrwire.Board{}, err
				}
				direction, err := store.requireDirection(r.Context(), string(directionID))
				if err != nil {
					return okrwire.Board{}, err
				}
				return store.legacyProjection(r.Context(), direction)
			}),
		},
	}
}

func (s *okrStore) requireDirection(ctx context.Context, direction string) (okrDirection, error) {
	if s.directions == nil {
		return okrDirection{}, okrNotFoundf("direction %q does not exist", direction)
	}
	view, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(direction))
	if err != nil {
		if isDirectionNotFound(err) {
			return okrDirection{}, okrNotFoundf("direction %q does not exist", direction)
		}
		return okrDirection{}, okrUnavailablef("load direction: %v", err)
	}
	return okrDirectionOf(view)
}

func okrPathDirection(r *http.Request, body okrwire.DirectionID) (okrwire.DirectionID, error) {
	path := okrwire.DirectionID(r.PathValue("id"))
	if path == "" {
		return "", okrInvalidf("direction id is required")
	}
	if body != "" && body != path {
		return "", okrInvalidf("direction id in the body does not match the path")
	}
	return path, nil
}

// WriteError keeps the HTTP statuses predictable: missing directions are 404, disabled permissions are 403, invalid
// requests are 400, oversized payloads are 413, conflicts are 409 and a host without record storage is 503.
func (s *okrStore) WriteError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errOKRUnavailable), errors.Is(err, modapi.ErrRecordUnavailable), errors.Is(err, modapi.ErrRecordBusy):
		status = http.StatusServiceUnavailable
	case errors.Is(err, errOKRNotFound):
		status = http.StatusNotFound
	case errors.Is(err, errOKRForbidden):
		status = http.StatusForbidden
	case errors.Is(err, errOKRConflict), errors.Is(err, modapi.ErrRecordConflict):
		status = http.StatusConflict
	case errors.Is(err, errOKRInvalid), errors.Is(err, modapi.ErrRecordInvalid), errors.Is(err, modapi.ErrRecordCursor), errors.Is(err, modapi.ErrRecordQuota):
		status = http.StatusBadRequest
	}
	switch okrErrorCode(err) {
	case okrCodeUnauthorized:
		status = http.StatusForbidden
	case okrCodeNotFound:
		status = http.StatusNotFound
	case okrCodeRevisionConflict, okrCodeIDConflict:
		status = http.StatusConflict
	case okrCodeTooLarge:
		status = http.StatusRequestEntityTooLarge
	case okrCodeUnavailable:
		status = http.StatusServiceUnavailable
	case okrCodeInvalidArgument:
		status = http.StatusBadRequest
	}
	if status >= http.StatusInternalServerError {
		http.Error(w, http.StatusText(status), status)
		return
	}
	http.Error(w, err.Error(), status)
}
