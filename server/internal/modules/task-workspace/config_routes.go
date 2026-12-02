package taskworkspace

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/modapi"
)

type configRoute struct {
	method, path string
	handle       http.HandlerFunc
}

type directionsResponse struct {
	Manager    modapi.WorkspaceManagerID   `json:"manager"`
	Directions []modapi.WorkspaceDirection `json:"directions"`
}

type directionResponse struct {
	Manager   modapi.WorkspaceManagerID `json:"manager"`
	Direction modapi.WorkspaceDirection `json:"direction"`
}

type repositoryResponse struct {
	Manager    modapi.WorkspaceManagerID  `json:"manager"`
	Repository modapi.WorkspaceRepository `json:"repository"`
}

type receiptBody struct {
	Receipt string `json:"receipt"`
}

type directionNameResponse struct {
	Name string `json:"name"`
}

type directionEndResponse struct {
	Ended bool `json:"ended"`
}

type repositoryProvidersResponse struct {
	Manager   modapi.WorkspaceManagerID            `json:"manager"`
	Providers []modapi.WorkspaceRepositoryProvider `json:"providers"`
}

func configRoutes(p modapi.WorkspaceConfigPort) []configRoute {
	return []configRoute{
		{"GET", "/directions", serveConfig(p, func(r *http.Request) (directionsResponse, error) {
			list, err := p.Directions(r.Context())
			return directionsResponse{p.Manager(), list}, err
		})},
		{"GET", "/directions/{id}", serveConfig(p, func(r *http.Request) (directionResponse, error) {
			item, err := p.Direction(r.Context(), directionID(r))
			return directionResponse{p.Manager(), item}, err
		})},
		{"POST", "/directions", serveConfigBody(p, func(r *http.Request, in modapi.WorkspaceDirectionCreate) (directionResponse, error) {
			item, err := p.CreateDirection(r.Context(), in)
			return directionResponse{p.Manager(), item}, err
		})},
		{"PUT", "/directions/{id}/name", serveConfigBody(p, func(r *http.Request, in struct {
			Name *string `json:"name"`
		}) (directionNameResponse, error) {
			if in.Name == nil {
				return directionNameResponse{}, modapi.ErrWorkspaceConfigInvalid
			}
			name, err := p.RenameDirection(r.Context(), directionID(r), *in.Name)
			return directionNameResponse{Name: name}, err
		})},
		{"PUT", "/directions/{id}/notes", serveConfigBody(p, func(r *http.Request, in struct {
			Notes   *string                        `json:"notes"`
			NotesAt *modapi.WorkspaceNotesRevision `json:"notes_at"`
		}) (modapi.WorkspaceDirectionNotes, error) {
			if in.Notes == nil {
				return modapi.WorkspaceDirectionNotes{}, modapi.ErrWorkspaceConfigInvalid
			}
			return p.EditDirectionNotes(r.Context(), directionID(r), modapi.WorkspaceDirectionNotes{Notes: *in.Notes, NotesAt: in.NotesAt})
		})},
		{"POST", "/directions/{id}/end", serveConfig(p, func(r *http.Request) (directionEndResponse, error) {
			ended, err := p.EndDirection(r.Context(), directionID(r))
			return directionEndResponse{Ended: ended}, err
		})},
		{"GET", "/repositories", serveConfig(p, func(r *http.Request) (modapi.WorkspaceRepositoryCatalog, error) {
			return p.Repositories(r.Context())
		})},
		{"GET", "/repositories/{id}", serveConfig(p, func(r *http.Request) (repositoryResponse, error) {
			item, err := p.Repository(r.Context(), repositoryID(r))
			return repositoryResponse{p.Manager(), item}, err
		})},
		{"GET", "/repositories/providers", serveConfig(p, func(r *http.Request) (repositoryProvidersResponse, error) {
			return repositoryProvidersResponse{p.Manager(), p.RepositoryProviders(r.Context())}, nil
		})},
		{"POST", "/repositories/preview", serveConfigBody(p, func(r *http.Request, in modapi.WorkspaceRepositorySave) (repositoryResponse, error) {
			item, err := p.PreviewRepository(r.Context(), in)
			return repositoryResponse{p.Manager(), item}, err
		})},
		{"POST", "/repositories", saveRepository(p)},
		{"PUT", "/repositories/{id}", saveRepository(p)},
		{"DELETE", "/repositories/{id}", serveConfig(p, func(r *http.Request) (receiptBody, error) {
			receipt, err := p.RemoveRepository(r.Context(), repositoryID(r))
			return receiptBody{receipt}, err
		})},
		{"POST", "/repositories/{id}/restore", serveConfigBody(p, func(r *http.Request, in receiptBody) (repositoryResponse, error) {
			item, err := p.RestoreRepository(r.Context(), repositoryID(r), in.Receipt)
			return repositoryResponse{p.Manager(), item}, err
		})},
		{"GET", "/workspace-profiles", serveConfig(p, func(r *http.Request) (modapi.WorkspaceProfile, error) {
			return p.Profile(r.Context())
		})},
		{"PUT", "/workspace-profiles", serveConfigBody(p, func(r *http.Request, in modapi.WorkspaceProfileEdit) (modapi.WorkspaceProfile, error) {
			return p.EditProfile(r.Context(), in)
		})},
		{"GET", "/attention-prefs", serveConfig(p, func(r *http.Request) (modapi.WorkspaceAttentionPrefs, error) {
			return p.AttentionPrefs(r.Context())
		})},
		{"PUT", "/attention-prefs", serveConfigBody(p, func(r *http.Request, in attentionEdit) (modapi.WorkspaceAttentionPrefs, error) {
			if in.Minutes == nil {
				return modapi.WorkspaceAttentionPrefs{}, modapi.ErrWorkspaceConfigInvalid
			}
			return p.SaveAttentionPrefs(r.Context(), *in.Minutes)
		})},
	}
}

type attentionEdit struct {
	Minutes *int `json:"digest_window_minutes"`
}

func directionID(r *http.Request) modapi.WorkspaceDirectionID {
	return modapi.WorkspaceDirectionID(r.PathValue("id"))
}

func repositoryID(r *http.Request) modapi.WorkspaceRepositoryID {
	return modapi.WorkspaceRepositoryID(r.PathValue("id"))
}

func saveRepository(p modapi.WorkspaceConfigPort) http.HandlerFunc {
	return serveConfigBody(p, func(r *http.Request, in modapi.WorkspaceRepositorySave) (repositoryResponse, error) {
		item, err := p.SaveRepository(r.Context(), repositoryID(r), in)
		return repositoryResponse{p.Manager(), item}, err
	})
}

func serveConfig[T any](p modapi.WorkspaceConfigPort, run func(*http.Request) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := run(r)
		writeConfig(w, p, out, err)
	}
}

func serveConfigBody[I, O any](p modapi.WorkspaceConfigPort, run func(*http.Request, I) (O, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		var in *I
		err := dec.Decode(&in)
		if err == nil {
			_, err = dec.Token()
			if err == io.EOF && in != nil {
				out, runErr := run(r, *in)
				writeConfig(w, p, out, runErr)
				return
			}
		}
		status := http.StatusBadRequest
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, http.StatusText(status), status)
	}
}

func writeConfig[T any](w http.ResponseWriter, p modapi.WorkspaceConfigPort, out T, err error) {
	if err != nil {
		p.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(out)
}
