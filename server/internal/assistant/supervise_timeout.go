package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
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
	scan := func(to string, q []relayMsg) {
		if to == "" || to == here.Main || to == here.BackgroundSupervisor || b.draining[to] || b.replacingLocked(to) {
			return
		}
		for _, msg := range q {
			if msg.Tool != superviseTool || msg.Withdrawn || !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.Looks != 0 || !msg.LookAfter.IsZero() || msg.Due.After(now) || !b.doubted[relayMsgID(to, msg)].IsZero() {
				continue
			}
			signals, structured := decodeDigestSignals(msg.Signals)
			if !structured || len(signals) == 0 || !slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.waitsOnDecision() }) {
				continue
			}
			queuedAt := cmp.Or(msg.QueuedAt, msg.At)
			if minAge > 0 && (queuedAt.IsZero() || now.Sub(queuedAt) < minAge) {
				continue
			}
			out = append(out, staleSupervisorRelay{to: to, msg: msg})
		}
	}
	if onlyTo != "" {
		scan(onlyTo, b.st.Queue[onlyTo])
		return out
	}
	for to, q := range b.st.Queue {
		scan(to, q)
	}
	return out
}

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
	var due []staleSupervisorRelay
	for _, c := range stale {
		if missing[c.to] {
			due = append(due, c)
		}
	}
	s.escalateSupervisorCandidates(ctx, here, due, list, func(to string) string {
		return fmt.Sprintf("Its assigned supervisor conversation %s could not receive this supervision within %s; take over the worker's follow-up", short(to), supervisorRelayEscalateAfter)
	})
}

func (s *Service) escalateHeldSupervisorRelays(ctx context.Context, to string) {
	here := s.settings(ctx)
	if to == "" || here.Main == "" || here.MachineID == "" || to == here.Main || to == here.BackgroundSupervisor {
		return
	}
	s.escalateSupervisorCandidates(ctx, here, s.selectSupervisorEscalations(ctx, here, to, s.relays.clock(), 0), nil, func(id string) string {
		return fmt.Sprintf("Its assigned supervisor conversation %s is paused after a safety refusal; take over the worker's follow-up", short(id))
	})
}

func (s *Service) escalateSupervisorCandidates(ctx context.Context, here Settings, candidates []staleSupervisorRelay, mainHint []proto.Session, prefix func(string) string) {
	changed := false
	for _, candidate := range candidates {
		to := candidate.to
		_, _, keep := s.recheckQueuedDigestAt(ctx, to, candidate.msg, true, func(g superviseSignal) (superviseSignal, bool) {
			if !g.waitsOnDecision() || s.recheckDigestTarget(ctx, here, g) != to {
				return g, false
			}
			why := fmt.Sprintf("%s (%s: %s).", prefix(to), g.Kind, clip(oneLine(g.Detail), 300))
			seat, _ := s.activeSupervisor(ctx, to)
			if s.privateSupervisor(ctx, seat.Space) {
				why = sigDecide
			}
			return superviseSignal{Todo: g.Todo, SpaceSlug: seat.Space, RaisedBy: to, Kind: sigDecide, To: here.Main, Unreachable: true, Recipient: to, Key: "supervisor-unreachable@" + g.Todo + "@" + g.Kind + "@" + g.Key, Detail: why, At: g.At}, true
		})
		changed = changed || !keep
	}
	if !changed {
		return
	}
	if len(mainHint) > 0 && s.sameMachine(here.mainRouteMachine(), here.MachineID) {
		s.drainRelays(here.MachineID, mainHint)
	} else if mainList, err := s.sessions(ctx, here.mainRouteMachine()); err == nil {
		s.drainRelays(here.mainRouteMachine(), mainList)
	}
}
