package assistant

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const todoListPreviewRunes = 160

const (
	todoFieldsFull  = ""
	todoFieldsList  = "list"
	todoFieldsNotes = assistantwire.TodoFieldsNotes
)

// todoListRow is the opt-in wire row for fields=list (#22313). The explicit fields shadow the corresponding
// full fields at JSON encoding time. Every other field comes from the fully prepared listedTodo.
type todoListRow struct {
	*listedTodo
	Notes        struct{}             `json:"notes,omitzero"` // full notes are only needed on detail reads
	NotesPreview string               `json:"notes_preview,omitempty"`
	Brief        *todolist.RowBrief   `json:"brief,omitempty"`
	Supervision  *todoListSupervision `json:"supervision,omitempty"`
	Lineage      []todolist.RowWorker `json:"lineage,omitempty"`
}

type projectedTodosList struct {
	todosList
	Todos []todoListRow `json:"todos"`
}

// todoNotesRow carries the complete notes for search. The hub stamps the manager on each row.
type todoNotesRow struct {
	ID    string `json:"id"`
	Notes string `json:"notes"`
}

type notesTodosList struct {
	todosList
	Todos []todoNotesRow `json:"todos"`
}

func (row *listedTodo) notesRow() todoNotesRow {
	return todoNotesRow{ID: row.ID, Notes: row.Notes}
}

type todoListSupervision struct {
	Supervisor        string                   `json:"supervisor"` // task ownership and the supervising conversation link
	State             string                   `json:"state"`      // row status and review affordances
	Round             int                      `json:"round"`      // rework count
	UpdatedAt         time.Time                `json:"updated_at"` // recent activity ordering
	AutoReviewRunning bool                     `json:"auto_review_running,omitempty"`
	AcceptanceRecheck *acceptanceRecheckStatus `json:"acceptance_recheck,omitempty"`
	DoneWhen          []string                 `json:"done_when,omitempty"`
	Criteria          []todolist.RowCriterion  `json:"criteria,omitempty"`
	Progress          *todolist.RowProgress    `json:"progress,omitempty"`
	Reviews           []todolist.RowReview     `json:"reviews"`
	Parked            *todoListParked          `json:"parked,omitempty"`
}

// Keep the parked markers for labels, deadlines, handoff links and the fallback when there is no top-level wait.
type todoListParked struct {
	Reason       string                `json:"reason"`
	Until        time.Time             `json:"until"`
	WaitingOn    string                `json:"waiting_on"`
	Count        int                   `json:"count"`
	WatchStopped bool                  `json:"watch_stopped,omitempty"`
	Handoff      *taskHandoffTarget    `json:"handoff,omitempty"`
	Evidence     *todoListParkEvidence `json:"evidence,omitempty"`
}

// The fallback reads the source, wake condition and sent contact, and links a pending ask by interaction ID.
type todoListParkEvidence struct {
	Kind          string       `json:"kind"`
	Target        string       `json:"target"`
	URL           string       `json:"url,omitempty"`
	Wake          string       `json:"wake"`
	Ready         bool         `json:"ready,omitempty"`
	Contact       *ParkContact `json:"contact,omitempty"`
	InteractionID string       `json:"interaction_id,omitempty"`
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
		out.Brief = &todolist.RowBrief{}
		if req := row.Brief.Request; req != nil {
			out.Brief.Request = &todolist.RowRequest{At: req.At, Text: textfmt.Cut(req.Text, todoListPreviewRunes)}
		}
	}
	for _, step := range row.Lineage {
		if step.Current {
			out.Lineage = []todolist.RowWorker{{Current: true, Machine: step.Machine, Session: step.Session, Agent: step.Agent}}
			break
		}
	}
	return out
}

func listSupervision(v *Supervision) *todoListSupervision {
	if v == nil {
		return nil
	}
	out := &todoListSupervision{Supervisor: v.Supervisor, State: v.State, Round: v.Round, UpdatedAt: v.UpdatedAt,
		AutoReviewRunning: v.AutoReview != nil && v.AutoReview.State == autoRunning,
		AcceptanceRecheck: v.AcceptanceRecheck,
		DoneWhen:          v.DoneWhen, Criteria: make([]todolist.RowCriterion, len(v.Criteria))}
	for i, c := range v.Criteria {
		out.Criteria[i] = todolist.RowCriterion{Criterion: c.Criterion, State: c.State}
		if slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale }) {
			out.Criteria[i].Artifacts = []todolist.RowArtifact{{Stale: true}}
		}
	}
	if p := v.Progress; p != nil {
		out.Progress = &todolist.RowProgress{Kind: p.Kind, Step: p.Step, Steps: p.Steps, At: p.At,
			Text: textfmt.Cut(textfmt.FirstNonEmpty(p.Line, p.Text), todoListPreviewRunes)}
	}
	out.Reviews = make([]todolist.RowReview, 0, min(len(v.Reviews), 2))
	if last := len(v.Reviews) - 1; last >= 0 {
		// Notifications look back for the latest owner decision. Keep the final review last, in ledger order.
		ownerReview := -1
		if v.Reviews[last].Verdict != reviewNeedsUser {
			for i := last - 1; i >= 0; i-- {
				if v.Reviews[i].Verdict == reviewNeedsUser {
					ownerReview = i
					out.Reviews = append(out.Reviews, listReview(&v.Reviews[i]))
					break
				}
			}
		}
		out.Reviews = append(out.Reviews, listReview(&v.Reviews[last]))
		if len(v.DoneWhen) == 0 && len(v.Reviews) > len(out.Reviews) {
			final := &out.Reviews[len(out.Reviews)-1]
			all := make([][]todolist.RowCheck, len(v.Reviews))
			for i := range v.Reviews {
				all[i] = rowChecks(v.Reviews[i].Checks)
			}
			final.Checks = append(final.Checks, todolist.CarryChecks(all, ownerReview)...)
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

func listReview(r *TaskReview) todolist.RowReview {
	return todolist.RowReview{At: r.At, Verdict: r.Verdict, Reason: textfmt.Cut(r.Reason, todoListPreviewRunes),
		Note: textfmt.Cut(r.Note, todoListPreviewRunes), Checks: rowChecks(r.Checks)}
}

func rowChecks(checks []ReviewCheck) []todolist.RowCheck {
	out := make([]todolist.RowCheck, len(checks))
	for i, c := range checks {
		out[i] = todolist.RowCheck{Criterion: c.Criterion, Met: c.Met}
	}
	return out
}
