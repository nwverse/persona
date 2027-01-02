package heavydisk

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// PhaseTimeout is the cooperative budget for a disk scan or local commit.
// File operations already in the kernel must finish before release; a timer must
// never unlock underneath a writer. Scans check cancellation between files.
const PhaseTimeout = 5 * time.Second

// ErrPhase marks disk admission failures separately from model failures.
var ErrPhase = errors.New("disk phase admission deferred")

type phaseKey struct{}

// WithPhases ends admission's hold and carries only the lock to disk phases.
// Remote work on the returned context owns no disk lock and keeps the caller's
// cancellation and deadline. A nil admission preserves unlocked fallback.
func WithPhases(ctx context.Context, admission *Session) context.Context {
	if admission == nil {
		return ctx
	}
	admission.End()
	return context.WithValue(ctx, phaseKey{}, admission.l)
}

// BeginPhase takes one nonwaiting, bounded disk claim. Call end before invoking
// observers or remote callbacks. A busy host defers publication without writing.
func BeginPhase(ctx context.Context) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrPhase, err)
	}
	// Deadline callbacks can lag behind their clock, including unlocked fallback.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return nil, nil, fmt.Errorf("%w: %w", ErrPhase, context.DeadlineExceeded)
	}
	l, _ := ctx.Value(phaseKey{}).(*Lock)
	if l == nil {
		return ctx, func() {}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, PhaseTimeout)
	if err := ctx.Err(); err != nil {
		cancel()
		return nil, nil, fmt.Errorf("%w: %w", ErrPhase, err)
	}
	s, err := l.Begin(ctx)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("%w: %w", ErrPhase, err)
	}
	return WithSession(ctx, s), func() { s.End(); cancel() }, nil
}

// Scan releases its claim on success, cancellation, error and panic. Partial
// scans are never treated as complete, even when a callback forgets ctx.Err.
func Scan(ctx context.Context, read func(context.Context) error) error {
	ctx, end, err := BeginPhase(ctx)
	if err != nil {
		return err
	}
	defer end()
	err = read(ctx)
	if phaseErr := ctx.Err(); phaseErr != nil {
		err = errors.Join(err, phaseErr)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrPhase, err)
	}
	return err
}
