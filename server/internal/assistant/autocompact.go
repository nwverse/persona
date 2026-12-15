package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic idle compaction of the main conversation and the direction leads (#14686), as the manager runs it: the
// input and turn ends it notes, when it tries, what holds a conversation back (its session row, queued relays, a
// meeting turn, a pending question or interaction) and the node calls it makes. The policy, the transcript-load
// evaluation and the per-session state live in internal/assistant/maincompact; main_auto_compact.go reads the
// settings for it.

// mainAutoCompactView is the settings as automatic compaction reads them, at one read: the policy, and the role of a
// conversation ("main", "leader" or "", compactRole's), asked only when it is needed.
type mainAutoCompactView struct {
	policy maincompact.Policy
	role   func(machine, sid string) string
}

type mainAutoCompactHost struct {
	s *Service
}

var _ maincompact.Host = mainAutoCompactHost{}

func (h mainAutoCompactHost) ReadSession(ctx context.Context, ref maincompact.Ref) (proto.Session, bool) {
	return h.s.readMainSession(ctx, ref.Machine(), ref.Session())
}

func (h mainAutoCompactHost) SessionIdle(ref maincompact.Ref, sess proto.Session, policy maincompact.Policy, ignoreQueuedRelays bool) bool {
	return h.s.mainAutoCompactSessionIdle(ref.Machine(), sess, policy, ignoreQueuedRelays)
}

func (h mainAutoCompactHost) ProbeItems(ctx context.Context, ref maincompact.Ref, limit int) ([]proto.Item, error) {
	pctx, cancel := context.WithTimeout(ctx, maincompact.DefaultProbeTimeout)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	params := map[string]any{"session_id": ref.Session(), "limit": limit, "lazy_images": true}
	if err := h.s.call(pctx, ref.Machine(), DeviceSessionItems, params, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (h mainAutoCompactHost) Compact(ctx context.Context, ref maincompact.Ref) error {
	return h.s.call(ctx, ref.Machine(), DeviceAssistantCompact, map[string]any{"session_id": ref.Session(), "compact_origin": "auto"}, nil)
}

func (h mainAutoCompactHost) Logf(format string, args ...any) {
	h.s.logf(format, args...)
}

// noteMainAutoCompactInput records that new input was accepted for (machine, sid) so a settled idle check
// racing an in-flight user or relayed send does not interrupt it.
func (s *Service) noteMainAutoCompactInput(machine, sid string) {
	if machine == "" || sid == "" {
		return
	}
	if s.mainAutoCompactSettings(context.Background()).role(machine, sid) == "" {
		return
	}
	s.mainAutoCompact.NoteInput(maincompact.NewRef(machine, sid))
}

// noteMainAutoCompactTurnEnded records that a tracked conversation's turn finished so settled and delayed-export
// idle checks know when the turn ended.
func (s *Service) noteMainAutoCompactTurnEnded(ctx context.Context, machine, sid string) {
	if s.mainAutoCompactSettings(ctx).role(machine, sid) == "" {
		return
	}
	s.mainAutoCompact.NoteTurnEnded(maincompact.NewRef(machine, sid))
}

// observeMainAutoCompactSessions observes machine's session list for the tracked conversations sids on it
// (mainAutoCompactSessions names them): tracking compaction completions, native context drops, and delayed
// token/rev exports arriving shortly after a turn ends.
func (s *Service) observeMainAutoCompactSessions(ctx context.Context, machine string, sids []string, list []proto.Session) {
	for _, sid := range sids {
		compactionFinished, scheduleDelayed := s.mainAutoCompact.ObserveSessions(maincompact.NewRef(machine, sid), list)
		if compactionFinished {
			s.schedulePendingSupervision()
		}
		if scheduleDelayed {
			s.scheduleMainAutoCompact(context.WithoutCancel(ctx), s.mainAutoCompactDelayedSettled, machine, sid)
		}
	}
}

// scheduleMainAutoCompact schedules settled for machine's session sid. With assistant.main_auto_compact_turn_end
// off (the default), it matches s.afterSettle exactly. When enabled, it caps the wait at turnEndDelay so an
// over-threshold main conversation compacts shortly after turn end instead of waiting a full DoneDelayMS window.
func (s *Service) scheduleMainAutoCompact(ctx context.Context, settled func(context.Context, string, string), machine, sid string) {
	s.mainAutoCompact.Schedule(s.settleDelay(ctx), s.mainAutoCompactSettings(ctx).policy.TurnEnd(), func() {
		settled(ctx, machine, sid)
	})
}

func (s *Service) mainAutoCompactDelayedSettled(ctx context.Context, machine, sid string) {
	s.mainAutoCompact.ClearDelayedScheduled(maincompact.NewRef(machine, sid))
	s.mainAutoCompactTurnSettled(ctx, machine, sid)
}

// compactMainBeforeRelay is maybeCompactMainBeforeRelay for a preemptible relay to machine's session sid: whether
// the relay should wait behind automatic compaction when assistant.main_auto_compact_turn_end is enabled. It returns
// the fallback retry delay, whether the caller should hold delivery while compaction runs, and whether compaction is
// tracked in-flight on the manager (so a fast completion racing queue unlock can trigger an immediate re-drain).
func (s *Service) compactMainBeforeRelay(ctx context.Context, machine, sid string) (time.Duration, bool, bool) {
	v := s.mainAutoCompactSettings(ctx)
	if !v.policy.TurnEnd() || !v.policy.Enabled() || v.role(machine, sid) == "" {
		return 0, false, false
	}
	hold, tracked := s.tryMainAutoCompact(ctx, machine, sid, true)
	if !hold {
		return 0, false, false
	}
	return s.mainAutoCompact.RelayWait(), true, tracked
}

// mainAutoCompactTurnSettled evaluates whether a tracked conversation (main or a direction lead)
// exceeds compaction thresholds and, if so, silently invokes assistant.compact on its node.
func (s *Service) mainAutoCompactTurnSettled(ctx context.Context, machine, sid string) {
	_, _ = s.tryMainAutoCompact(ctx, machine, sid, false)
}

func (s *Service) tryMainAutoCompact(ctx context.Context, machine, sid string, ignoreQueuedRelays bool) (hold, tracked bool) {
	v := s.mainAutoCompactSettings(ctx)
	role := v.role(machine, sid)
	if !v.policy.Enabled() || role == "" {
		return false, false
	}
	policy := v.policy
	if role == "leader" {
		policy = policy.WithTag("leader")
	}
	return s.mainAutoCompact.TryCompact(ctx, mainAutoCompactHost{s: s}, maincompact.NewRef(machine, sid), policy, ignoreQueuedRelays)
}

func (s *Service) mainAutoCompactSessionIdle(machine string, sess proto.Session, policy maincompact.Policy, ignoreQueuedRelays bool) bool {
	if !maincompact.SessionRowIdle(sess, backgroundRunning(sess)) {
		return false
	}
	if !ignoreQueuedRelays {
		if policy.TurnEnd() {
			if s.hasNonPreemptibleQueuedRelay(sess.SessionID) {
				return false
			}
		} else if s.queuedFor(sess.SessionID) > 0 {
			return false
		}
	}
	return !s.meetingTurnNow(machine, sess.SessionID) && !s.hasPendingMainInteraction(machine, sess.SessionID)
}

func (s *Service) hasPendingMainInteraction(machine, sid string) bool {
	matches := func(ix proto.Interaction) bool {
		if ix.SessionID == sid && (ix.MachineID == "" || ix.MachineID == machine) {
			return true
		}
		foldedMachine := ix.FoldedUnderMachineID
		if foldedMachine == "" {
			foldedMachine = ix.MachineID
		}
		return ix.FoldedUnder == sid && (foldedMachine == "" || foldedMachine == machine)
	}
	for _, ix := range s.pendingQuestions() {
		if matches(ix) {
			return true
		}
	}
	if s.fleetOn() {
		for _, ix := range s.pendingInteractions() {
			if matches(ix) {
				return true
			}
		}
	}
	return false
}
