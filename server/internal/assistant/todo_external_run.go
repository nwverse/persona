package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

var (
	errTodoExternalRunLinked   = db.ErrTodoExternalRunLinked
	errTodoExternalRunStale    = db.ErrTodoExternalRunStale
	errTodoExternalRunConflict = db.ErrTodoExternalRunConflict
	errTodoExternalRunTerminal = db.ErrTodoExternalRunTerminal
)

const (
	externalRunUpsert = "upsert"
	externalRunLink   = "link"
	externalRunUpdate = "update"
)

type externalRunInputError struct{ err error }

func (e externalRunInputError) Error() string { return e.err.Error() }
func (e externalRunInputError) Unwrap() error { return e.err }

func cloneExternalRun(run *assistantwire.TodoExternalRun) *assistantwire.TodoExternalRun {
	return freshness.CloneExternalRun(run)
}

func externalRunActive(run *assistantwire.TodoExternalRun) bool {
	return run != nil && (run.Status == assistantwire.TodoExternalRunStatusRunning || run.Status == assistantwire.TodoExternalRunStatusWaiting)
}

func externalRunTerminal(run *assistantwire.TodoExternalRun) bool {
	return run != nil && (run.Status == assistantwire.TodoExternalRunStatusDone || run.Status == assistantwire.TodoExternalRunStatusFailed ||
		run.Status == assistantwire.TodoExternalRunStatusCancelled)
}

func sameExternalRun(a, b *assistantwire.TodoExternalRun) bool {
	return a != nil && b != nil && a.Source == b.Source && a.RunID == b.RunID
}

// externalRunSupervisionEnabled serves the club and fleet callers during graduation.
func (*Service) externalRunSupervisionEnabled(context.Context) bool { return true }

func (s *Service) putTodoExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, mode string) (todobook.Todo, bool, error) {
	normalized, err := externalbindingadapt.ExternalRun(run)
	if err != nil {
		return todobook.Todo{}, false, externalRunInputError{err: err}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, false, err
	}

	var followUpSignal supervisequeue.Signal
	var progressEv taskapp.TerminalEvent
	var before *assistantwire.TodoExternalRun
	var now time.Time
	var storeAvailable bool
	var refused func()
	result, err := s.book().BindRun(id, normalized, mode, func(change todobook.ExternalRunChange) (todobook.ExternalRunCommitResult, error) {
		before = change.Before()
		now = time.Now().UTC()
		if normalized.Status == assistantwire.TodoExternalRunStatusDone {
			reviewed, event, reviewErr := s.finishExternalRunForReview(ctx, id, change.Before(), normalized, now)
			if reviewErr != nil {
				refused = s.externalRunWriteFailed(ctx, id, reviewErr)
				return todobook.NewExternalRunCommitResult(), reviewErr
			}
			if reviewed {
				out, _ := s.book().Now(id)
				progressEv = event
				return todobook.NewExternalRunCommitResult(todobook.WithExternalRunCommitResultTodo(out), todobook.WithExternalRunCommitResultReviewed(true)), nil
			}
		}

		var out todobook.Todo
		var doneKeys [][2]string
		st := s.todoDB()
		storeAvailable = st != nil
		if st != nil {
			var row *db.TodoRow
			if externalRunTerminal(&normalized) {
				var wake *db.TodoExternalRunFollowUp
				followUpSignal, wake, err = s.prepareExternalRunFollowUp(ctx, change.FollowUp(), normalized, now)
				if err != nil {
					refused = s.externalRunWriteFailed(ctx, id, err)
					return todobook.NewExternalRunCommitResult(), err
				}
				row, err = st.CompareAndSetTodoExternalRun(ctx, id, db.TodoExternalRunReview{Prior: change.Before(), Next: normalized}, now, wake)
			} else {
				row, err = st.SetTodoExternalRun(ctx, id, normalized, now)
			}
			if err != nil {
				refused = s.externalRunWriteFailed(ctx, id, err)
				return todobook.NewExternalRunCommitResult(), err
			}
			out, doneKeys, _ = s.setTodoRow(id, *row, nil)
		} else {
			var ok bool
			out, ok = s.book().ApplyExternalRunMemory(id, normalized, now)
			if !ok {
				return todobook.NewExternalRunCommitResult(), db.ErrTodoNotFound
			}
			out = formatOwnedTodo(out)
		}
		return todobook.NewExternalRunCommitResult(todobook.WithExternalRunCommitResultTodo(out), todobook.WithExternalRunCommitResultDoneKeys(doneKeys), todobook.WithExternalRunCommitResultStore(storeAvailable)), nil
	})
	if refused != nil {
		refused()
	}
	if result.Snapshot {
		return formatTodo(result.Todo), false, err
	}
	if err != nil {
		return todobook.Todo{}, false, err
	}

	if result.Reviewed {
		s.notifyInboxTaskProgress(progressEv)
		s.refreshTodoFreshness(ctx, id)
		s.externalRunTerminalNotice(result.Todo, before, normalized)
		return formatTodo(result.Todo), true, nil
	}

	s.todoRowSet(ctx, result.DoneKeys)
	s.refreshTodoFreshness(ctx, id)
	if externalRunActive(&normalized) {
		s.syncRolePipelineTaskReview(ctx, result.Todo, rolepipeline.TaskReviewTakenOver, "", now)
	}
	if followUpSignal.Key != "" && s.externalRunFollowUpCurrent(followUpSignal) && !s.externalRunFollowUpPaused(ctx, followUpSignal) {
		s.signal(followUpSignal)
	}
	if !storeAvailable || normalized.Status == assistantwire.TodoExternalRunStatusDone {
		s.externalRunTerminalNotice(result.Todo, before, normalized)
	}
	s.externalRunWaitingNotice(result.Todo.ID, before, normalized)
	return result.Todo, true, nil
}

