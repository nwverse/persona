package assistant

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The validator of the pushed web read (#13804) is worked out by todo/readmodel; this file reads the settings it hashes,
// bumps the write revision and answers the route.

// todoRevisionChanged invalidates a list and schedules its refresh, including changes outside the to-do rows.
func (s *Service) todoRevisionChanged() {
	s.revision.Changed()
	s.revision.LogWriters(time.Now(), s.logf)
	s.todoListResponses.sessions.Invalidate("")
	s.todosPushSoon()
}

func (s *Service) todoCategoriesChanged() {
	s.revision.CategoriesChanged()
	s.todosPushSoon()
}

// todoRevisionPrefsOf are the effective settings that affect the list projection.
func todoRevisionPrefsOf(v Settings) readmodel.Prefs {
	return readmodel.Prefs{
		V2: true, FoldChildren: v.todosV2FoldChildrenOn(),
		PendingReview: v.todosV2PendingReviewSLAHours(), CanWait: v.todosV2CanWaitSLAHours(),
		Timezone: v.Zone.Name(), AutoSeen: v.todosV2AutoSeenMode(), QuietHours: v.todosV2QuietHours(),
		DigestMinutes: v.todosV2DigestWindowMinutes(), RestartResume: v.restartAutoResumeOn(),
		PrioritizeOwnerRequests: prioritizeOwnerRequestsOf(v), RuleSuggestions: quietOn(v.RuleSuggestionsEnabled), DirectionDecisionsWait: set(v.DirectionDecisionsWait),
	}
}

// todoRevisionCurrent is the validator of the list as it reads now: it never loads, formats or projects the to-do list.
func (s *Service) todoRevisionCurrent(ctx context.Context) string {
	cfg, _ := s.settingsLastGood(ctx)
	return s.todoReads().CurrentRevision(todoRevisionPrefsOf(cfg), s.todoDirectionLabels(ctx, cfg))
}

func (s *Service) todoRevisionRead(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		// extensionRows has its own scoped projection, which this internal validator does not describe.
		apierr.WriteCode(w, http.StatusConflict, "todo_revision_unavailable", errors.New("revision unavailable for extension rows"))
		return
	}
	tag := s.todoRevisionCurrent(r.Context())
	writes := s.revision.Writes()
	w.Header().Set("ETag", tag)
	w.Header().Set(assistantwire.TodoRevisionHeader, tag)
	w.Header().Set(assistantwire.TodoWriteSeqHeader, strconv.FormatUint(writes, 10))
	if readmodel.RevisionMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	apierr.WriteJSON(w, struct {
		Revision     string `json:"revision"`
		TodoWriteSeq uint64 `json:"todo_write_seq,omitempty"`
	}{Revision: tag, TodoWriteSeq: writes})
}
