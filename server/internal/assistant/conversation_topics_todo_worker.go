package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
)

// The topic worker's read of a linked to-do's journey (the to-do clusters' files), which the briefing port reads too.
// It stays in the root beside the state it reads.

func conversationTopicJourneyReader(s *Service) topicprogress.JourneyReader {
	return func(ctx context.Context, todoID string) (topicprogress.JourneyInput, error) {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return topicprogress.JourneyInput{}, err
		}
		todo, ok := s.todoNow(todoID)
		if !ok {
			return topicprogress.JourneyInput{}, errors.New("linked to-do not found")
		}
		return s.todoJourneyInput(ctx, todo, true, false)
	}
}
