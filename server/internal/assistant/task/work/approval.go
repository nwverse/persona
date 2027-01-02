package work

import (
	"context"
	"fmt"
	"time"
)

// DeclineCompletion records that the owner declined the completion of id while it is still open. The acceptance
// turn itself is held by the root before calling; only C, the book re-read and the ledger decline write happen here.
// A missing or already closed todo is a no-op with a nil error; a ledger failure keeps the original error text.
func (s *State) DeclineCompletion(ctx context.Context, id string, at time.Time) error {
	s.completionMu.Lock()
	defer s.completionMu.Unlock()
	if s.rows() == nil {
		return nil
	}
	cur, ok := s.rows().Now(id)
	if !ok || cur.DoneAt != nil {
		return nil
	}
	if err := s.cfg.ledger.RecordCloseDecline(ctx, id, at); err != nil {
		return fmt.Errorf("the user declined and nothing changed, but the decline could not be saved: %w", err)
	}
	return nil
}
