package readmodel

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TodoAsk is a to-do's open ask, as GET /api/v1/todos carries it: the verdict line in the words of its Lark card; outcome a
// conclusion's verdict (done, cannot or decide; none for a deployed task's "Please verify"); recommend a decision's
// recommended option, which OK takes; asked_at the round, which the accept route takes; risk how risky answering it is
// (askRisk), which the view's decision reads; link the direct evidence/PR/MR URL when present and not merely the
// to-do's own /todos/<id> page.
//
// A decision also carries what makes it answerable where it is listed (#3804, decision.go): question, what is to be
// decided, in one text for older clients, and the same apart: headline (one sentence), detail (the rest) and
// follow_up_preview (what an option sends, #23229); why_owner, why only the owner can decide; options, the recommended
// first, each with what it leads to; cost_of_waiting; from and stands, where the task came from and where it stands, as
// the hub knows them, and background, both in one line in the request's language; deadline, and default: "taken" when
// the recommendation is taken at the deadline, "never" when it never is; responses, the fixed answers the accept route
// takes besides an option. A decision from before #3804 has none of them.
type TodoAsk = todoAsk

type todoAsk struct {
	Depth string `json:"depth,omitempty"`
	assistantwire.TodoDecisionAsk
	SourceCheck assistantwire.DecisionCheck `json:"-"`
	// Questions retains an expired ask_user card's original form, including multiple questions/selections.
	Questions []proto.Question `json:"questions,omitempty"`
	// AskConversation is the session whose ask_user card expired into this todo (#1617): the ask record's
	// SessionID. It homes the question in that conversation's Needs-you tray. It never sets origin, so the
	// to-do stays a personal question rather than a task the conversation handed out (#1852, #1909).
	AskConversation string `json:"ask_conversation,omitempty"`
	// VisualEvidence carries sanitized, client-ready visual acceptance evidence (metrics, links, and
	// screenshot preview metadata without local filesystem paths) for Web/App renderers.
	VisualEvidence *VisualEvidence `json:"visual_evidence,omitempty"`
}

// VisualEvidence is the sanitized visual evidence an ask shows. It leaves out local paths, computer ids and upload
// errors.
type VisualEvidence = visualEvidence

type visualEvidence struct {
	Screenshots []VisualScreenshot           `json:"screenshots,omitempty"`
	Metrics     []acceptance.VisualMetricRow `json:"metrics,omitempty"`
	Links       []todobook.VisualLink        `json:"links,omitempty"`
}

// VisualScreenshot is one sanitized screenshot of an ask's evidence.
type VisualScreenshot = visualScreenshot

type visualScreenshot struct {
	ImageURL   string `json:"image_url,omitempty"`
	FileIndex  int    `json:"-"`
	Label      string `json:"label,omitempty"`
	Caption    string `json:"caption,omitempty"`
	ImgKey     string `json:"img_key,omitempty"`
	PreviewURL string `json:"preview_url,omitempty"`
	// Unavailable marks a screenshot whose bytes are deterministically rejected (path outside the
	// allowed roots, unreadable, too large or wrong type): clients render an "image unavailable"
	// marker instead of an empty image slot. It never carries a path or machine id.
	Unavailable bool `json:"unavailable,omitempty"`
}

// ListedTodo is a to-do as GET /api/v1/todos lists it: with its ask while one waits (none: no `ask`, which a client
// that does not know it never reads), and, while it is open and nobody works on it, why (`orphaned`); once projected,
// its view.
type ListedTodo = listedTodo