// externalRunWaitingNotice wakes the supervisor once when a run starts waiting on a confirmation: the run moved into
// waiting with this update, the to-do still carries exactly it, and the stretch's key (its timestamp) was not told.
func (s *Service) externalRunWaitingNotice(id string, before *assistantwire.TodoExternalRun, after assistantwire.TodoExternalRun) {
	if after.Status != assistantwire.TodoExternalRunStatusWaiting || before != nil && sameExternalRun(before, &after) &&
		before.Status == assistantwire.TodoExternalRunStatusWaiting {
		return
	}
	current, ok := s.book().Now(id)
	if !ok || current.ExternalRun == nil || *current.ExternalRun != after {
		return
	}
	if g, ok := externalRunWaitingSignal(current, after); ok {
		s.signal(g)
	}
}

// externalRunWaitingSignal is the wake for a run that waits on a confirmation; false when nobody supervises the to-do
// or its review is already decided or pending.
func externalRunWaitingSignal(t todobook.Todo, run assistantwire.TodoExternalRun) (supervisequeue.Signal, bool) {
	if run.Status != assistantwire.TodoExternalRunStatusWaiting || t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return supervisequeue.Signal{}, false
	}
	switch t.Supervision.StateOf(t) {
	case todobook.ReviewAccepted, todobook.ReviewCancelled, todobook.ReviewNeedsUser, todobook.ReviewUserCheck, todobook.ReviewPending:
		return supervisequeue.Signal{}, false
	}
	return supervisequeue.Signal{
		Todo: t.ID, Kind: supervisequeue.SigIdle,
		Key:    fmt.Sprintf("external-run:%s/%s@%s:%s", run.Source, run.RunID, run.Status, run.UpdatedAt.UTC().Format(time.RFC3339Nano)),
		Detail: freshness.ExternalRunNotice(run),
	}, true
}

// prepareExternalRunFollowUp builds the delivery edit before the external binding is committed.
func (s *Service) prepareExternalRunFollowUp(ctx context.Context, t todobook.Todo, run assistantwire.TodoExternalRun, at time.Time) (supervisequeue.Signal, *db.TodoExternalRunFollowUp, error) {
	g, ok := externalRunFailureSignal(t, run)
	if !ok || !s.supervisionAllowed(ctx, g) || s.reporterStopped(ctx, t.Origin) {
		return supervisequeue.Signal{}, nil, nil
	}
	key := todoruntime.NewKey(t.ID, g.Key, todoruntime.ExternalRunFollowUp())
	g.At = at
	g.Deliveries = []todoruntime.Key{key}
	setting, edit, err := todoruntime.PrepareEnqueue(key, g)
	if err != nil {
		return supervisequeue.Signal{}, nil, err
	}
	return g, &db.TodoExternalRunFollowUp{SettingKey: setting, Edit: edit}, nil
}

// externalRunWriteFailed refreshes a rejected snapshot while the book still holds its writer. The returned work is for
// after that: nil when memory already had the row.
func (s *Service) externalRunWriteFailed(ctx context.Context, id string, err error) func() {
	if !errors.Is(err, db.ErrTodoExternalRunChanged) && !errors.Is(err, db.ErrTodoSupervisionChanged) {
		return nil
	}
	st := s.todoDB()
	if st == nil {
		return nil
	}
	row, readErr := st.GetTodo(ctx, id)
	if readErr != nil {
		return nil
	}
	_, doneKeys, updated := s.setTodoRow(id, *row, nil)
	if !updated {
		return nil
	}
	return func() { s.todoRowSet(ctx, doneKeys) }
}

