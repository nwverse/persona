package tuisubmit

import (
	"context"
	"errors"
	"time"
)

// CompactWait bounds a local command, including submission and upstream retries.
const CompactWait = 15 * time.Minute

var errCompactTimeout = errors.New("compaction timed out")

type compactWait struct {
	ready   chan struct{}
	command bool // only the serial translator reads or writes this
}

// A gateway error or an unrelated turn ending during a retry is not the
// result of the local command. Without a boundary, require its command row.
func (t *Translator) finishCompact(boundary bool) {
	w := t.compact.Load()
	if w != nil && (boundary || w.command) && t.compact.CompareAndSwap(w, nil) {
		close(w.ready)
	}
}

// OnCompactTimeout lets the bridge interrupt a stuck command before typing again.
func (s *Submitter) OnCompactTimeout(expire func(context.Context)) *Submitter {
	s.expire = expire
	return s
}

// Keep the serial writer behind the command even when the box cleared.
// Register before typing so a fast boundary cannot race the confirmation.
// An untracked maintenance command never owns the messages behind it.
func (s *Submitter) compact(ctx context.Context, text string, inputs <-chan []byte, queued *[][]byte) error {
	w := &compactWait{ready: make(chan struct{})}
	s.tr.compact.Store(w)
	defer s.tr.compact.CompareAndSwap(w, nil)
	wait, cancel := context.WithTimeout(ctx, CompactWait)
	defer cancel()
	err := s.typeText(wait, text)
	if err != nil && !errors.Is(err, errMismatch) && !errors.Is(err, errUnreadable) && wait.Err() == nil {
		if !s.tr.compact.CompareAndSwap(w, nil) {
			return nil
		}
		return s.compactFailed(ctx, err)
	}
	for {
		select {
		case <-w.ready:
			return nil // the translator reports the actual outcome
		case <-wait.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !s.tr.compact.CompareAndSwap(w, nil) {
				return nil
			}
			if err := s.compactFailed(ctx, errCompactTimeout); err != nil {
				return err
			}
			if s.expire != nil {
				s.expire(ctx)
			}
			return nil
		case line, ok := <-inputs:
			if !ok {
				inputs = nil
				continue
			}
			*queued = append(*queued, line)
		}
	}
}

func (s *Submitter) compactFailed(ctx context.Context, err error) error {
	if ctx.Err() != nil || s.undelivered == nil {
		return err
	}
	s.undelivered(err, 1)
	return nil
}