type listedTodo struct {
	todobook.Todo
	StateSection           string                     `json:"-"`
	TaskSummary            *assistantwire.TaskSummary `json:"-"`
	HasChildren            bool                       `json:"-"`
	PlanningAfter          []string                   `json:"-"` // Editable prerequisites before After is narrowed to active waits.
	BlockerReadFailed      bool                       `json:"-"`
	cachedPlan             *Plan
	cachedPlanKnown        bool
	PrimaryWait            *assistantwire.TodoPrimaryWait `json:"primary_wait,omitempty"`
	readinessWaits         []assistantwire.TodoWait
	startWait              *assistantwire.TodoWait
	StartWaiting           bool                                 `json:"start_waiting,omitempty"`
	PrerequisiteBlockers   []string                             `json:"prerequisite_blockers,omitzero"`
	Prerequisites          []assistantwire.PlanTaskPrerequisite `json:"prerequisites,omitempty"`
	ActiveBlockers         []assistantwire.TodoActiveBlocker    `json:"active_blockers,omitempty"`
	Ask                    *TodoAsk                             `json:"ask,omitempty"`
	DecisionReview         *projection.DecisionReview           `json:"decision_review,omitempty"`
	DecisionLater          *assistantwire.TodoDecisionLater     `json:"decision_later,omitempty"`
	StoryProgress          *assistantwire.TaskStoryProgress     `json:"story_progress,omitempty"`
	Orphaned               *orphans.Observation                 `json:"orphaned,omitempty"`
	View                   *assistantwire.TodoSummary           `json:"view,omitempty"`
	Wait                   *assistantwire.TodoWait              `json:"wait,omitempty"`
	RepoGate               *assistantwire.RepoGate              `json:"repo_gate,omitempty"`
	ItemType               string                               `json:"item_type,omitempty"`
	ChildSummary           *assistantwire.TodoChildSummary      `json:"child_summary,omitempty"`
	ParentTitle            string                               `json:"parent_title,omitempty"`
	CoveredByTitle         string                               `json:"covered_by_title,omitempty"`
	EffectiveDirectionID   string                               `json:"effective_direction_id,omitempty"`
	EffectiveDirectionName string                               `json:"effective_direction_name,omitempty"`
}

// HasTaskWork says whether t is work on a task, execution on a row an older client marked personal included.
func HasTaskWork(t todobook.Todo, linkedWork bool) bool {
	return t.ItemType == db.ItemTypeTask || t.ExternalRun != nil || todobook.HasTaskWork(t, linkedWork)
}

// classifyTask classifies the row once with both repository links and brief criteria, even on a header-only read.
func (row *listedTodo) classifyTask(linkedWork bool) bool {
	row.ItemType = todobook.EffectiveItemType(row.Todo, linkedWork)
	return HasTaskWork(row.Todo, linkedWork)
}

// DecisionHidden says whether the owner put the row's decision off or dismissed its review.
func (row *listedTodo) DecisionHidden() bool {
	return row.DecisionLater != nil || (row.DecisionReview != nil && row.DecisionReview.DismissalID != "")
}

// ForExtension is the row as an extension's token is shown it: without the owner's deferral and direction topology.
// What it names of other to-dos is left out of the finished answer (the routes).
func (row *listedTodo) ForExtension() ListedTodo {
	t := *row
	t.DecisionLater, t.EffectiveDirectionID, t.EffectiveDirectionName = nil, "", ""
	if t.Ask != nil {
		ask := *t.Ask            // copy: Ask is a pointer into the shared read snapshot
		ask.AskConversation = "" // web-only home hint; extensions keep the ask itself, not the owner's session id
		t.Ask = &ask
	}
	return t
}

// DueFromEstimate says whether the row's due date came from its plan's estimate, as far as the read took its plan.
func (row *listedTodo) DueFromEstimate() bool {
	return row.cachedPlan != nil && slices.ContainsFunc(row.cachedPlan.items, func(it PlanItem) bool { return it.todoID == row.ID && it.dueAuto })
}

func (row *listedTodo) needsPiecePrerequisites() bool {
	return row.PartOf != "" && !(row.Historical != nil && row.ClosedForGood())
}

// open says whether a read works out the row's waits and runs: it is not closed, or its start failed.
func (row *listedTodo) open() bool { return row.DoneAt == nil || row.StartError != "" }

// HistoricalRows are the cold rows of a list by id, with the runs their history kept.
func HistoricalRows(rows []ListedTodo) map[string]todobook.Todo {
	out := map[string]todobook.Todo{}
	for _, r := range rows {
		if r.Historical != nil {
			r.Agents = r.Historical.Agents
			out[r.ID] = r.Todo
		}
	}
	return out
}

func rowIDs(list []ListedTodo) []string {
	return projection.MapIDs(list, func(row ListedTodo) string { return row.ID })
}
