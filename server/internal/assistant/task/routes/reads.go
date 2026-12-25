// Package routes serves the Core Task Kernel's HTTP surface.
//
//persona:layer application
package routes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"unsafe"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Register installs the read routes at their Manager boundary. The roster uses
// the same setting when it advertises tasks_contracts_v1 to the Hub.
func Register(handle func(string, http.HandlerFunc), enabled func(context.Context) bool,
	list, revision, detail, timeline, rounds, image http.HandlerFunc,
) {
	for _, route := range []struct {
		pattern string
		read    http.HandlerFunc
	}{
		{assistantwire.RouteTaskList, list},
		{assistantwire.RouteTaskRevision, revision},
		{assistantwire.RouteTaskDetail, detail},
		{assistantwire.RouteTaskTimeline, timeline},
		{assistantwire.RouteTaskRounds, rounds},
		{assistantwire.RouteTaskImage, image},
	} {
		handle(route.pattern, WithKernel(enabled, route.read))
	}
}

// WithKernel applies the Manager's Task Kernel setting to a Core route.
func WithKernel(enabled func(context.Context) bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !enabled(r.Context()) {
			apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskContractsUnavailable, i18n.Err("assistant-task_reads.contracts_unavailable"))
			return
		}
		next(w, r)
	}
}

type listRow struct {
	summary assistantwire.TaskSummary
	title   string
	notes   string
	card    *assistantwire.WaitingCard
}

// ListSnapshot holds an immutable projected Core task list shared across filter, search, and cursor reads.
type ListSnapshot struct {
	rows        []listRow
	counts      assistantwire.TaskListCounts
	revision    string
	hasCards    bool
	snapToken   string
	approxBytes int
}

// NewListSnapshot projects rows through count and returns an immutable snapshot for ServeListPage.
func NewListSnapshot(capacity int, revision string) ListSnapshot {
	return ListSnapshot{
		rows:        make([]listRow, 0, capacity),
		revision:    revision,
		approxBytes: int(unsafe.Sizeof(ListSnapshot{})) + len(revision),
	}
}

// SetHasCards records whether waiting cards were built into this snapshot.
func (s *ListSnapshot) SetHasCards(on bool) { s.hasCards = on }

// HasCards reports whether waiting cards were built into this snapshot.
func (s ListSnapshot) HasCards() bool { return s.hasCards }

// Revision returns the snapshot's Core task list revision token.
func (s ListSnapshot) Revision() string { return s.revision }

// SetSnapshotToken attaches the opaque cursor snapshot token emitted into continuation cursors.
func (s *ListSnapshot) SetSnapshotToken(token string) { s.snapToken = token }

// SizeBytes returns the estimated retained memory footprint of the snapshot in bytes.
func (s ListSnapshot) SizeBytes() int { return s.approxBytes }

// DedupKey identifies the snapshot's content and card flavor for cursor snapshot deduplication.
func (s ListSnapshot) DedupKey() string {
	if s.revision == "" {
		return ""
	}
	if s.hasCards {
		return s.revision + "|cards"
	}
	return s.revision
}

// Add appends one projected task summary and updates the snapshot counts.
func (s *ListSnapshot) Add(summary assistantwire.TaskSummary, title, notes string, count func(*assistantwire.TaskListCounts, assistantwire.CoreTaskPhase)) {
	count(&s.counts, summary.Phase)
	s.rows = append(s.rows, listRow{summary: summary, title: title, notes: notes})
	s.approxBytes += rowApproxBytes(summary, title, notes)
}

func rowApproxBytes(summary assistantwire.TaskSummary, title, notes string) int {
	n := int(unsafe.Sizeof(listRow{})) + len(summary.ID) + len(summary.Manager) + len(summary.Title) +
		len(summary.Project) + len(summary.PartOf) + len(summary.EffectiveDirectionID) + len(summary.EffectiveDirectionName) +
		len(title) + len(notes)
	if summary.Wait != nil {
		n += int(unsafe.Sizeof(*summary.Wait)) + len(summary.Wait.Reason)
	}
	if summary.Idle != nil {
		n += int(unsafe.Sizeof(*summary.Idle))
	}
	if summary.Working != nil {
		n += int(unsafe.Sizeof(*summary.Working))
	}
	if summary.Needs != nil {
		n += int(unsafe.Sizeof(*summary.Needs))
	}
	if summary.RolePipeline != nil {
		n += int(unsafe.Sizeof(*summary.RolePipeline)) + len(summary.RolePipeline.HumanReason) + len(summary.RolePipeline.LastFinding) +
			len(summary.RolePipeline.Stages)*int(unsafe.Sizeof(assistantwire.RolePipelineSummaryStage{}))
	}
	return n
}

