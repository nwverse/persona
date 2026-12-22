package knowledge

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	errLessonGone    = errors.New("no such lesson")
	errLessonChanged = errors.New("the lesson changed since it was read: look at it again")
	errLessonEmpty   = errors.New("a lesson needs text: delete it instead")
)

// RegisterProjectLessonRoutes preserves the owner-facing project lesson API.
// The view callback obtains the legacy response's setting and task titles.
func RegisterProjectLessonRoutes(handle func(string, http.HandlerFunc), engine func(http.ResponseWriter, *http.Request) *kb.Engine, view func(*http.Request, *kb.Engine, string) map[string]any) {
	project := func(w http.ResponseWriter, r *http.Request) (*kb.Engine, string, bool) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("a project's lessons are for the owner's apps"))
			return nil, "", false
		}
		e := engine(w, r)
		if e == nil {
			return nil, "", false
		}
		p := e.FindProject(r.PathValue("id"))
		if p == nil {
			apierr.Write(w, http.StatusNotFound, kb.ErrNotFound)
			return nil, "", false
		}
		return e, p.Slug, true
	}
	change := func(w http.ResponseWriter, r *http.Request, plan func(kb.ProjectMemoryRecord, string) (kb.ProjectMemoryRecord, bool)) {
		e, slug, ok := project(w, r)
		if !ok {
			return
		}
		err := changeProjectLesson(e, slug, r.PathValue("lesson"), plan)
		switch {
		case errors.Is(err, errLessonGone):
			apierr.Write(w, http.StatusNotFound, err)
		case errors.Is(err, errLessonChanged), errors.Is(err, kb.ErrLessonChanged):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			out := view(r, e, slug)
			out["error"], out["code"] = errLessonChanged.Error(), "lesson_changed"
			_ = json.NewEncoder(w).Encode(out)
		case errors.Is(err, kb.ErrReferenceOnly):
			apierr.Write(w, http.StatusConflict, err)
		case err != nil:
			apierr.Write(w, http.StatusInternalServerError, err)
		default:
			apierr.WriteJSON(w, view(r, e, slug))
		}
	}
	handle("GET /api/v1/kb/projects/{id}/lessons", func(w http.ResponseWriter, r *http.Request) {
		if e, slug, ok := project(w, r); ok {
			apierr.WriteJSON(w, view(r, e, slug))
		}
	})
	handle("PUT /api/v1/kb/projects/{id}/lessons/{lesson}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		text := textfmt.Clip(textfmt.OneLine(in.Text), kb.LessonTextMax)
		if strings.TrimSpace(text) == "" {
			apierr.Write(w, http.StatusBadRequest, errLessonEmpty)
			return
		}
		change(w, r, editProjectLesson(text))
	})
	handle("DELETE /api/v1/kb/projects/{id}/lessons/{lesson}", func(w http.ResponseWriter, r *http.Request) {
		change(w, r, retireProjectLesson)
	})
}

// ChangeProjectLesson uses the same conditional append as the legacy routes.
func ChangeProjectLesson(e *kb.Engine, project, id, text string, forget bool) error {
	plan := editProjectLesson(textfmt.Clip(textfmt.OneLine(text), kb.LessonTextMax))
	if forget {
		plan = retireProjectLesson
	}
	err := changeProjectLesson(e, project, id, plan)
	switch {
	case errors.Is(err, errLessonChanged):
		return kb.ErrLessonChanged
	case errors.Is(err, errLessonGone):
		return kb.ErrNotFound
	default:
		return err
	}
}

func changeProjectLesson(e *kb.Engine, slug, id string, plan func(kb.ProjectMemoryRecord, string) (kb.ProjectMemoryRecord, bool)) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := e.UpdateProjectLessons(slug, func(cur kb.ProjectLessons) ([]kb.ProjectMemoryRecord, error) {
		old, live := cur.Find(id)
		switch {
		case live:
		case cur.IDs[id]:
			return nil, errLessonChanged
		default:
			return nil, errLessonGone
		}
		if rec, write := plan(old, now); write {
			return []kb.ProjectMemoryRecord{rec}, nil
		}
		return nil, nil
	})
	return err
}

func editProjectLesson(text string) func(kb.ProjectMemoryRecord, string) (kb.ProjectMemoryRecord, bool) {
	return func(old kb.ProjectMemoryRecord, now string) (kb.ProjectMemoryRecord, bool) {
		if old.Conclusion == text {
			return old, false
		}
		rec := old
		rec.ID, rec.SupersedesID, rec.Conclusion = "lesson-edit-"+randomHex(8), old.ID, text
		rec.Verification, rec.Origin, rec.RecordedAt, rec.LastSeenAt = kb.ProjectMemoryOwner, kb.OriginHuman, now, now
		return rec, true
	}
}

func retireProjectLesson(old kb.ProjectMemoryRecord, now string) (kb.ProjectMemoryRecord, bool) {
	return kb.ProjectMemoryRecord{ID: "lesson-retired-" + randomHex(8), Type: kb.ProjectMemoryLessonRetired,
		SupersedesID: old.ID, Kind: old.Kind, Conclusion: old.Conclusion, TodoID: old.TodoID,
		Verification: kb.ProjectMemoryOwner, Origin: kb.OriginHuman, RecordedAt: now}, true
}
