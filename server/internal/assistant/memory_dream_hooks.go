package assistant

import "context"

// The memory dreaming's test hooks: what only the root's integration tests take of it, since they run it through the
// whole Service. Production code calls none of them.

const (
	// dreamStyleCheckpointKey is the setting the style pass keeps its checkpoint and watermarks under.
	dreamStyleCheckpointKey = memoryDreamStyleKey
	// dreamStyleMaxEntities is how many entities one style pass proposes a style for at most.
	dreamStyleMaxEntities = memoryDreamStyleMaxEntities
)

// dreamPreferencesNow runs one preferences pass over the main conversation, as the loop's tick does.
func (s *Service) dreamPreferencesNow(ctx context.Context) { s.memoryDream(ctx) }

// dreamStyleNow runs one style pass over the owner's edited sends, as the loop's tick does.
func (s *Service) dreamStyleNow(ctx context.Context) { s.memoryDreamStyle(ctx) }

// dreamTickNow runs one tick of the loop: the recovery, then the two passes.
func (s *Service) dreamTickNow(ctx context.Context) { s.memoryDreamTick(ctx) }

// recoverDreamRunsNow settles the runs a restart or a lost reply left open, as the loop does.
func (s *Service) recoverDreamRunsNow(ctx context.Context) { s.recoverMemoryDreamRuns(ctx) }

// prepareDreamChangeNow records change as run's intent before it is applied, as an approval does.
func (s *Service) prepareDreamChangeNow(ctx context.Context, run memoryDreamRun, change memoryDreamChange) error {
	return s.prepareMemoryDreamChange(ctx, run, change)
}
