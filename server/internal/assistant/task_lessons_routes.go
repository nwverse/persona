package assistant

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/kb"
)

// The lessons of a project's page (#12295, docs/protocol/protocol.md "Project lessons"): the owner sees, corrects and
// deletes what accepted tasks taught (task_lessons.go). For the owner's apps only: the routes are not in
// extwire.RouteScopes (an extension's token is turned away at the hub) and a role without full access is refused here.
//
//	GET    /api/v1/kb/projects/{id}/lessons            {"enabled", "lessons": [...]}, the most repeated first, stale last
//	PUT    /api/v1/kb/projects/{id}/lessons/{lesson}   {"text"}: the owner's correction, a record that supersedes it
//	DELETE /api/v1/kb/projects/{id}/lessons/{lesson}   a tombstone: gone, and not learned again
//
// A lesson that was taught again or changed since the page read it answers 409 lesson_changed; one that is not there
// 404. Both answer with the lessons as they are now.

// lessonView is one lesson as the apps show it.
type lessonView struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind"`
	Text        string         `json:"text"`
	Seen        int            `json:"seen"`
	FirstSeenAt string         `json:"first_seen_at,omitempty"`
	LastSeenAt  string         `json:"last_seen_at,omitempty"`
	Stale       bool           `json:"stale"`  // not taught again for lessonFresh: no longer handed out
	Edited      bool           `json:"edited"` // the owner corrected its text
	Sources     []lessonSource `json:"sources"`
}

// lessonSource is a to-do that taught a lesson, the newest first, with its title while the assistant still has it.
type lessonSource struct {
	TodoID string `json:"todo_id"`
	Title  string `json:"title,omitempty"`
}

// lessonsView is a project's lessons for its page: whether new ones are learned (the switch), and each live lesson,
// the fresh ones in lessonsInOrder, then the stale ones in the same order.
func (s *Service) lessonsView(r *http.Request, e *kb.Engine, slug string) map[string]any {
	now := time.Now()
	ordered := kb.LessonsInOrder(e.ProjectLessons(slug).Live)
	var fresh, stale []lessonView
	for _, l := range ordered {
		v := lessonView{ID: l.ID, Kind: l.Kind, Text: l.Conclusion, Seen: max(l.Seen, 1), FirstSeenAt: l.FirstSeenAt,
			LastSeenAt: l.LastSeenAt, Stale: kb.LessonStale(l, now), Edited: l.Verification == kb.ProjectMemoryOwner,
			Sources: []lessonSource{}}
		for i := len(l.Sources) - 1; i >= 0; i-- {
			src := lessonSource{TodoID: l.Sources[i]}
			if t, ok := s.todoNow(src.TodoID); ok {
				src.Title = oneLine(t.Title)
			}
			v.Sources = append(v.Sources, src)
		}
		if v.Stale {
			stale = append(stale, v)
		} else {
			fresh = append(fresh, v)
		}
	}
	list := append(fresh, stale...)
	if list == nil {
		list = []lessonView{}
	}
	return map[string]any{"enabled": s.taskLessons(r.Context()), "lessons": list}
}

func (s *Service) taskLessonRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	knowledge.RegisterProjectLessonRoutes(s.handle, engine, s.lessonsView)
}
