package assistantwire

import "time"

// WorkspacePendingDecision carries the exact round shown in a Task Workspace group.
type WorkspacePendingDecision struct {
	TaskID  TaskID          `json:"task_id"`
	AskID   TodoAskID       `json:"ask_id"`
	AskedAt time.Time       `json:"asked_at"`
	Ask     TodoDecisionAsk `json:"ask"`
}

type WorkspaceDecisionGroup struct {
	Key       string                     `json:"key"`
	CauseKind TodoDecisionCauseKind      `json:"cause_kind"`
	Label     string                     `json:"label"`
	URL       string                     `json:"url,omitempty"`
	Items     []WorkspacePendingDecision `json:"items"`
	Count     int                        `json:"count"`
}

type WorkspaceDecisionGroups struct {
	Groups       []WorkspaceDecisionGroup `json:"groups"`
	TotalPending int                      `json:"total_pending"`
}

// WorkspaceDecisionAnswer requires both the ID and the RFC3339 timestamp of the ask that the owner saw.
type WorkspaceDecisionAnswer struct {
	TaskID          TaskID    `json:"task_id"`
	ExpectedAskID   TodoAskID `json:"expected_ask_id"`
	ExpectedAskedAt string    `json:"expected_asked_at"`
	Option          string    `json:"option,omitempty"`
	Reply           string    `json:"reply,omitempty"`
}

type WorkspaceDecisionBatch struct {
	Items []WorkspaceDecisionAnswer `json:"items"`
}

type WorkspaceDecisionErrorCode string

const (
	WorkspaceDecisionFenceRequired WorkspaceDecisionErrorCode = "ask_fence_required"
	WorkspaceDecisionAskStale      WorkspaceDecisionErrorCode = "ask_stale"
)

type WorkspaceDecisionResult struct {
	TaskID TaskID                     `json:"task_id"`
	OK     bool                       `json:"ok"`
	Status int                        `json:"status,omitempty"`
	Code   WorkspaceDecisionErrorCode `json:"code,omitempty"`
	Error  string                     `json:"error,omitempty"`
}

type WorkspaceDecisionReceipt struct {
	Results   []WorkspaceDecisionResult `json:"results"`
	Succeeded int                       `json:"succeeded"`
	Failed    int                       `json:"failed"`
}
