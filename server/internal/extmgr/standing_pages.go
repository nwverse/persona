package extmgr

import (
	"context"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func (h *Manager) StandingProjects() ([]string, bool) {
	return h.memoryService().StandingProjects()
}

func (h *Manager) MaintainStanding(ctx context.Context, consumer kbwire.EventConsumer, evidence map[string][]string) error {
	return h.memoryService().MaintainStanding(ctx, consumer, evidence)
}
