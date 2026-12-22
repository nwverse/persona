package assistant

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/kb"
)

func (s *Service) taskLessonRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	memorydream.ServeProjectLessons(s.handle, engine, s.taskLessons, func(id string) string {
		t, _ := s.todoNow(id)
		return t.Title
	})
}
