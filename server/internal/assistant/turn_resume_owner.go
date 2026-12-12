package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// turnExecutionConfigStore saves the execution identity captured at the first
// owner send. The optional assertion keeps lightweight test stores independent
// of the full logical-switch interface.
type turnExecutionConfigStore interface {
	SetConversationPick(context.Context, string, string, int64, db.ConversationPick) error
	SetConversationSegmentModes(context.Context, string, string, int64, string, *string, *string, *string) error
}

// recordOwnerTurnRecovery vouches for one authenticated owner input. Ordinary
// conversations have historically had no logical row until a switch or clear;
// adopting them here is what makes the durable turn ledger reachable. Failures
// are recovery-coverage gaps, never reasons to block the owner's message.
func (s *Service) recordOwnerTurnRecovery(ctx context.Context, machine, physicalSession, input, finalText string, params map[string]any) {
	ledger := s.turnLedger()
	st, ok := s.store().(logicalConversationStore)
	if ledger == nil || !ok || input == "" {
		return
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, physicalSession)
	if err != nil {
		s.logf("turn recovery %s: resolve logical conversation: %v", short(physicalSession), err)
		return
	}
	if c == nil {
		row, known := s.historySession(ctx, machine, physicalSession)
		if !known {
			// The main chat's durable route can precede the node's fleet update for an empty start.
			cfg := s.settings(ctx)
			if physicalSession == cfg.Main && s.physicalSameMachine(machine, cfg.mainRouteMachine()) {
				launcher := cmp.Or(turnParam(params, "launcher"), cfg.Launcher, "claude")
				agent := s.models().LauncherAgent(models.WithUnhidden(ctx, launcher), machine, launcher)
				if agent == "claude" {
					row, known = proto.Session{Assistant: true, Agent: agent, Launcher: launcher}, true
				}
			}
		}
		if !known || !s.isAssistantRow(row) ||
			proto.AssistantExecutionIdentity(sessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher) != "claude" {
			return
		}
		c, err = s.adoptLogicalSwitchSource(ctx, st, machine, physicalSession, row, true, false)
		if err != nil {
			s.logf("turn recovery %s: adopt ordinary conversation: %v", short(physicalSession), err)
			return
		}
		s.logicalChanged()
	}
	if c == nil || c.Deleted {
		return
	}
	s.captureOwnerTurnConfig(ctx, c, params)
	if fresh, readErr := st.LogicalConversation(ctx, c.MachineID, c.SessionID); readErr == nil && fresh != nil {
		c = fresh
	}
	digest := sha256.Sum256([]byte(finalText))
	if err := ledger.RecordOwnerTurnInput(ctx, c.MachineID, c.SessionID, input, c.Epoch, digest[:], turnConfigFingerprint(c)); err != nil {
		s.logf("turn recovery %s: record owner input: %v", short(physicalSession), err)
	}
}

func turnParam(params map[string]any, key string) string {
	v, _ := params[key].(string)
	return v
}

func (s *Service) captureOwnerTurnConfig(ctx context.Context, c *db.LogicalConversation, params map[string]any) {
	configs, ok := s.store().(turnExecutionConfigStore)
	a, active := c.Active()
	if !ok || !active {
		return
	}
	route := c.Route(a.ID)
	pick := db.ConversationPick{
		Launcher: cmp.Or(turnParam(params, "launcher"), a.Launcher),
		Model:    cmp.Or(turnParam(params, "model"), a.Model),
		Effort:   cmp.Or(turnParam(params, "effort"), a.Effort),
		Runtime:  route.Runtime,
		Channel:  route.Channel,
	}
	if pick.Launcher != a.Launcher || pick.Model != a.Model || pick.Effort != a.Effort {
		if err := configs.SetConversationPick(ctx, c.MachineID, c.SessionID, c.Epoch, pick); err != nil {
			s.logf("turn recovery %s: save execution pick: %v", short(c.SessionID), err)
			return
		}
	}
	if mode := turnParam(params, "permission_mode"); mode != "" && mode != a.PermissionMode {
		if err := configs.SetConversationSegmentModes(ctx, c.MachineID, c.SessionID, c.Epoch, a.ID, nil, nil, &mode); err != nil {
			s.logf("turn recovery %s: save permission mode: %v", short(c.SessionID), err)
		}
	}
}
