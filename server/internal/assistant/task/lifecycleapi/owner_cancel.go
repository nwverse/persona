package lifecycleapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// DecisionRefMax bounds an extension's idempotency ref on POST /decisions.
	DecisionRefMax = 200
)

// OwnPersonFullDevice reports whether r was relayed by the hub for one of the owner's own
// signed-in full devices (matching the hub's PersonHeader contract: never a hub master token,
// pairing code, extension, read-only/answer-only device, duplicated headers, or absent headers).
func OwnPersonFullDevice(r *http.Request) bool { return requestrole.OwnPersonFullDevice(r) }

// DecisionOrigin sets row's source and provenance from the caller's role and extension identity:
// a device writes manual (default) or outcome; an extension writes outcome only with optional ref.
func DecisionOrigin(r *http.Request, row *db.TodoDecisionRow, source, ref string) error {
	ext := strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
	if r.Header.Get(assistantwire.RoleHeader) == "extension" {
		if ext == "" {
			return errors.New("extension unknown")
		}
	} else if ext != "" {
		return errors.New("extension identity requires extension role")
	}
	switch {
	case source == "" && ext != "", source == db.DecisionOutcome:
		row.Source = db.DecisionOutcome
	case source == "" || source == db.DecisionManual:
		if ext != "" {
			return errors.New("an extension writes outcomes only")
		}
	default:
		return errors.New("source must be manual or outcome")
	}
	if ext == "" {
		if ref != "" {
			return errors.New("ref is an extension's")
		}
		return nil
	}
	if row.SupersedesID != "" {
		return errors.New("an extension cannot supersede a decision")
	}
	if strings.Contains(ref, "#") || utf8.RuneCountInString(ref) > DecisionRefMax {
		return fmt.Errorf("ref must be at most %d characters without '#'", DecisionRefMax)
	}
	row.SourceMachine = "extension:" + ext
	if ref != "" {
		row.SourceMessage = "ext:" + ext + ":" + ref
	}
	return nil
}

