package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/sentinel"
	"github.com/nwverse/persona/server/internal/proto"
)

// The sentinel recovery's side of the root package (internal/assistant/task/sentinel): the component and its Host.

// sentinelOf is the Service's sentinel recovery, made on first use: a Service a test builds as a literal has one too.
func sentinelOf(s *Service) *sentinel.Component {
	if c := s.supervise.sentinel.Load(); c != nil {
		return c
	}
	s.supervise.sentinel.CompareAndSwap(nil, sentinel.New(s.tasks.turns, &s.tasks.judging, sentinelHost{Base: s, s: s}))
	return s.supervise.sentinel.Load()
}

// sentinelHost is the sentinel recovery's Host: the Service it forwards to, held in a field (platform_host.go says why).
type sentinelHost struct {
	platform.Base
	s *Service
}

var _ sentinel.Host = sentinelHost{}

func (h sentinelHost) SentinelConfig(ctx context.Context) (enabled bool, maxNudges int) {
	cfg := h.s.settings(ctx)
	return cfg.SentinelRecovery == nil || *cfg.SentinelRecovery, sentinel.MaxNudges(cfg.SentinelRecoveryMaxNudges)
}

func (h sentinelHost) Stopping() bool { return h.s.stopping.Load() }

func (h sentinelHost) ReporterStopped(ctx context.Context, origin string) bool {
	return h.s.reporterStopped(ctx, origin)
}

func (h sentinelHost) ResumeStoppedTaskAgent(ctx context.Context, t todobook.Todo, target proto.Session, prompt, msgID string) (string, error) {
	return h.s.resumeStoppedTaskAgent(ctx, t, target, prompt, msgID)
}

func (h sentinelHost) EmitSignal(g supervisequeue.Signal) { h.s.signal(g) }
