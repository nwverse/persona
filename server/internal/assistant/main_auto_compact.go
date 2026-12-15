package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic idle compaction for the main conversation (#14686): policy, transcript-load evaluation, and per-session
// state live in internal/assistant/maincompact, and autocompact.go runs it. This file reads the settings for it (the
// policy, each conversation's role, the conversations to track on a machine) and holds what other files call.

func mainAutoCompactPolicyOf(cfg Settings) maincompact.Policy {
	return maincompact.NewPolicy(idleAutoCompactOf(cfg), mainAutoCompactTurnEndOf(cfg), mainAutoCompactTokensOf(cfg), mainCompactWindowOf(cfg))
}

// mainAutoCompactSettings is the settings as automatic compaction reads them, at one read (mainAutoCompactView).
func (s *Service) mainAutoCompactSettings(ctx context.Context) mainAutoCompactView {
	cfg := s.settings(ctx)
	return mainAutoCompactView{policy: mainAutoCompactPolicyOf(cfg), role: func(machine, sid string) string {
		return s.compactRole(ctx, cfg, machine, sid)
	}}
}

// isMainSession reports whether (machine, sid) is the currently configured main conversation.
func isMainSession(cfg Settings, machine, sid string) bool {
	return sid != "" && cfg.Main == sid && machine != "" && cfg.mainRouteMachine() == machine
}

// compactRole reports the automatic-compaction role of (machine, sid): "main" for the main
// conversation, "leader" for a current direction lead, "" for any other conversation. Leaders
// share the main chat's compaction window and post-turn policy (#15318 delivered the window;
// this extends the turn-end evaluation that previously matched cfg.Main alone). A leader routed
// to another machine is not claimed on this machine's evaluation.
func (s *Service) compactRole(ctx context.Context, cfg Settings, machine, sid string) string {
	if sid == "" || machine == "" {
		return ""
	}
	if isMainSession(cfg, machine, sid) {
		return "main"
	}
	if slices.Contains(cfg.Leaders, sid) && s.directionMachine(ctx, cfg, sid) == machine {
		return "leader"
	}
	return ""
}

// mainAutoCompactSessions observes session-list updates for the main conversation and every current
// direction lead: tracking compaction completions, native context drops, and delayed token/rev
// exports arriving shortly after a turn ends.
func (s *Service) mainAutoCompactSessions(ctx context.Context, machine string, list []proto.Session) {
	cfg := s.settings(ctx)
	if machine == "" {
		return
	}
	var sids []string
	if cfg.Main != "" && cfg.mainRouteMachine() == machine {
		sids = append(sids, cfg.Main)
	}
	for _, sid := range cfg.Leaders {
		if sid == "" || sid == cfg.Main {
			continue
		}
		if s.directionMachine(ctx, cfg, sid) == machine {
			sids = append(sids, sid)
		}
	}
	s.observeMainAutoCompactSessions(ctx, machine, sids, list)
}

func (s *Service) mainAutoCompactInFlight(machine, sid string) bool {
	return s.mainAutoCompact.InFlight(maincompact.NewRef(machine, sid))
}

func isMainAutoCompactPreemptibleRelay(msg relayMsg, queued bool) bool {
	meta := maincompact.NewRelayMeta(
		msg.Owner, msg.Withdrawn, msg.Interject, msg.Continuation,
		!msg.TriedAt.IsZero(), !msg.DoubtedAt.IsZero(),
		msg.standalonePermission(), msg.watchesCardWake(), msg.source() != nil, msg.Tool,
	)
	return maincompact.PreemptibleRelay(meta, queued, superviseTool, noticeTool, askAnswerTool)
}

// maybeCompactMainBeforeRelay checks whether an unattended wake to the main conversation should wait behind
// automatic compaction when assistant.main_auto_compact_turn_end is enabled. It returns the fallback retry delay,
// whether the caller should hold delivery while compaction runs, and whether compaction is tracked in-flight on
// the manager (so a fast completion racing queue unlock can trigger an immediate re-drain).
func (s *Service) maybeCompactMainBeforeRelay(ctx context.Context, machine, sid string, msg relayMsg, queued bool) (time.Duration, bool, bool) {
	if machine == "" || sid == "" || !isMainAutoCompactPreemptibleRelay(msg, queued) {
		return 0, false, false
	}
	return s.compactMainBeforeRelay(ctx, machine, sid)
}

func (s *Service) readMainSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if sess, ok := s.decoratedSession(machine, sid); ok {
		return sess, true
	}
	return s.session(ctx, machine, sid)
}

func validMainAutoCompactTokens(n int) bool { return maincompact.ValidTokens(n) }

func mainAutoCompactTokensOf(v Settings) int { return maincompact.TokensOf(v.MainAutoCompactTokens) }

func (s *Service) mainAutoCompactTokens(ctx context.Context) int {
	return mainAutoCompactTokensOf(s.settings(ctx))
}

func mainAutoCompactTurnEndOf(v Settings) bool {
	return v.MainAutoCompactTurnEnd != nil && *v.MainAutoCompactTurnEnd
}

func (s *Service) mainAutoCompactTurnEnd(ctx context.Context) bool {
	return mainAutoCompactTurnEndOf(s.settings(ctx))
}
