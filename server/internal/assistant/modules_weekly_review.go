package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The core as the weekly-review module reads and keeps through it (modapi.WeeklyReviewPort, #19125). The module's
// setting is stored with the assistant's settings (Settings.WeeklyReview, modules.go moduleStored); its own records
// are settings rows under weeklyReviewKeys. Core serves those records for the user's history.

// weeklyReviewSettingKey is the module's persona_settings key (modapi.WeeklyReviewPort.Setting).
const weeklyReviewSettingKey = "assistant.weekly_review"

// weeklyReviewKeys is the namespace of the module's records (WeeklyReviewPort.Load and Save).
const weeklyReviewKeys = "weekly_review."

// weeklyReviewKeyMax bounds a record's key, so a key is never a way to write rows of any length.
const weeklyReviewKeyMax = 64

type weeklyReviewPort struct{ s *Service }

var _ modapi.WeeklyReviewPort = weeklyReviewPort{}

func (s *Service) weeklyReviewHistoryRoutes() {
	p := weeklyReviewPort{s: s}
	s.handle(assistantwire.WeeklyReviewsRoute, p.listHistory)
	s.moduleRuntime.BindModuleRead(assistantwire.WeeklyReviewRoute, p.readHistory)
}

func (p weeklyReviewPort) listHistory(w http.ResponseWriter, r *http.Request) {
	reviews, err := modapi.ReadWeeklyReviewList(r.Context(), p.Load)
	if err != nil {
		p.s.logf("list weekly reviews: %v", err)
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	apierr.WriteJSON(w, reviews)
}

func (p weeklyReviewPort) readHistory(w http.ResponseWriter, r *http.Request) {
	id := assistantwire.WeeklyReviewID(r.PathValue("id"))
	if !modapi.ValidWeeklyReviewID(id) {
		apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
		return
	}
	review, found, err := modapi.ReadWeeklyReview(r.Context(), p.Load, id)
	if err != nil {
		p.s.logf("read weekly review %s: %v", id, err)
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	if !found {
		apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
		return
	}
	review.Meeting = nil // only the active module offers meeting actions; the stored appointment is untouched
	apierr.WriteJSON(w, review)
}

func (p weeklyReviewPort) Location(ctx context.Context) *time.Location { return p.s.location(ctx) }

func (p weeklyReviewPort) Lang(ctx context.Context) string { return string(p.s.lang(ctx)) }

func (p weeklyReviewPort) Setting(ctx context.Context) json.RawMessage {
	return moduleStored(p.s.settings(ctx), weeklyReviewSettingKey)
}

func (p weeklyReviewPort) PutSetting(ctx context.Context, raw json.RawMessage) error {
	if p.s.store() == nil {
		return errors.New("no database on this hub")
	}
	if _, err := p.s.updateSettings(ctx, func(v *Settings) error {
		return moduleStore(v, weeklyReviewSettingKey, raw)
	}); err != nil {
		return err
	}
	p.s.settingsChanged(ctx)
	return nil
}

func (p weeklyReviewPort) Load(ctx context.Context, key string) (json.RawMessage, error) {
	if err := weeklyReviewKeyCheck(key); err != nil {
		return nil, err
	}
	st := p.s.store()
	if st == nil {
		return nil, errors.New("no database on this hub")
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, weeklyReviewKeys+key, &raw)
	if err != nil || !found {
		return nil, err
	}
	return raw, nil
}

func (p weeklyReviewPort) Save(ctx context.Context, key string, raw json.RawMessage) error {
	if err := weeklyReviewKeyCheck(key); err != nil {
		return err
	}
	if !json.Valid(raw) {
		return errors.New("weekly review record " + key + " is not JSON")
	}
	st := p.s.store()
	if st == nil {
		return errors.New("no database on this hub")
	}
	return st.PutSetting(ctx, weeklyReviewKeys+key, raw)
}

// weeklyReviewKeyCheck refuses an empty, overlong or non-printable key.
func weeklyReviewKeyCheck(key string) error {
	if key == "" || len(key) > weeklyReviewKeyMax {
		return errors.New("weekly review record key must be 1 to 64 bytes")
	}
	for _, r := range key {
		if r <= ' ' || r > '~' {
			return errors.New("weekly review record key must be printable ASCII without spaces")
		}
	}
	return nil
}

func (p weeklyReviewPort) Todos(ctx context.Context) ([]modapi.WeeklyReviewTodo, error) {
	if err := p.s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	// Every to-do: those a conversation opened ("*") and those made by hand ("": no origin), the meeting's among them.
	todos := append(p.s.todosOf(ctx, "*"), p.s.todosOf(ctx, "")...)
	out := make([]modapi.WeeklyReviewTodo, 0, len(todos))
	for _, t := range todos {
		row := modapi.WeeklyReviewTodo{
			ID: wireids.TodoID(t.ID), Title: t.Title, Project: t.Project, State: modapi.WeeklyReviewTodoOpen,
			Created: t.CreatedAt, Updated: t.UpdatedAt,
		}
		if t.DueAt != nil {
			row.Due = *t.DueAt
		}
		if t.DoneAt != nil {
			row.Closed = *t.DoneAt
			row.State = modapi.WeeklyReviewTodoDone
			if t.Cancelled() {
				row.State = modapi.WeeklyReviewTodoCancelled
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// OwnerMessages reads the reply-wait events (availability/availability.go): one for each message the owner sent to an
// assistant conversation, at the moment its reply began or the wait ended. Those events are kept 30 days.
func (p weeklyReviewPort) OwnerMessages(ctx context.Context, from, to time.Time) ([]time.Time, error) {
	st := p.s.workDB()
	if st == nil {
		return nil, errors.New("no database on this hub")
	}
	events, err := st.WorkEvents(ctx, from)
	if err != nil {
		return nil, err
	}
	var out []time.Time
	for _, e := range events {
		if e.Kind == availability.ReplyWaitEvent && !e.At.Before(from) && e.At.Before(to) {
			out = append(out, e.At)
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out, nil
}
