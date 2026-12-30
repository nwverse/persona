package prompts

import "time"

// TaskInboxEvent is one Inbox note dispatched to a task's Agent whose turn outcome the turn ledger tracks.
type TaskInboxEvent struct {
	ID      string         `json:"id"`
	Key     string         `json:"key"`
	Todo    string         `json:"todo"`
	Machine string         `json:"machine"`
	Session string         `json:"session"`
	Prompt  string         `json:"prompt"`
	Inbox   SuperviseInbox `json:"inbox"`
	Retried bool           `json:"retried,omitempty"`
	Turn    string         `json:"turn,omitempty"`
	Failure string         `json:"failure,omitempty"`
	RetryAt time.Time      `json:"retry_at,omitzero"`
}
