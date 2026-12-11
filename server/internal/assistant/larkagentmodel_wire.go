package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of an existing Lark /agent conversation following its purpose's model
// (models_lark_agent_existing.go): the two origin reads it asks for, which read the origin book under its lock
// (origins.go), and the narrow answers it takes of the logical switch (logical_switch.go).

// larkAgentChannelOrigin distinguishes the unified larkx channel's ordinary origin from the older explicit
// lark_agent origin, whose existing follow-the-purpose behavior must stay active even with an empty override.
func (s *Service) larkAgentChannelOrigin(ctx context.Context, machine, sid string) bool {
	origin, ref, _, _, ok, err := s.conversationOriginOf(ctx, machine, sid)
	return err == nil && ok && origin == OriginChannel && ref == "larkx"
}

func (s *Service) larkAgentConversation(ctx context.Context, machine, sid string) bool {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[sid]
	if o == nil || o.MachineID != "" && o.MachineID != machine {
		return false
	}
	// The unified larkx channel keeps its ordinary origin "channel" and records the channel id as ref. Accept both
	// it and the older explicit lark_agent origin, including conversations started before this purpose was wired.
	return o.Origin == OriginLarkAgent || o.Origin == OriginChannel && o.Ref == "larkx"
}

// larkAgentLogicalEngine is the execution identity the node resolves for launcher on machine (logicalTarget); ok when
// the launcher is registered there and prepares a segment.
func (s *Service) larkAgentLogicalEngine(ctx context.Context, machine, launcher string) (string, bool, error) {
	target, err := s.logicalTarget(ctx, machine, launcher)
	if err != nil {
		return "", false, err
	}
	return target.Engine, target.Registered && target.Prepare, nil
}

// larkAgentExecutionNow is what a conversation runs on now (conversationExecutionNow).
func (s *Service) larkAgentExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) models.ConversationExecution {
	return conversationExecutionNow(machine, row, c)
}

// larkAgentEngineAgent is the agent a session row runs (sessionEngineAgent).
func (s *Service) larkAgentEngineAgent(row proto.Session) string { return sessionEngineAgent(row) }
