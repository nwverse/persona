package program

import (
	"context"
	"slices"
	"time"
)

const intakeTTL = 10 * time.Minute

type intakeEntry struct {
	ready   chan struct{}
	boxes   []string
	expires time.Time
}

// Share one LIST per account. Removing the entry during a refresh also
// detaches any pending result, so it cannot repopulate the cache.
func (s *Service) IntakeMailboxes(ctx context.Context, accountID string) ([]string, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if e := s.intake[accountID]; e != nil {
			if ready := e.ready; ready != nil {
				s.mu.Unlock()
				select {
				case <-ready:
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if s.now().Before(e.expires) {
				s.mu.Unlock()
				return slices.Clone(e.boxes), nil
			}
		}
		if s.intake == nil {
			s.intake = make(map[string]*intakeEntry)
		}
		e := &intakeEntry{ready: make(chan struct{})}
		s.intake[accountID] = e
		s.mu.Unlock()

		boxes, err := s.imap().IntakeMailboxes(ctx, accountID)
		s.mu.Lock()
		close(e.ready)
		e.ready = nil
		if err == nil {
			e.boxes = slices.Clone(boxes)
			e.expires = s.now().Add(intakeTTL)
		} else if s.intake[accountID] == e {
			delete(s.intake, accountID)
		}
		s.mu.Unlock()
		return boxes, hostError(err)
	}
}
