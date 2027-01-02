package book

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// This file holds the narrow operations the assistant root reaches for the book's private sub-components and
// read projections. Every operation keeps the component and its locks inside the package and returns detached
// values or performs the named component action.

// ---- wake markers ----

// SaveWorkspaceDeliveryMerge persists merge evidence and notifies the book's reclaimer only when it changes.
func (b *Book) SaveWorkspaceDeliveryMerge(ctx context.Context, st platform.Store, managerID, todoID string, proof taskworkspace.MergeProof, logf func(string, ...any)) {
	managedworkspace.SaveWorkspaceDeliveryMerge(ctx, st, managerID, todoID, proof, &b.reclaimWake, logf)
}

// MergeWakeRecorded reports whether the PR-merge marker key was already recorded.
func (b *Book) MergeWakeRecorded(ctx context.Context, key string) (bool, error) {
	return b.markers.MergeRecorded(ctx, key)
}

// RememberMergedWakes records the delivered PR-merge markers.
func (b *Book) RememberMergedWakes(ctx context.Context, merges []wakemarks.Merge) {
	b.markers.RememberMerged(ctx, merges)
}

// ---- Someday marks ----

// SomedayUnchanged returns the comparison the hand-over basis uses: true while the mark revision stays as it was
// when the hand-over started. It reads the mark revision only; it never hands the mark table out.
func (b *Book) SomedayUnchanged(id string) func() bool {
	return b.marks.Unchanged(id)
}

// ---- reminder imports ----

// ImportReminders validates and imports the owner's reminder batch through the lifecycle importer owned by the book.
func (b *Book) ImportReminders(ctx context.Context, items []lifecycle.Reminder, actions lifecycle.ReminderActions) (modapi.ReminderImportResult, error) {
	return b.imports.ImportReminders(ctx, items, actions)
}

// ---- source report waits ----

// NoteReportWait remembers the longest answer wait observed for a source report.
func (b *Book) NoteReportWait(id string, wait time.Duration) {
	b.reports.NoteWait(id, wait)
}

// ReportWaitFloor returns at least the default wait and the longest remembered wait for id.
func (b *Book) ReportWaitFloor(id string, floor time.Duration) time.Duration {
	return b.reports.WaitFloor(id, floor)
}

// ---- deleted todos ----

// UnnamedDeletedTitles fills titles with empty entries for deleted to-dos extensions are not told of, matching
// DeletedTodos.Unnamed on the book-owned deletion set.
func (b *Book) UnnamedDeletedTitles(titles map[string]string) {
	b.deleted.Unnamed(titles)
}

// ---- conversation parties ----

// partyFact is one to-do's detached conversation parties for conversation deletion checks.
type partyFact struct {
	Origin     string
	Supervisor string
	Open       bool
	Cancelled  bool
}

// PartyFacts returns every to-do's origin and supervisor conversations with its open/cancelled state.
func (b *Book) PartyFacts() []partyFact {
	parties := b.Parties()
	out := make([]partyFact, len(parties))
	for i, p := range parties {
		out[i] = partyFact{Origin: p.origin, Supervisor: p.supervisor, Open: p.open, Cancelled: p.cancelled}
	}
	return out
}

// ---- highlights ----

// highlightInfo is the detached projection of one open to-do for the session highlights index.
type highlightInfo struct {
	Title       string
	Urgent      bool
	DirectionID string
}

// HighlightIndex returns the open, non-quiet to-dos by id and the session each active agent works for.
func (b *Book) HighlightIndex(now time.Time) (map[string]highlightInfo, map[[2]string]string) {
	rows, sessions := b.Highlights(now)
	out := make(map[string]highlightInfo, len(rows))
	for id, h := range rows {
		out[id] = highlightInfo{Title: h.title, Urgent: h.urgent, DirectionID: h.directionID}
	}
	return out, sessions
}

// ---- request pieces ----

// PieceEdit is the exported shape of the piece edge edit the root builds before validating a request.
type PieceEdit = pieceEdit

// ---- deliverable flight ----

