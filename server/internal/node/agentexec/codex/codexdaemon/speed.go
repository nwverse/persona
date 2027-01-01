package codexdaemon

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Registry) SpeedRow(s *proto.Session) {
	c, thread, ok := n.EffortThread(s.SessionID)
	if !ok {
		return
	}
	model := n.ModelNow(s.SessionID, c, thread, s.Model)
	c.mu.Lock()
	tiers := c.models[model].Tiers
	unmanaged := c.unmanaged
	c.mu.Unlock()
	n.codexPermissionRow(s, thread, unmanaged)
	if thread.serviceTier != "" {
		s.ServiceTier = thread.serviceTier
	}
	s.ServiceTiers = codex.SpeedChoices(tiers)
}

func (n *Registry) SetSpeed(ctx context.Context, id, tier string, c *Remote, thread Thread, rollout string) error {
	model := n.ModelNow(id, c, thread, rollout)
	c.mu.Lock()
	tiers := c.models[model].Tiers
	c.mu.Unlock()
	native := codex.NativeSpeed(tiers, tier)
	if native == "" {
		return codexdesktop.Refusal("session_speed_unsupported", "This model does not advertise the requested speed.")
	}
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := c.wire.Call(call, "thread/settings/update", map[string]string{"threadId": thread.id, "serviceTier": native}, nil); err != nil {
		return fmt.Errorf("couldn't change Codex speed: %w", err)
	}
	c.mu.Lock()
	if current, exists := c.threads[thread.id]; exists {
		// A native settings notification received during the RPC is newer.
		if current.serviceTierRevision == thread.serviceTierRevision {
			current.serviceTier = tier
			current.serviceTierRevision++
		}
		current.revision++
		c.threads[thread.id] = current
	}
	c.mu.Unlock()
	n.Notify()
	return nil
}
