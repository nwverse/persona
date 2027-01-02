package assistant

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The pushed web read's validator (#13804) is worked out in todo/readmodel. This file reads the settings and direction
// labels it covers, serves it, and marks the list changed.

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

// todoRevisionPrefs are the effective settings that affect the list projection.
type todoRevisionPrefs = readmodel.Prefs

func todoRevisionPrefsOf(v Settings) todoRevisionPrefs {
	return todoRevisionPrefs{
		V2: true, FoldChildren: v.todosV2FoldChildrenOn(),
		PendingReview: v.todosV2PendingReviewSLAHours(), CanWait: v.todosV2CanWaitSLAHours(),
		Timezone: v.Zone.Name(), AutoSeen: v.todosV2AutoSeenMode(), QuietHours: v.todosV2QuietHours(),
		DigestMinutes: v.todosV2DigestWindowMinutes(), RestartResume: v.restartAutoResumeOn(),
		PrioritizeOwnerRequests: prioritizeOwnerRequestsOf(v), RuleSuggestions: quietOn(v.RuleSuggestionsEnabled), DirectionDecisionsWait: set(v.DirectionDecisionsWait),
	}
}

func todoReadMetadataOf(v Settings) assistantwire.TodoReadMetadata {
	return todoRevisionPrefsOf(v).Metadata()
}

// todoReads reads the to-dos from the assistant's view book and write revision.
func (s *Service) todoReads() *readmodel.Reader { return readmodel.New(&s.viewBook, &s.revision) }

func (s *Service) todoCountRevision(writes uint64, cfg Settings, counts assistantwire.TodoBoardCounts) string {
	return s.todoReads().CountRevision(writes, todoRevisionPrefsOf(cfg), counts)
}

// todoBoardCountsAt projects the complete board at now and returns its canonical totals, the same counts the
// GET /todos board stamps into count_revision. Write receipts fingerprint these full-board totals so a base
// revision names the snapshot the bounded write delta is applied to; the delta itself stays window-scoped.
func (s *Service) todoBoardCountsAt(ctx context.Context, now time.Time, cfg Settings) (assistantwire.TodoBoardCounts, error) {
	rows, err := s.collectTodoRows(ctx, false, nil, cfg.Zone.Location())
	if err != nil {
		return assistantwire.TodoBoardCounts{}, err
	}
	p := s.projectTodoRows(ctx, rows, now, nil, cfg, false)
	if p.err != nil {
		return assistantwire.TodoBoardCounts{}, p.err
	}
	if p.taskListErr != nil {
		return assistantwire.TodoBoardCounts{}, p.taskListErr
	}
	applyTodoProjection(rows, p)
	board := buildTodoBoardProjectionWithOptions(rows, nil, cfg.todosV2FoldChildrenOn(), p.counts())
	return board.Counts, nil
}

// todoRevisionCurrent is the validator of the list as it reads now: it never loads, formats or projects the to-do list.
func (s *Service) todoRevisionCurrent(ctx context.Context) string {
	cfg, _ := s.settingsLastGood(ctx)
	return s.todoReads().CurrentRevision(todoRevisionPrefsOf(cfg), s.todoDirectionLabels(ctx, cfg))
}

// tagTodoRevision attaches a token only when the writes and stable view classes agree with the full answer p.
func (s *Service) tagTodoRevision(w http.ResponseWriter, rev revision.Revision, p todoProjection, prefs todoRevisionPrefs, labels map[string]string) {
	if rev != s.revision.ListRevision() {
		return // a write came meanwhile: the classes need not be worked out
	}
	if tag, ok := s.todoReads().RevisionOf(rev, taskview.SnapshotClasses(p.facts, p.views, p.historical), prefs, labels); ok {
		w.Header().Set(assistantwire.TodoRevisionHeader, tag)
	}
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
