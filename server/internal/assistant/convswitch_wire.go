package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The root's side of the conversation switch book (conversations_switch.go): what the book asks of the rest of the
// assistant, each as the one value or step it needs.

// switchMachineID is the assistant's own machine, where a switch looks for a conversation no machine was named for.
func (s *Service) switchMachineID(ctx context.Context) string { return s.settings(ctx).MachineID }

// switchExecutionNow is what a conversation runs on now (conversationExecutionNow).
func (s *Service) switchExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) models.ConversationExecution {
	return conversationExecutionNow(machine, row, c)
}

// switchRefusal is the logical switch's refusal with code (logicalRefusal), which the apps and tools read as the
// switch's own.
func (s *Service) switchRefusal(ctx context.Context, code string) error {
	return logicalRefusal(ctx, code)
}

// switchLinkDown says whether err is the hub saying the conversation's machine is offline or its node link closed: a
// switch the usage-limit fallback's automatic return could not start then is tried again on a later pass.
func (s *Service) switchLinkDown(err error) bool {
	linkErr := busError(err)
	return errors.Is(linkErr, apierr.ErrOffline) || errors.Is(linkErr, rpc.ErrClosed)
}

// switchFallbacksLocked moves the root's automatic batches on after the book ran their items, with the book held:
// the usage-limit fallbacks (limit_fallback.go), the cross-machine failovers (machine_fallback.go) and the idle
// fresh_segment rotations (auto_fresh_segment.go), each in turn. It says whether state changed.
func (s *Service) switchFallbacksLocked(ctx context.Context, state *conversationSwitchState, now time.Time) bool {
	changed := s.limitFallbacksLocked(ctx, state, now)
	if s.machineFallbacksLocked(ctx, state, now) {
		changed = true
	}
	if s.autoFreshSegmentsLocked(state, now) {
		changed = true
	}
	return changed
}
