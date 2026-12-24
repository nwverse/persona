package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// supervisorRelayEscalateAfter bounds how long an actionable supervision relay waits for an assigned Assistant
var supervisorRelayEscalateAfter = 30 * time.Minute

type staleSupervisorRelay struct {
	to  string
	msg relayMsg
}

func (s *Service) selectSupervisorEscalations(ctx context.Context, here Settings, onlyTo string, now time.Time, minAge time.Duration) []staleSupervisorRelay {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return nil
	}
	var out []staleSupervisorRelay
	supervisequeue.SelectSupervisorEscalations(b.st.Queue, here.Main, here.BackgroundSupervisor, onlyTo, now, minAge,
		func(to string) bool { return b.draining[to] || b.replacingLocked(to) },
		func(to string, msg relayMsg) (time.Time, bool) {
			if msg.Tool != superviseTool || msg.Withdrawn || !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.Looks != 0 || !msg.LookAfter.IsZero() || msg.Due.After(now) || !b.doubted[relayMsgID(to, msg)].IsZero() {
				return time.Time{}, false
			}
			signals, structured := decodeDigestSignals(msg.Signals)
			if !structured || len(signals) == 0 || !slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.waitsOnDecision() }) {
				return time.Time{}, false
			}
			return cmp.Or(msg.QueuedAt, msg.At), true
		},
		func(to string, msg relayMsg) { out = append(out, staleSupervisorRelay{to: to, msg: msg}) })
	return out
}

// escalateStaleSupervisorRelays covers queues whose recipient cannot appear in an ordinary session-list drain.
func (s *Service) escalateStaleSupervisorRelays(ctx context.Context, now time.Time) {
	here := s.settings(ctx)
	if here.Main == "" || here.MachineID == "" {
		return
	}
	stale := s.selectSupervisorEscalations(ctx, here, "", now, supervisorRelayEscalateAfter)
	if len(stale) == 0 {
		return
	}
	ids := make([]string, len(stale))
	for i, item := range stale {
		ids[i] = item.to
	}
	list, missing := supervisequeue.MissingSupervisors(ctx, here.MachineID, s.assistantMachines(ctx, here), ids, s.sessions, s.canonical, func(id string) (string, string) {
		home := s.directionMachine(ctx, here, id)
		if seat, _ := s.activeSupervisor(ctx, id); seat.IsSpace() {
			return home, s.logicalExecutionMachine(ctx, home, id)
		}
		return home, home
	})
	changed := false
	for _, candidate := range stale {
		if missing[candidate.to] {
			changed = s.escalateSupervisorCandidate(ctx, here, candidate, fmt.Sprintf("Its assigned supervisor conversation %s could not receive this supervision within %s; take over the worker's follow-up", short(candidate.to), supervisorRelayEscalateAfter)) || changed
		}
	}
	if changed {
		if s.sameMachine(here.mainRouteMachine(), here.MachineID) {
			s.drainRelays(here.MachineID, list)
		} else if mainList, err := s.sessions(ctx, here.mainRouteMachine()); err == nil {
			s.drainRelays(here.mainRouteMachine(), mainList)
		}
	}
}

// escalateHeldSupervisorRelays escalates decision-waiting supervision signals queued for a safety-refusal-held
// non-main supervisor conversation up the existing sigDecide (Unreachable) path without changing task ownership.
func (s *Service) escalateHeldSupervisorRelays(ctx context.Context, to string) {
	here := s.settings(ctx)
	if to == "" || here.Main == "" || here.MachineID == "" || to == here.Main || to == here.BackgroundSupervisor {
		return
	}
	candidates := s.selectSupervisorEscalations(ctx, here, to, s.relays.clock(), 0)
	if len(candidates) == 0 {
		return
	}
	changed, prefix := false, fmt.Sprintf("Its assigned supervisor conversation %s is paused after a safety refusal; take over the worker's follow-up", short(to))
	for _, candidate := range candidates {
		changed = s.escalateSupervisorCandidate(ctx, here, candidate, prefix) || changed
	}
	if changed {
		if mainList, err := s.sessions(ctx, here.mainRouteMachine()); err == nil {
			s.drainRelays(here.mainRouteMachine(), mainList)
		}
	}
}

func (s *Service) escalateSupervisorCandidate(ctx context.Context, here Settings, candidate staleSupervisorRelay, prefix string) bool {
	to := candidate.to
	_, _, keep := s.recheckQueuedDigestAt(ctx, to, candidate.msg, true, func(g superviseSignal) (superviseSignal, bool) {
		if !g.waitsOnDecision() || s.recheckDigestTarget(ctx, here, g) != to {
			return g, false
		}
		why := fmt.Sprintf("%s (%s: %s).", prefix, g.Kind, clip(oneLine(g.Detail), 300))
		seat, _ := s.activeSupervisor(ctx, to)
		if s.privateSupervisor(ctx, seat.Space) {
			why = sigDecide
		}
		return superviseSignal{Todo: g.Todo, SpaceSlug: seat.Space, RaisedBy: to, Kind: sigDecide, To: here.Main, Unreachable: true, Recipient: to, Key: "supervisor-unreachable@" + g.Todo + "@" + g.Kind + "@" + g.Key, Detail: why, At: g.At}, true
	})
	return !keep
}