// finishExternalRunForReview commits the changed run and review together. The caller holds the book's writer.
func (s *Service) finishExternalRunForReview(ctx context.Context, id string, before *assistantwire.TodoExternalRun, next assistantwire.TodoExternalRun, now time.Time) (bool, taskapp.TerminalEvent, error) {
	out, changed, ev, err := s.book().FinishExternalRunForReview(ctx, id, before, next, now, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, id, out)
	}
	return changed, ev, err
}

func (s *Service) clearTodoExternalRun(ctx context.Context, id string) (todobook.Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, false, err
	}
	st := s.todoDB()
	var persist func() (todobook.Todo, [][2]string, error)
	if st != nil {
		persist = func() (todobook.Todo, [][2]string, error) {
			row, err := st.ClearTodoExternalRun(ctx, id, time.Now().UTC())
			if err != nil {
				return todobook.Todo{}, nil, err
			}
			out, doneKeys, _ := s.setTodoRow(id, *row, nil)
			return out, doneKeys, nil
		}
	}
	out, changed, doneKeys, err := s.book().ClearRun(id, persist)
	if err != nil {
		return todobook.Todo{}, false, err
	}
	if !changed {
		return formatOwnedTodo(out), false, nil
	}
	s.todoRowSet(ctx, doneKeys)
	if st == nil {
		out = formatOwnedTodo(out)
	}
	return out, true, nil
}

// externalRunTerminalNotice wakes the supervisor after the run and any new review have been committed.
func (s *Service) externalRunTerminalNotice(t todobook.Todo, before *assistantwire.TodoExternalRun, after assistantwire.TodoExternalRun) {
	if !externalRunTerminal(&after) || before != nil && before.Status == after.Status || t.DoneAt != nil || t.Supervision == nil ||
		t.Supervision.Supervisor == "" {
		return
	}
	current, ok := s.book().Now(t.ID)
	if !ok || current.DoneAt != nil || current.Supervision == nil || current.Supervision.Supervisor == "" ||
		current.ExternalRun == nil || *current.ExternalRun != after {
		return
	}
	if after.Status == assistantwire.TodoExternalRunStatusDone {
		if current.Supervision.State == todobook.ReviewPending {
			s.signal(supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(current.Supervision), Detail: freshness.ExternalRunNotice(after)})
		}
		return
	}
	if g, ok := externalRunFailureSignal(current, after); ok {
		s.signal(g)
	}
}

func externalRunFailureSignal(t todobook.Todo, run assistantwire.TodoExternalRun) (supervisequeue.Signal, bool) {
	if !externalRunTerminal(&run) || run.Status == assistantwire.TodoExternalRunStatusDone ||
		t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return supervisequeue.Signal{}, false
	}
	switch t.Supervision.StateOf(t) {
	case todobook.ReviewAccepted, todobook.ReviewCancelled, todobook.ReviewNeedsUser, todobook.ReviewUserCheck, todobook.ReviewPending:
		return supervisequeue.Signal{}, false
	}
	return supervisequeue.Signal{
		Todo: t.ID, Kind: supervisequeue.SigIdle,
		Key:    fmt.Sprintf("external-run:%s/%s@%s:%s", run.Source, run.RunID, run.Status, run.UpdatedAt.UTC().Format(time.RFC3339Nano)),
		Detail: freshness.ExternalRunNotice(run),
	}, true
}

func (s *Service) externalRunFollowUpCurrent(g supervisequeue.Signal) bool {
	t, ok := s.book().Now(g.Todo)
	if !ok || t.ExternalRun == nil {
		return false
	}
	run, ok := externalRunFailureSignal(t, *t.ExternalRun)
	return ok && g.Key == run.Key && g.Detail == run.Detail
}

func (s *Service) externalRunFollowUpPaused(ctx context.Context, g supervisequeue.Signal) bool {
	if !slices.ContainsFunc(g.Deliveries, func(key todoruntime.Key) bool {
		return key.Purpose() == todoruntime.ExternalRunFollowUp()
	}) {
		return false
	}
	t, ok := s.book().Now(g.Todo)
	return ok && s.reporterStopped(ctx, t.Origin)
}

func externalRunRouteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, db.ErrTodoCompleted):
		apierr.WriteCode(w, http.StatusConflict, "todo_closed", err)
	case errors.Is(err, db.ErrTodoExternalRunLinked):
		apierr.WriteCode(w, http.StatusConflict, "external_run_linked", err)
	case errors.Is(err, errTodoExternalRunLinked):
		apierr.WriteCode(w, http.StatusConflict, "external_run_linked", err)
	case errors.Is(err, todobook.ErrExternalRunNotLinked):
		apierr.WriteCode(w, http.StatusConflict, "external_run_not_linked", err)
	case errors.Is(err, errTodoExternalRunStale):
		apierr.WriteCode(w, http.StatusConflict, "external_run_stale", err)
	case errors.Is(err, errTodoExternalRunConflict):
		apierr.WriteCode(w, http.StatusConflict, "external_run_conflict", err)
	case errors.Is(err, db.ErrTodoExternalRunChanged):
		apierr.WriteCode(w, http.StatusConflict, "external_run_conflict", err)
	case errors.Is(err, db.ErrTodoSupervisionChanged):
		apierr.WriteCode(w, http.StatusConflict, "external_run_conflict", err)
	case errors.Is(err, errTodoExternalRunTerminal):
		apierr.WriteCode(w, http.StatusConflict, "external_run_terminal", err)
	case errors.As(err, new(externalRunInputError)):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

