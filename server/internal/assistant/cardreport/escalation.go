package cardreport

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// EscalateArgs is what ask_escalate is called with, checked and trimmed (ParseEscalation).
type EscalateArgs = escalateArgs
type escalateArgs struct {
	// RawTodoID is todo_id as the model wrote it: the unknown-task error names it so, with its spaces.
	RawTodoID                 string
	TodoID, InteractionID     string
	Reason, Recommend         string
	PriorDecision, NewContext string
	Links                     []Link
	WhyOwner                  string
	P0                        bool
}

// ParseEscalation checks exactly one of todo_id and interaction_id, a known why_owner and a reason; the judgment evaluation reads calls with it too.
func ParseEscalation(args json.RawMessage, whyOwners []string) (EscalateArgs, error) {
	var a struct {
		Link          string `json:"link"`
		Links         []Link `json:"links"`
		TodoID        string `json:"todo_id"`
		InteractionID string `json:"interaction_id"`
		Reason        string `json:"reason"`
		Recommend     string `json:"recommend"`
		PriorDecision string `json:"prior_decision"`
		NewContext    string `json:"new_context"`
		WhyOwner      string `json:"why_owner"`
		P0            bool   `json:"p0"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return EscalateArgs{}, fmt.Errorf("arguments: %w", err)
	}
	todoID, interactionID := strings.TrimSpace(a.TodoID), strings.TrimSpace(a.InteractionID)
	if (todoID == "") == (interactionID == "") {
		return EscalateArgs{}, errors.New("provide exactly one of todo_id and interaction_id")
	}
	a.WhyOwner = strings.TrimSpace(a.WhyOwner)
	if a.WhyOwner != "" && !slices.Contains(whyOwners, a.WhyOwner) {
		return EscalateArgs{}, fmt.Errorf("why_owner is one of %s", strings.Join(whyOwners, ", "))
	}
	const escalateReasonMaxRunes = 600
	reason, recommend := textfmt.Clip(decisionformat.Clean(a.Reason), escalateReasonMaxRunes), textfmt.Clip(textfmt.OneLine(a.Recommend), 120)
	priorDecision := textfmt.Clip(decisionformat.Clean(a.PriorDecision), 1000)
	newContext := textfmt.Clip(decisionformat.Clean(a.NewContext), 1000)
	if reason == "" {
		return EscalateArgs{}, errors.New("reason is required: in a sentence, what the user is to decide")
	}
	links, linkErr := HTTPOnly(a.Link, a.Links)
	if linkErr != nil {
		return EscalateArgs{}, linkErr
	}
	return EscalateArgs{
		RawTodoID: a.TodoID, TodoID: todoID, InteractionID: interactionID, Reason: reason, Recommend: recommend, PriorDecision: priorDecision, NewContext: newContext, Links: links, WhyOwner: a.WhyOwner, P0: a.P0}, nil
}