// AddCard gives the last task added its card: detail is its whole detail row, whose digest is the card's version, and
// card the shorter one the card carries. A row that cannot be written gets none: its reader asks for its detail.
func (s *ListSnapshot) AddCard(detail, card any) {
	whole, err := json.Marshal(detail)
	short, errShort := json.Marshal(card)
	if err != nil || errShort != nil {
		return
	}
	row, sum := &s.rows[len(s.rows)-1], sha256.Sum256(whole)
	row.card = &assistantwire.WaitingCard{ID: row.summary.ID, Manager: row.summary.Manager,
		Version: assistantwire.WaitingCardVersion(hex.EncodeToString(sum[:8])), Task: short}
	s.approxBytes += int(unsafe.Sizeof(assistantwire.WaitingCard{})) + len(short) + len(row.card.Version)
}

// ServeListPage filters, paginates, and writes one HTTP page from a projected snapshot.
func ServeListPage(w http.ResponseWriter, r *http.Request, page assistantwire.TaskPage, snapshot ListSnapshot) {
	ServeListPageWithPin(w, r, page, snapshot, "", nil)
}

// ServeListPageWithPin is ServeListPage that embeds pinnedToken when continuing from a pinned snapshot,
// or invokes pin when emitting a NextCursor from an unpinned snapshot.
func ServeListPageWithPin(w http.ResponseWriter, r *http.Request, page assistantwire.TaskPage, snapshot ListSnapshot, pinnedToken string, pin func(ListSnapshot) string) {
	if pinnedToken != "" {
		snapshot.snapToken = pinnedToken
	}
	if page.OwnerRows() {
		// Prove the opt-in was honored even for a peer that ignores unknown query parameters.
		w.Header().Set(assistantwire.TaskOwnerRowsHeader, "1")
	}
	w.Header().Set(assistantwire.TaskCloseGuardHeader, "1")
	tasks := make([]assistantwire.TaskSummary, 0, len(snapshot.rows))
	var cards []assistantwire.WaitingCard
	for _, row := range snapshot.rows {
		if page.Shows(row.summary.Phase, row.title, row.notes) {
			tasks = append(tasks, row.summary)
			if row.card != nil && page.Cards() {
				cards = append(cards, *row.card)
			}
		}
	}
	if snapshot.snapToken != "" {
		page = page.WithSnapshot(snapshot.snapToken)
	}
	tasks, next := page.Slice(tasks, false)
	if next != "" && snapshot.snapToken == "" && pin != nil {
		if token := pin(snapshot); token != "" {
			next = assistantwire.AttachCursorSnapshot(next, token)
		}
	}
	List(w, r, assistantwire.WaitingCardList{TaskList: assistantwire.TaskList{Tasks: tasks, Counts: snapshot.counts, NextCursor: next},
		Cards: assistantwire.CardsOf(tasks, cards)}, snapshot.revision)
}

// List writes the generated flat envelope and its page-specific validator.
func List(w http.ResponseWriter, r *http.Request, result assistantwire.WaitingCardList, revision string) {
	raw, err := json.Marshal(result)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	writeTagged(w, r, raw, assistantwire.TaskListETag(raw), revision)
}

// Revision returns the manager's lightweight validator without reading a page.
func Revision(w http.ResponseWriter, r *http.Request, revision string) {
	raw, _ := json.Marshal(assistantwire.TaskRevision{Revision: revision})
	writeTagged(w, r, raw, revision, revision)
}

func writeTagged(w http.ResponseWriter, r *http.Request, raw []byte, tag, revision string) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", "application/json")
	h.Set("ETag", tag)
	if revision != "" {
		h.Set(assistantwire.TaskRevisionHeader, revision)
	}
	if assistantwire.WeakETagMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(raw)
}
