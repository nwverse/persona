package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The idle fresh_segment rotation's side of the root package: the policy it runs under, read from the owner's saved
// settings and the manager's own config (auto_fresh_segment_settings.go, ownconfig.go), and the narrow reads the
// rotation (auto_fresh_segment.go) asks of the rest of the root.

func readAutoFreshSegmentConfig(file string) (segmentrotate.Config, error) {
	if file == "" {
		return segmentrotate.Config{}, nil
	}
	c, err := readOwnConfig(file)
	if err != nil {
		return segmentrotate.Config{}, err
	}
	if c.Assistant == nil || c.Assistant.AutoFreshSegment == nil {
		return segmentrotate.Config{}, nil
	}
	return *c.Assistant.AutoFreshSegment, nil
}

func (s *Service) autoFreshSegmentPolicy() segmentrotate.Policy {
	book := s.convswitch().Rotations()
	if override, ok := book.OverridePolicy(); ok {
		return override
	}
	v, ok := s.savedSettings(s.runCtx())
	if !ok {
		return segmentrotate.Policy{}
	}
	policy, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	if err != nil {
		if book.NoteConfigWarning(err.Error()) {
			s.logf("assistant: auto_fresh_segment disabled due to invalid config: %v", err)
		}
		return segmentrotate.Policy{}
	}
	book.NoteConfigWarning("")
	return policy
}

// autoFreshRolesNow is the owner's settings as the rotation reads them: the main conversation, the machine its route
// runs on, and the direction leaders.
func (s *Service) autoFreshRolesNow(ctx context.Context) autoFreshRoles {
	cfg := s.settings(ctx)
	return newAutoFreshRoles(cfg.Main, cfg.mainRouteMachine(), cfg.Leaders)
}

// autoFreshTargetMachine is the machine conversation sid runs on (directionMachine), or "" when sid is an outside
// direction's or one that has ended, which the rotation leaves alone.
func (s *Service) autoFreshTargetMachine(ctx context.Context, sid string) string {
	if d := s.directionOf(sid); d != nil && (d.Outside != nil || d.EndedAt != nil) {
		return ""
	}
	return s.directionMachineNow(ctx, sid)
}

// autoFreshRotates says whether the owner's settings, with the manager's config, rotate conversation sid on machine.
func (s *Service) autoFreshRotates(ctx context.Context, machine, sid string) bool {
	v := s.settings(ctx)
	policy, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	return err == nil && policy.Enabled() && policy.AllowsSession(sid, isMainSession(v, machine, sid), slices.Contains(v.Leaders, sid))
}

// autoFreshMainCompact is the main conversation's automatic compaction book (main_auto_compact.go).
func (s *Service) autoFreshMainCompact() *maincompact.Book { return &s.mainAutoCompact }

// autoFreshHistoryTimeout is the root's historyTimeout now (tests shorten it).
func (s *Service) autoFreshHistoryTimeout() time.Duration { return historyTimeout }

// autoFreshExecutionNow is what a conversation runs on now (conversationExecutionNow, logical_switch.go).
func (s *Service) autoFreshExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) models.ConversationExecution {
	return conversationExecutionNow(machine, row, c)
}
