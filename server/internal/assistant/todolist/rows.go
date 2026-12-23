package todolist

import (
	"slices"
	"time"
)

// The parts of a to-do's row as fields=list and a task's card in the list cut them (the assistant root's todoListRow and
// waitingCardRow).

// Keep brief presence for task classification and request time and words for grouping and quoting requests.
type RowBrief struct {
	Request *RowRequest `json:"request,omitempty"`
}

type RowRequest struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Checklist text is a lookup key. Keep it whole so distinct criteria still match their own states (#22450).
type RowCriterion struct {
	Criterion string        `json:"criterion"`
	State     string        `json:"state"`
	Artifacts []RowArtifact `json:"artifacts,omitempty"`
}

type RowArtifact struct {
	Stale bool `json:"stale"`
}

// Keep the progress status, step counter, activity time and one display line. Text also serves consumers that
// read only progress.text, so it carries the paraphrase when one is available.
type RowProgress struct {
	Kind  string    `json:"kind"`
	Step  int       `json:"step,omitempty"`
	Steps int       `json:"steps,omitempty"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// Keep the review time and verdict for row status and decision identity, summaries, and checklist results.
type RowReview struct {
	At      time.Time  `json:"at"`
	Verdict string     `json:"verdict"`
	Reason  string     `json:"reason,omitempty"`
	Note    string     `json:"note,omitempty"`
	Checks  []RowCheck `json:"checks,omitempty"`
}

type RowCheck struct {
	Criterion string `json:"criterion"`
	Met       bool   `json:"met"`
}

// Inbox links use the current worker's address and label. Current without a session still supersedes older workers.
type RowWorker struct {
	Current bool   `json:"current"`
	Machine string `json:"machine,omitempty"`
	Session string `json:"session_id,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

// CarryChecks is what a legacy checklist still needs of the reviews a row leaves out: it reads the last check for each
// criterion across all reviews (#22450). checks are every review's, oldest first; those of the last one and of kept
// stay with their own review.
func CarryChecks(checks [][]RowCheck, kept int) []RowCheck {
	last := len(checks) - 1
	seen := make(map[string]bool)
	var carried []RowCheck
	for i := last; i >= 0; i-- {
		for j := len(checks[i]) - 1; j >= 0; j-- {
			c := checks[i][j]
			if seen[c.Criterion] {
				continue
			}
			seen[c.Criterion] = true
			if i != last && i != kept {
				carried = append(carried, c)
			}
		}
	}
	slices.Reverse(carried)
	return carried
}
