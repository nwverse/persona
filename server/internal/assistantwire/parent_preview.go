package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

type ParentEvidence struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

type ParentCandidate struct {
	TodoID          wireids.TodoID   `json:"todo_id"`
	Title           string           `json:"title"`
	SuggestedPartOf wireids.TodoID   `json:"suggested_part_of"`
	Evidence        []ParentEvidence `json:"evidence"`
}

type ParentPreview struct {
	TaskNumber       int               `json:"task_number"`
	PartOf           wireids.TodoID    `json:"part_of,omitempty"`
	ConfirmParent    bool              `json:"confirm_parent"`
	ParentCandidates []ParentCandidate `json:"parent_candidates,omitempty"`
}