// RunDeliverableFlight runs collect under the book-owned deliverable flight dedup key, returning the shared products
// and whether a live caller already ran the work.
func (b *Book) RunDeliverableFlight(ctx context.Context, key string, parent context.Context, timeout time.Duration,
	fn func(context.Context) []assistantwire.TodoClosingProducts) ([]assistantwire.TodoClosingProducts, bool) {
	return b.deliverables.Do(ctx, key, parent, timeout, fn)
}

// ---- history scheduling ----

// ScheduleHistory runs the history sweep once on the window's schedule; the window and its enabled gate stay private.
func (b *Book) ScheduleHistory(ctx context.Context, now time.Time, sweep func(context.Context, time.Time) error) {
	b.window.Schedule(ctx, now, sweep, b.cfg.logf)
}

// ---- workspace reclaim wake ----

// RunWorkspaceReclaim runs the managed-workspace reclaimer against the wake object owned with the book. The runner is
// the root component's existing method; the wake pointer is never returned to the caller.
func (b *Book) RunWorkspaceReclaim(ctx context.Context, first time.Duration,
	run func(context.Context, *managedworkspace.ReclaimWake, time.Duration)) {
	run(ctx, &b.reclaimWake, first)
}

// ---- other-todo visits ----

// ---- resume checks ----

// ResumeReview is the detached session-list review a supervisor resume attempt is checked against.
type ResumeReview struct {
	reviewer string
	listedAt time.Time
}

// RecordResumeCheck records a resume precheck against the current bindings.
func (b *Book) RecordResumeCheck(sender string, review ResumeReview, machine string, c proto.Session, ownerOnly bool) {
	b.NoteResumeCheck(sender, review, machine, c, ownerOnly)
}

// ---- outside-decision backing close ----

type outsideBackingStore interface {
	UpdateTodo(ctx context.Context, id string, title *string, notes *string, done *bool, updatedAt time.Time) (*db.TodoRow, error)
}

// CloseOutsideBacking closes the owner to-do backing a withdrawn outside decision through the store or, when the
// store is absent, on the memory row. The write sequence and row publish stay in the book; the returned effects let
// the root run its post-lock effects.
func (b *Book) CloseOutsideBacking(ctx context.Context, id string, now time.Time) (RowEffects, bool, error) {
	if err := b.Warm(ctx, id); err != nil {
		return RowEffects{}, false, err
	}
	b.writing.Lock()
	defer b.writing.Unlock()
	if _, ok := b.Now(id); !ok {
		return RowEffects{}, false, db.ErrTodoNotFound
	}
	var row *db.TodoRow
	if st, ok := b.storeAny().(outsideBackingStore); ok {
		done := true
		written, err := st.UpdateTodo(ctx, id, nil, nil, &done, now)
		if err != nil {
			return RowEffects{}, false, err
		}
		row = written
	} else {
		b.mu.RLock()
		current := b.rows[id]
		updated := *current
		updated.ApplyCompletion(&now, updated.DoneBy, updated.DoneReason, updated.StartError)
		r := RowFromTodo(updated)
		b.mu.RUnlock()
		r.UpdatedAt = now
		r.StateRevision++
		row = &r
	}
	effects, applied := b.PublishRow(RowUpdateRequest{
		id: id, row: *row,
	})
	if !applied {
		return effects, false, db.ErrTodoNotFound
	}
	return effects, true, nil
}

// WithListedAt sets ListedAt on a new ResumeReview.
func WithResumeReviewListedAt(v time.Time) func(*ResumeReview) {
	return func(o *ResumeReview) { o.listedAt = v }
}

// WithReviewer sets Reviewer on a new ResumeReview.
func WithResumeReviewReviewer(v string) func(*ResumeReview) {
	return func(o *ResumeReview) { o.reviewer = v }
}

// NewResumeReview builds a ResumeReview request with explicit options.
func NewResumeReview(opts ...func(*ResumeReview)) ResumeReview {
	var v ResumeReview
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// Reviewer returns Reviewer without exposing request storage.
func (v ResumeReview) Reviewer() string { return v.reviewer }

// ListedAt returns the observed listing time.
func (v ResumeReview) ListedAt() time.Time { return v.listedAt }
