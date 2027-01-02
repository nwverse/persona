package kb

import (
	"context"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// A scan keeps its ID snapshot and next unread position across short phases.
// New IDs join the next cycle; every ID in this cycle gets a turn, including
// when listing consumes the first budget or the prefix contains no due work.
type candidateCursor struct {
	mu      sync.Mutex
	ids     []string
	next    int
	epoch   uint64
	started bool
}

func scanCandidatePage[T any](ctx context.Context, s *Store, kind string, cursor *candidateCursor, read func(context.Context, string) (*T, bool, error)) ([]*T, []string, error) {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	var out []*T
	var ids []string
	err := heavydisk.Scan(ctx, func(scan context.Context) error {
		epoch := s.purgeEpoch.Load()
		if !cursor.started || cursor.epoch != epoch {
			listed, err := s.entityIDs(kind)
			if err != nil {
				return err
			}
			cursor.ids = append([]string(nil), listed...)
			cursor.next, cursor.epoch, cursor.started = 0, epoch, true
		}
		ids = cursor.ids
		for cursor.next < len(cursor.ids) {
			if err := scan.Err(); err != nil {
				return err
			}
			v, ok, err := read(scan, cursor.ids[cursor.next])
			cursor.next++
			if ok {
				out = append(out, v)
			}
			if err != nil {
				return err
			}
		}
		cursor.ids, cursor.next, cursor.started = nil, 0, false
		return nil
	})
	return out, ids, err
}

// Only an expired child phase permits partial work. Caller cancellation, host
// contention and other failures still stop before models or publication.
func usableCandidatePage(ctx context.Context, err error, count int) bool {
	return err == nil || count > 0 && ctx.Err() == nil && errors.Is(err, heavydisk.ErrPhase) && errors.Is(err, context.DeadlineExceeded)
}

func (e *Engine) scanProjects(ctx context.Context, cursor *candidateCursor) ([]*Project, []string, error) {
	return scanCandidatePage(ctx, e.Store, KindProject, cursor, func(_ context.Context, id string) (*Project, bool, error) {
		p, ok := e.Store.Project(id)
		return p, ok, nil
	})
}
