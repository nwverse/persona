package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The readiness's test hooks: what only the integration tests take of the readiness, because they run it through the
// whole Service. They move with the readiness as its hooks.go.

// The setting the record is kept in, the node's self-check the fake hub answers, and what readinessLauncher says of
// a launcher the machine's list has or cannot read.
const (
	readinessRecordKey           = readinessKey
	readinessNodeDoctor          = deviceNodeDoctor
	readinessLauncherThere       = launcherThere
	readinessLauncherUnknownHere = launcherUnknownHere
)

// readinessClaudeRetryWait is how soon a self-check or a sign-in status that said nothing is asked again, which the
// tests shorten.
func readinessClaudeRetryWait() *time.Duration { return &readinessClaudeRetry }

// readinessProbeReuseWindow is how long a probe's result answers a probe asked for again, which the tests shorten.
func readinessProbeReuseWindow() *time.Duration { return &readinessProbeReuse }

// readinessFindLauncher is readinessLauncher: the agent launcher starts on machine and whether it is there.
func (s *Service) readinessFindLauncher(ctx context.Context, machine, launcher string) (string, int) {
	return s.readinessLauncher(ctx, machine, launcher)
}

// readinessProbeNow runs the one-word check of the main conversation's next turn on machine (readinessProbe).
func (s *Service) readinessProbeNow(ctx context.Context, machine, conversation string) *proto.LauncherCheck {
	return s.readinessProbe(ctx, machine, conversation)
}

// readinessTurnTarget is the launcher, model and effort the probe of conversation's next turn on machine checks
// (readinessProbeTarget).
func (s *Service) readinessTurnTarget(ctx context.Context, machine, conversation string) (launcher, model, effort string, err error) {
	t, err := s.readinessProbeTarget(ctx, machine, conversation)
	return t.launcher, t.model, t.effort, err
}

// readinessReplyCounts says sess's reply counts as the model step's evidence for binding, with no success kept
// before it (readinessReplySucceeded).
func (s *Service) readinessReplyCounts(ctx context.Context, machine, launcher string, sess proto.Session,
	binding ModelBinding, fingerprint string) bool {
	return s.readinessReplySucceeded(ctx, machine, launcher, sess, binding, fingerprint, nil)
}

// readinessStepFor is the step id in state with code's words in lang and its action (readinessStep).
func (s *Service) readinessStepFor(lang i18n.Lang, id, state, code, machine, launcher, action string) ReadinessStep {
	return s.readinessStep(lang, id, state, code, machine, launcher, action)
}

// forgetReadinessRecord forgets the record read from the settings, as a manager that could not read it has none.
func (s *Service) forgetReadinessRecord() {
	s.ready.mu.Lock()
	s.ready.loaded, s.ready.rec = false, readinessRecord{}
	s.ready.mu.Unlock()
}

// readinessAuthAsks is how many sign-in status questions are on their way.
func (s *Service) readinessAuthAsks() int {
	s.ready.mu.Lock()
	defer s.ready.mu.Unlock()
	return len(s.ready.authIn)
}
