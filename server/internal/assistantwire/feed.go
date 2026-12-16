package assistantwire

import (
	"encoding/json"
	"fmt"
	"time"
)

// FeedItem is one item the hub inserted into an assistant conversation. Clients merge it with the transcript by At.
type FeedItem struct {
	ID           string    `json:"id"`
	Conversation string    `json:"conversation"`
	At           time.Time `json:"at"`
	Kind         string    `json:"kind"`
	Ref          string    `json:"ref,omitempty"`
	// TodoWriteSeq is the to-do write high-water mark when this task or plan item was published; older hubs omit it.
	TodoWriteSeq uint64          `json:"todo_write_seq,omitempty"`
	Body         json.RawMessage `json:"body,omitempty"`
}

// FeedView identifies a live view card. Ref is the view ID.
const FeedView = "view"

// FeedNotice is the kind of a line the hub writes into a conversation. Its ref is the to-do id for a task notice, and
// its body is a FeedNoticeBody. The web reads it in web/src/lib/feed.ts (feedNotice).
const FeedNotice = "notice"

// FeedNoticeBody is a notice's body.
type FeedNoticeBody struct {
	Text string `json:"text"`
}

// FeedReportBody is the payload of a supervisor's task report.
type FeedReportBody struct {
	Kind     string   `json:"kind"`
	Text     string   `json:"text"`
	Evidence []string `json:"evidence,omitempty"`
	Step     int      `json:"step,omitempty"`
	Steps    int      `json:"steps,omitempty"`
	// Later marks a question deferred without waking the supervisor.
	Later bool `json:"later,omitempty"`
}

// WorkerReportFields is the content and runtime request shared by worker reports.
type WorkerReportFields struct {
	Kind        WorkerReportKind    `json:"kind"`
	Text        string              `json:"text"`
	Evidence    []string            `json:"evidence"`
	Step        int                 `json:"step"`
	Steps       int                 `json:"steps"`
	Urgent      WorkerReportUrgency `json:"urgent"`
	Phase       *TaskPhase          `json:"phase"`
	Wait        *TaskWaitState      `json:"wait_state"`
	PR          string              `json:"delivery_pr"`
	Head        string              `json:"head"`
	ArtifactRef string              `json:"artifact_ref"`
	Verdict     string              `json:"verdict"`
}

// WorkerReportKind is the action requested by a worker report.
type WorkerReportKind string

const (
	WorkerReportUnknown  WorkerReportKind = "unknown"
	WorkerReportProgress WorkerReportKind = "progress"
	WorkerReportQuestion WorkerReportKind = "question"
	WorkerReportBlocked  WorkerReportKind = "blocked"
	WorkerReportDone     WorkerReportKind = "done"
)

func (k WorkerReportKind) Valid() bool {
	switch k {
	case WorkerReportProgress, WorkerReportQuestion, WorkerReportBlocked, WorkerReportDone:
		return true
	}
	return false
}

func (k *WorkerReportKind) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil // Match the original string field's handling of null.
	}
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*k = WorkerReportKind(raw)
	if !k.Valid() {
		*k = WorkerReportUnknown
	}
	return nil
}

// WorkerReportUrgency preserves the optional urgency override for worker questions.
type WorkerReportUrgency uint8

const (
	WorkerReportUrgencyDefault WorkerReportUrgency = iota
	WorkerReportUrgencyNow
	WorkerReportUrgencyLater
)

func (u *WorkerReportUrgency) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "null":
		*u = WorkerReportUrgencyDefault
	case "true":
		*u = WorkerReportUrgencyNow
	case "false":
		*u = WorkerReportUrgencyLater
	default:
		var legacy bool
		return json.Unmarshal(data, &legacy) // Keep the original field's JSON type error.
	}
	return nil
}

func (u WorkerReportUrgency) MarshalJSON() ([]byte, error) {
	switch u {
	case WorkerReportUrgencyDefault:
		return []byte("null"), nil
	case WorkerReportUrgencyNow:
		return []byte("true"), nil
	case WorkerReportUrgencyLater:
		return []byte("false"), nil
	default:
		return nil, fmt.Errorf("invalid worker report urgency %d", u)
	}
}

// FeedAnsweredBody is the body of a line of kind "answered", the conversation's record of a task's card the user dealt
// with (internal/assistant/cardanswer.FeedBody writes it): a line for the collapsed row, and every question with its
// answer in full for when the row is opened (#1231). Question and Answer stay one clipped line each: older apps draw
// only them, and older records have nothing else.
type FeedAnsweredBody struct {
	Question string             `json:"question"`
	Answer   string             `json:"answer"`
	Items    []FeedAnsweredItem `json:"items,omitempty"`
	// By is "assistant" when the assistant answered for the user (internal/assistant/delegate.go), with Reason; Answer
	// says so too, for the apps that draw only it.
	By     string `json:"by,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// FeedAnsweredItem is one question of a card and what the user answered, newlines kept. Answer is empty when there is
// nothing to say beyond the summary (a dismissed card's questions say "ignored" themselves).
type FeedAnsweredItem struct {
	Question string `json:"question"`
	Answer   string `json:"answer,omitempty"`
}

// FeedEventType identifies a conversation feed broadcast.
type FeedEventType string

const FeedItemChanged FeedEventType = "assistant_feed"

// FeedEvent carries an inserted or updated item to the clients watching a conversation.
type FeedEvent struct {
	Conversation string        `json:"conversation"`
	Item         FeedItem      `json:"item"`
	Type         FeedEventType `json:"type"`
}

// TaskCard is a stable rendering slot for a task's plan, progress and completion.
// The feed remains an immutable audit log. These are upserts for the events in
// this response, not a replacement list; an empty page never deletes a card.
type TaskCard struct {
	ID        string    `json:"id"`
	TodoID    string    `json:"todo_id,omitempty"`
	PlanID    string    `json:"plan_id,omitempty"`
	Index     *int      `json:"index,omitempty"`
	At        time.Time `json:"at"`
	UpdatedAt time.Time `json:"updated_at"`
	State     string    `json:"state"`
	// Reason is why the card is in its current state when the hub knows: an admission-gate queue's waiting reason.
	// Clients that do not render it yet simply ignore the field.
	Reason    string `json:"reason,omitempty"`
	ReceiptID string `json:"receipt_id,omitempty"`
	ReportID  string `json:"report_id,omitempty"`
}