// ServeTodoDecisionCreate handles POST /api/v1/todos/{id}/decisions and POST /api/v1/tasks/{id}/decisions,
// supporting manual/outcome/reported entries.
func ServeTodoDecisionCreate(
	writer func(*http.Request) bool,
	prepare func(context.Context, http.ResponseWriter) (store any, ok bool),
	exists func(string) bool,
	reportConcern func(http.ResponseWriter, *http.Request, string, string),
	newID func() string,
	now func() time.Time,
	clipText func(string) string,
	saveRegular func(context.Context, any, db.TodoDecisionRow) (bool, error),
	writeErr func(http.ResponseWriter, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		store, ok := prepare(r.Context(), w)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !exists(id) {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		var in struct {
			Question     string `json:"question"`
			Choice       string `json:"choice"`
			Reason       string `json:"reason"`
			SupersedesID string `json:"supersedes_id"`
			Source       string `json:"source"`
			Ref          string `json:"ref"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(in.Source) == db.DecisionReported {
			reportConcern(w, r, id, in.Choice)
			return
		}
		row := db.TodoDecisionRow{
			ID:           newID(),
			TodoID:       id,
			Question:     clipText(in.Question),
			Choice:       clipText(in.Choice),
			Reason:       clipText(in.Reason),
			Source:       db.DecisionManual,
			SupersedesID: strings.TrimSpace(in.SupersedesID),
			CreatedAt:    now(),
		}
		if err := DecisionOrigin(r, &row, strings.TrimSpace(in.Source), strings.TrimSpace(in.Ref)); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if row.Question == "" || row.Choice == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("question and choice cannot be empty"))
			return
		}
		inserted, err := saveRegular(r.Context(), store, row)
		if err != nil {
			writeErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"decision": row, "inserted": inserted})
	}
}

// RunDirectCancel executes the direct cancellation flow (load, outside withdrawal, CAS,
// concern check, guard, ExecuteCancelGuarded, rollback, and publish) with narrow callbacks.
func RunDirectCancel[T any](
	ctx context.Context,
	store any,
	id, reason string,
	expectedVersion *int64,
	prepare func() (T, func(), func(context.Context) error, func(context.Context), func(context.Context), error),
	lock func() func(),
	readBase func() (T, int64, bool, bool, bool, bool),
	checkReceived func(T) error,
	readRow func(T) (db.TodoRow, bool, bool),
	guard func(T) func(context.Context, db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow) error,
	publish func(T, *db.TodoRow, time.Time, func()) T,
) (T, error) {
	var zero T
	cur, releaseOW, commitOW, rollbackOW, notifyOW, err := prepare()
	if err != nil {
		return zero, err
	}
	defer releaseOW()
	unlock := lock()
	unlocked := false
	safeUnlock := func() {
		if !unlocked {
			unlocked = true
			unlock()
		}
	}
	base, rev, isConcern, open, closedForGood, ok := readBase()
	if !ok {
		safeUnlock()
		return zero, db.ErrTodoNotFound
	}
	if err := CheckCancelCAS(ctx, store, id, expectedVersion, rev); err != nil {
		safeUnlock()
		return zero, err
	}
	if isConcern && open {
		safeUnlock()
		return zero, db.ErrConcernUnreported
	}
	if !closedForGood && checkReceived != nil {
		if err := checkReceived(base); err != nil {
			safeUnlock()
			return zero, err
		}
	}
	if err := commitOW(ctx); err != nil {
		safeUnlock()
		return zero, err
	}
	now := time.Now().UTC()
	var cancelGuard func(context.Context, db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow) error
	if guard != nil {
		cancelGuard = guard(base)
	}
	row, err := ExecuteCancelGuarded(ctx, store, id, reason, expectedVersion, now, func() (db.TodoRow, bool, bool) {
		return readRow(base)
	}, cancelGuard)
	if err != nil {
		rollbackOW(ctx)
		safeUnlock()
		return zero, err
	}
	out := publish(cur, row, now, safeUnlock)
	safeUnlock()
	releaseOW()
	notifyOW(ctx)
	return out, nil
}

// ServePatch handles the HTTP request/error boundary for PATCH /api/v1/todos/{id} and PATCH /api/v1/tasks/{id}.
func ServePatch(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	readMeta func(string) (ownerRequested bool, waitingKind, waitingOn string, ok bool),
	apply func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, e db.TodoEdit, project *string, partOf, after json.RawMessage, closeWarnings *[]assistantwire.TodoCloseBlocker) (handled bool, err error),
	isStoreErr, isOutsidePending, isCloseHold, isPieceErr func(error) bool,
	sanitizePiece func(context.Context, http.ResponseWriter, *http.Request, string, json.RawMessage, json.RawMessage) (error, bool),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		id := r.PathValue("id")
		ownerReq, waitKind, waitOn, ok := readMeta(id)
		if !ok {
			routes.WriteTaskItemNotFound(w, r)
			return
		}
		e, inProject, inPartOf, inAfter, inForce, inForceReason, inRequireGuard, parsed := ParsePatchRequest(
			w, r, requestrole.Full(r), ownerReq, waitKind, waitOn)
		if !parsed {
			return
		}
		ctx := r.Context()
		var closeWarnings []assistantwire.TodoCloseBlocker
		if e.Done != nil && *e.Done {
			ext := r.Header.Get(assistantwire.RoleHeader) == "extension"
			var err error
			ctx, err = WithManualClose(ctx, requestrole.Full(r) && !ext, inRequireGuard, inForce, inForceReason, func(warnings []assistantwire.TodoCloseBlocker) {
				closeWarnings = warnings
			})
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		} else if err := ValidateNonCloseForce(inForce, inForceReason); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		handled, err := apply(ctx, w, r, id, e, inProject, inPartOf, inAfter, &closeWarnings)
		if handled || err == nil {
			return
		}
		WritePatchError(w, r, err, isStoreErr, isOutsidePending, isCloseHold, isPieceErr,
			func() (error, bool) { return sanitizePiece(ctx, w, r, id, inPartOf, inAfter) })
	}
}

// ServeCreate handles the shared role/readability/error shell for POST /api/v1/todos and POST /api/v1/tasks.
func ServeCreate(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	create func(ctx context.Context, w http.ResponseWriter, r *http.Request, core bool) error,
	errConcernNoStore error,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		err := create(r.Context(), w, r, r.Pattern == assistantwire.RouteTaskCreate)
		if err == nil {
			return
		}
		if errors.Is(err, errConcernNoStore) {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// FormatReminderText formats a reminder title and body for push and channel delivery.
func FormatReminderText(l i18n.Lang, loc *time.Location, title, due string, overdue bool, notes, sep string, at, now time.Time, lateThreshold time.Duration) (string, string) {
	var parts []string
	if due != "" {
		key := "assistant-todos.remind_due"
		if overdue {
			key = "assistant-todos.remind_overdue"
		}
		parts = append(parts, i18n.T(l, key, i18n.Args{"when": due}))
	}
	if strings.TrimSpace(notes) != "" {
		parts = append(parts, notes)
	}
	if now.Sub(at) > lateThreshold {
		parts = append(parts, i18n.T(l, "assistant-todos.remind_late", i18n.Args{"when": at.In(loc).Format("01-02 15:04")}))
	}
	if len(parts) == 0 {
		parts = append(parts, i18n.T(l, "assistant-todos.remind_body"))
	}
	return textfmt.Clip(title, 120), strings.Join(parts, sep)
}

// ServeBindAgent handles the shared role/readability/target-state shell for PUT /api/v1/{todos,tasks}/{id}/agents/{mid}/{sid}.
func ServeBindAgent(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	readState func(id string) (done, ok bool),
	bind func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		todoID, mid, sid := r.PathValue("id"), r.PathValue("mid"), r.PathValue("sid")
		done, ok := readState(todoID)
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		if done {
			apierr.Write(w, http.StatusConflict, errors.New("todo is already completed"))
			return
		}
		bind(w, r, todoID, mid, sid)
	}
}

// ServeUnbindAgent handles the shared role/readability/target-lookup shell for DELETE /api/v1/{todos,tasks}/{id}/agents/{mid}/{sid}.
func ServeUnbindAgent(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	hasAgent func(todoID, mid, sid string) (todoOK, agentOK bool),
	loadWork func(context.Context) bool,
	unbind func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		todoID, mid, sid := r.PathValue("id"), r.PathValue("mid"), r.PathValue("sid")
		todoOK, agentOK := hasAgent(todoID, mid, sid)
		if !todoOK {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		if !agentOK {
			apierr.Write(w, http.StatusNotFound, errors.New("agent link not found"))
			return
		}
		if !loadWork(r.Context()) {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("the agents' work could not be read yet"))
			return
		}
		unbind(w, r, todoID, mid, sid)
	}
}

// EvalManualClose evaluates manual close blockers and fallback activity checks for PATCH close and recovery.
func EvalManualClose[W any](
	ctx context.Context,
	id string,
	checkActivity bool,
	snapshot func(time.Time) (W, []assistantwire.TodoCloseBlocker),
	recordWork func(W),
	snapshotErr func(time.Time) error,
	unconfirmedErr func() error,
) (string, bool, error) {
	at := time.Now()
	work, blockers := snapshot(at)
	active, forced, forcedReason, err := CheckManualCloseContext(ctx, id, blockers)
	if err != nil {
		return "", false, err
	}
	if active {
		if recordWork != nil {
			recordWork(work)
		}
		return forcedReason, forced, nil
	}
	if checkActivity {
		return "", false, snapshotErr(at)
	}
	return "", false, unconfirmedErr()
}

// RunReminderLoop runs a wakeable polling loop that sleeps up to idle between due checks.
func RunReminderLoop(ctx context.Context, wake <-chan struct{}, idle time.Duration, ready func() bool, nextDue func(time.Time) time.Time) {
	for ctx.Err() == nil {
		wait := idle
		if ready() {
			if next := nextDue(time.Now()); !next.IsZero() {
				wait = min(wait, max(time.Until(next), 50*time.Millisecond))
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// DispatchDueReminders scans reminder candidates, returns the earliest future reminder time,
// and invokes fire in chronological order for all due items unless standby is true.
func DispatchDueReminders(now time.Time, scan func(visit func(id string, remindAt, remindedAt, doneAt *time.Time)), standby func() bool, fire func(id string, at time.Time)) time.Time {
	type due struct {
		id string
		at time.Time
	}
	var dues []due
	var next time.Time
	scan(func(id string, remindAt, remindedAt, doneAt *time.Time) {
		if remindAt == nil || remindedAt != nil || doneAt != nil {
			return
		}
		if !remindAt.After(now) {
			dues = append(dues, due{id, *remindAt})
		} else if next.IsZero() || remindAt.Before(next) {
			next = *remindAt
		}
	})
	if len(dues) == 0 || standby() {
		return next
	}
	slices.SortFunc(dues, func(a, b due) int { return a.at.Compare(b.at) })
	for _, d := range dues {
		fire(d.id, d.at)
	}
	return next
}
