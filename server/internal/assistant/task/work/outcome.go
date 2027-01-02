package work

import (
	"strings"
	"time"
)

// outcomeKeep is how long a completion key is remembered as recorded (the store has it after).
const outcomeKeep = 6 * time.Hour

// outcomeKey names one completion of a todo: the decisions it writes carry it (their source_message), so a
// completion is recorded once, and a later one (reopened, done again) gets its own.
func outcomeKey(todoID string, doneAt time.Time) string {
	return "outcome:" + todoID + ":" + doneAt.UTC().Format(time.RFC3339Nano)
}

// ClaimOutcome records the completion key for todo at doneAt unless it was already claimed within the retention
// window. Expired entries are pruned first; now is the injected clock.
func (s *State) ClaimOutcome(id string, doneAt, now time.Time) bool {
	key := outcomeKey(id, doneAt)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outcomes == nil {
		s.outcomes = map[string]time.Time{}
	}
	for k, at := range s.outcomes {
		if now.Sub(at) > outcomeKeep {
			delete(s.outcomes, k)
		}
	}
	if _, ok := s.outcomes[key]; ok {
		return false
	}
	s.outcomes[key] = now
	return true
}

// OutcomeKey names the outcome marker written into a completion decision.
func OutcomeKey(todoID string, doneAt time.Time) string { return outcomeKey(todoID, doneAt) }

// HasOutcome reports whether an outcome key is retained for id.
func (s *State) HasOutcome(id string) bool {
	prefix := "outcome:" + id + ":"
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.outcomes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}