func (s *Service) todoExternalRunRoute() {
	s.handleTodoAndTask("PUT /api/v1/todos/{id}/external-run", assistantwire.RouteTaskPutExternalRun, func(w http.ResponseWriter, r *http.Request) {
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		in, err := freshness.ReadExternalRunWrite(dec, taskItemRequest(r))
		if err != nil {
			writeBodyErr(w, err, err)
			return
		}
		todo, changed, err := s.putTodoExternalRun(r.Context(), strings.TrimSpace(r.PathValue("id")), in, externalRunUpsert)
		if err != nil {
			externalRunRouteError(w, err)
			return
		}
		s.writeExternalRunReply(w, r, todo, changed)
	})

	s.handleTodoAndTask("DELETE /api/v1/todos/{id}/external-run", assistantwire.RouteTaskClearExternalRun, func(w http.ResponseWriter, r *http.Request) {
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		todo, changed, err := s.clearTodoExternalRun(r.Context(), strings.TrimSpace(r.PathValue("id")))
		if err != nil {
			externalRunRouteError(w, err)
			return
		}
		s.writeExternalRunReply(w, r, todo, changed)
	})
}

func (s *Service) writeExternalRunReply(w http.ResponseWriter, r *http.Request, todo todobook.Todo, changed bool) {
	if taskItemRequest(r) {
		apierr.WriteJSON(w, assistantwire.TaskExternalRunReply{Task: s.taskWritten(todo), Changed: changed})
		return
	}
	apierr.WriteJSON(w, map[string]any{"todo": todo.Told(r.Context(), s.taskRunLinks), "changed": changed})
}

func (s *Service) toolTodoExternalRun(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		ID        string `json:"id"`
		Action    string `json:"action"`
		Source    string `json:"source"`
		RunID     string `json:"run_id"`
		Status    string `json:"status"`
		Summary   string `json:"summary"`
		URL       string `json:"url"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	id := strings.TrimSpace(a.ID)
	if id == "" {
		return "", errors.New("id is required")
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "unlink":
		todo, changed, err := s.clearTodoExternalRun(ctx, id)
		if err != nil {
			return "", err
		}
		if !changed {
			return "No external run was linked: " + todoLine(todo, time.Now(), s.location(ctx)), nil
		}
		return "Unlinked the external run; the to-do remains: " + todoLine(todo, time.Now(), s.location(ctx)), nil
	case "link", "update":
	default:
		return "", errors.New("action must be link, update or unlink")
	}
	updated, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(a.UpdatedAt))
	if err != nil {
		return "", fmt.Errorf("updated_at must be RFC 3339: %w", err)
	}
	in := assistantwire.TodoExternalRun{
		Source: a.Source, RunID: assistantwire.TodoExternalRunID(a.RunID), Status: assistantwire.TodoExternalRunStatus(a.Status),
		Summary: a.Summary, URL: a.URL, UpdatedAt: updated,
	}
	in, err = externalbindingadapt.ExternalRun(in)
	if err != nil {
		return "", err
	}
	_, ok := s.book().Now(id)
	if !ok {
		return "", fmt.Errorf("no to-do %q: todo_list has their ids", id)
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	mode := externalRunUpsert
	if action == "link" {
		mode = externalRunLink
	} else if action == "update" {
		mode = externalRunUpdate
	}
	todo, changed, err := s.putTodoExternalRun(ctx, id, in, mode)
	if err != nil {
		if errors.Is(err, todobook.ErrExternalRunNotLinked) {
			return "", fmt.Errorf("the to-do is not linked to %s/%s: %w", strings.TrimSpace(a.Source), strings.TrimSpace(a.RunID), err)
		}
		return "", err
	}
	verb := "Updated"
	if !changed {
		verb = "Already current:"
	}
	if todo.ExternalRun == nil {
		return verb + " the external run was Unlinked: " + todoLine(todo, time.Now(), s.location(ctx)), nil
	}
	return verb + " external run " + todo.ExternalRun.Source + "/" + clip(oneLine(string(todo.ExternalRun.RunID)), 160) + " (" + string(todo.ExternalRun.Status) + "): " +
		todoLine(todo, time.Now(), s.location(ctx)), nil
}
