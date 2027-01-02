package readmodel

import (
	"strings"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const todoListPreviewRunes = 160

// List is GET /api/v1/todos's answer: the rows, each with its view, the list's counts, optional todos_v2 shared
// blockers and board projection, and the cursor for closed rows beyond the bounded default window.
type List = list

type list struct {
	assistantwire.TodoReadMetadata
	assistantwire.TodoBoardRead
	assistantwire.TodoClosedWindow
	Todos  []ListedTodo             `json:"todos"`
	Counts assistantwire.TodoCounts `json:"counts"`
	// TodoWriteSeq is the write high-water mark this list was read at; clients use it before calling a missing task gone.
	TodoWriteSeq uint64 `json:"todo_write_seq,omitempty"`
	// Partial: an extension's list left out a to-do it cannot be told about yet, which is not one that was deleted:
	// read the list again later (#12216). Never on a device's list.
	Partial bool `json:"partial,omitempty"`
}

// As is the answer with its rows in the representation fields asks for.
func (l list) As(fields string) any {
	switch fields {
	case FieldsList:
		return projectedTodosList{List: l, Todos: mapRows(l.Todos, (*listedTodo).listRow)}
	case FieldsNotes:
		return notesTodosList{List: l, Todos: mapRows(l.Todos, (*listedTodo).notesRow)}
	}
	return l
}

func mapRows[T any](rows []ListedTodo, as func(*listedTodo) T) []T {
	out := make([]T, len(rows))
	for i := range rows {
		out[i] = as(&rows[i])
	}
	return out
}

// as is the row in the representation fields asks for.
func (row *listedTodo) as(fields string) any {
	switch fields {
	case FieldsList:
		return row.listRow()
	case FieldsNotes:
		return row.notesRow()
	}
	return *row
}

// The representations of a list's rows (?fields=).
const (
	FieldsFull  = ""
	FieldsList  = "list"
	FieldsNotes = assistantwire.TodoFieldsNotes
)

// todoListRow is the opt-in wire row for fields=list (#22313). The explicit fields shadow the corresponding
// full fields at JSON encoding time. Every other field comes from the fully prepared listedTodo.
type todoListRow struct {
	*listedTodo
	Notes        struct{}             `json:"notes,omitzero"` // full notes are only needed on detail reads
	NotesPreview string               `json:"notes_preview,omitempty"`
	Brief        *todoListBrief       `json:"brief,omitempty"`
	Supervision  *todoListSupervision `json:"supervision,omitempty"`
	Lineage      []todoListWorker     `json:"lineage,omitempty"`
}

type projectedTodosList struct {
	List
	Todos []todoListRow `json:"todos"`
}

// todoNotesRow carries the complete notes for search. The hub stamps the manager on each row.
type todoNotesRow struct {
	ID    string `json:"id"`
	Notes string `json:"notes"`
}

type notesTodosList struct {
	List
	Todos []todoNotesRow `json:"todos"`
}

func (row *listedTodo) notesRow() todoNotesRow {
	return todoNotesRow{ID: row.ID, Notes: row.Notes}
}

// ListBrief is a to-do's brief cut as fields=list cuts it.
// Keep brief presence for task classification and request time and words for grouping and quoting requests.
type ListBrief = todoListBrief

type todoListBrief struct {
	Request *todoListRequest `json:"request,omitempty"`
}

type todoListRequest struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// ListSupervision is a to-do's supervision cut as fields=list cuts it.
type ListSupervision = todoListSupervision

type todoListSupervision struct {
	Supervisor        string                            `json:"supervisor"` // task ownership and the supervising conversation link
	State             string                            `json:"state"`      // row status and review affordances
	Round             int                               `json:"round"`      // rework count
	UpdatedAt         time.Time                         `json:"updated_at"` // recent activity ordering
	AutoReviewRunning bool                              `json:"auto_review_running,omitempty"`
	AcceptanceRecheck *todobook.AcceptanceRecheckStatus `json:"acceptance_recheck,omitempty"`
	DoneWhen          []string                          `json:"done_when,omitempty"`
	Criteria          []assistantwire.TodoListCriterion `json:"criteria,omitempty"`
	Progress          *todoListProgress                 `json:"progress,omitempty"`
	Reviews           []todoListReview                  `json:"reviews"`
	Parked            *todoListParked                   `json:"parked,omitempty"`
}

// Keep the progress status, step counter, activity time and one display line. Text also serves consumers that
// read only progress.text, so it carries the paraphrase when one is available.
type todoListProgress struct {
	Kind  string    `json:"kind"`
	Step  int       `json:"step,omitempty"`
	Steps int       `json:"steps,omitempty"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// Keep the review time and verdict for row status and decision identity, summaries, and checklist results.
type todoListReview struct {
	At      time.Time       `json:"at"`
	Verdict string          `json:"verdict"`
	Reason  string          `json:"reason,omitempty"`
	Note    string          `json:"note,omitempty"`
	Checks  []todoListCheck `json:"checks,omitempty"`
}

type todoListCheck struct {
	Criterion string `json:"criterion"`
	Met       bool   `json:"met"`
}

// Keep the parked markers for labels, deadlines, handoff links and the fallback when there is no top-level wait.
type todoListParked struct {
	Reason       string                      `json:"reason"`
	Until        time.Time                   `json:"until"`
	WaitingOn    string                      `json:"waiting_on"`
	Count        int                         `json:"count"`
	WatchStopped bool                        `json:"watch_stopped,omitempty"`
	Handoff      *todobook.TaskHandoffTarget `json:"handoff,omitempty"`
	Evidence     *todoListParkEvidence       `json:"evidence,omitempty"`
}

// The fallback reads the source, wake condition and sent contact, and links a pending ask by interaction ID.
type todoListParkEvidence struct {
	Kind          string                `json:"kind"`
	Target        string                `json:"target"`
	URL           string                `json:"url,omitempty"`
	Wake          string                `json:"wake"`
	Ready         bool                  `json:"ready,omitempty"`
	Contact       *todobook.ParkContact `json:"contact,omitempty"`
	InteractionID string                `json:"interaction_id,omitempty"`
}

// Inbox links use the current worker's address and label. Current without a session still supersedes older workers.
type todoListWorker struct {
	Current bool   `json:"current"`
	Machine string `json:"machine,omitempty"`
	Session string `json:"session_id,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

func (row *listedTodo) listRow() todoListRow {
	out := todoListRow{listedTodo: row, Supervision: listSupervision(row.Supervision)}
	// The first nonempty line is enough for the list's note summary.
	for line := range strings.SplitSeq(row.Notes, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out.NotesPreview = textfmt.Cut(line, todoListPreviewRunes)
			break
		}
	}
	if row.Brief != nil {
		out.Brief = &todoListBrief{}
		if req := row.Brief.Request; req != nil {
			out.Brief.Request = &todoListRequest{At: req.At, Text: textfmt.Cut(req.Text, todoListPreviewRunes)}
		}
	}
	for _, step := range row.Lineage {
		if step.Current {
			out.Lineage = []todoListWorker{{Current: true, Machine: step.Machine, Session: step.Session, Agent: step.Agent}}
			break
		}
	}
	return out
}

// Short are the row's long parts cut as fields=list cuts them: its notes, brief and supervision.
func (row *listedTodo) Short() (notes string, brief *ListBrief, supervision *ListSupervision) {
	short := row.listRow()
	return short.NotesPreview, short.Brief, short.Supervision
}

func listSupervision(v *todobook.Supervision) *todoListSupervision {
	if v == nil {
		return nil
	}
	out := &todoListSupervision{Supervisor: v.Supervisor, State: v.State, Round: v.Round, UpdatedAt: v.UpdatedAt,
		AutoReviewRunning: v.AutoReview != nil && v.AutoReview.State == todobook.AutoRunning,
		AcceptanceRecheck: v.AcceptanceRecheck,
		DoneWhen:          v.DoneWhen, Criteria: records.ListCriteria(v.Criteria)}
	if p := v.Progress; p != nil {
		out.Progress = &todoListProgress{Kind: p.Kind, Step: p.Step, Steps: p.Steps, At: p.At,
			Text: textfmt.Cut(textfmt.FirstNonEmpty(p.Line, p.Text), todoListPreviewRunes)}
	}
	out.Reviews = make([]todoListReview, 0, min(len(v.Reviews), 2))
	if last := len(v.Reviews) - 1; last >= 0 {
		// Notifications look back for the latest owner decision. Keep the final review last, in ledger order.
		ownerReview := -1
		if v.Reviews[last].Verdict != todobook.ReviewNeedsUser {
			for i := last - 1; i >= 0; i-- {
				if v.Reviews[i].Verdict == todobook.ReviewNeedsUser {
					ownerReview = i
					out.Reviews = append(out.Reviews, listReview(&v.Reviews[i]))
					break
				}
			}
		}
		out.Reviews = append(out.Reviews, listReview(&v.Reviews[last]))
		if len(v.DoneWhen) == 0 && len(v.Reviews) > len(out.Reviews) {
			final := &out.Reviews[len(out.Reviews)-1]
			final.Checks = append(final.Checks, todolist.CarryChecks(len(v.Reviews), ownerReview,
				func(i int) []todoListCheck { return listReview(&v.Reviews[i]).Checks },
				func(c todoListCheck) string { return c.Criterion })...)
		}
	}
	if p := v.Parked; p != nil {
		out.Parked = &todoListParked{Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn, Count: p.Count,
			WatchStopped: p.WatchStopped, Handoff: p.Handoff}
		if e := p.Evidence; e != nil {
			out.Parked.Evidence = &todoListParkEvidence{Kind: e.Kind, Target: e.Target, URL: e.URL, Wake: e.Wake,
				Ready: e.Ready, Contact: e.Contact, InteractionID: e.InteractionID}
		}
	}
	return out
}

func listReview(r *todobook.TaskReview) todoListReview {
	out := todoListReview{At: r.At, Verdict: r.Verdict, Reason: textfmt.Cut(r.Reason, todoListPreviewRunes),
		Note: textfmt.Cut(r.Note, todoListPreviewRunes), Checks: make([]todoListCheck, len(r.Checks))}
	for i, c := range r.Checks {
		out.Checks[i] = todoListCheck{Criterion: c.Criterion, Met: c.Met}
	}
	return out
}
