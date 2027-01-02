package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func (s *Service) reviewNextStepAdvisory(ctx context.Context, parent todobook.Todo, note, reason, scope, followUpID string) string {
	texts := []string{note, reason}
	if a := todobook.LastAgent(parent); a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		answer := s.lastTurnAnswer(readCtx, a.MachineID, a.SessionID)
		cancel()
		if answer == "" {
			if c, ok := s.nodeSession(a.MachineID, a.SessionID); ok {
				answer = c.LastText
			}
		}
		texts = append(texts, answer)
	}
	recommendations := supervisepure.ReviewRecommendations(texts)
	if len(recommendations) == 0 {
		return ""
	}
	var openFollowUpTexts []string
	for _, t := range s.treeTodos() {
		if t.ID == parent.ID || t.DoneAt != nil || t.Cancelled() {
			continue
		}
		if t.ID != followUpID && t.ID != parent.PartOf && !gate.Linked(parent.ID, parent.PartOf, t.PartOf, t.After) {
			continue
		}
		covered := t.Title + "\n" + t.Notes
		if t.ID == followUpID {
			covered += "\n" + scope
		}
		openFollowUpTexts = append(openFollowUpTexts, covered)
	}
	return supervisepure.MissingNextStepAdvisory(recommendations, note, reason, openFollowUpTexts)
}
