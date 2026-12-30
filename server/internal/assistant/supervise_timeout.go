package assistant

import (
	"cmp"
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

// supervisorRelayEscalateAfter bounds how long an actionable supervision relay waits for an assigned Assistant
var supervisorRelayEscalateAfter = 30 * time.Minute

type staleSupervisorRelay struct {
	to  string
	msg relayMsg
}

// escalateStaleSupervisorRelays covers queues whose recipient cannot appear in an ordinary session-list drain.
func (s *Service) escalateStaleSupervisorRelays(ctx context.Context, now time.Time) {
	here := s.settings(ctx)
	if here.Main == "" || here.MachineID == "" {
		return
	}
	var stale []staleSupervisorRelay
	b, held := &s.relays, relayQueues{s}.Held
	s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		for msg, signals := range queuedSupervision(queues) {
			if to := msg.to; to != here.Main && to != here.BackgroundSupervisor && !held(to) {
				if msg.Withdrawn || !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.Looks != 0 || !msg.LookAfter.IsZero() || msg.Due.After(now) || b.tries.InDoubt(relayMsgID(to, msg.relayMsg)) ||
					!slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.waitsOnDecision() }) {
					continue // informational-only messages never become a new decision for main
				}
				queuedAt := cmp.Or(msg.QueuedAt, msg.At) // queues written before QueuedAt was persisted still have their original timestamp
				if queuedAt.IsZero() || now.Sub(queuedAt) < supervisorRelayEscalateAfter {
					continue
				}
				stale = append(stale, staleSupervisorRelay{to: to, msg: msg.relayMsg})
			}
		}
	})
	if len(stale) == 0 {
		return
	}
	var ids []string
	for _, item := range stale {
		ids = append(ids, item.to)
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
		to := candidate.to
		machine := cmp.Or(s.conversationMachine(ctx, to, ""), here.MachineID)
		if !missing[to] && !s.refusalCloses(ctx, machine, to) && !s.usageLimitEscalationDue(ctx, list, machine, to, now) {
			continue
		}
		_, _, keep := s.recheckQueuedDigestAt(ctx, to, candidate.msg, true, func(g superviseSignal) (superviseSignal, bool) {
			if !g.waitsOnDecision() {
				return g, false // keep progress and other informational entries with their assigned supervisor
			}
			if s.recheckDigestTarget(ctx, here, g) != to {
				return g, false // a reassignment follows current routing, not the old recipient's timeout
			}
			why := fmt.Sprintf("Its assigned supervisor conversation %s could not receive this supervision within %s; take over the worker's follow-up (%s: %s).", short(to), supervisorRelayEscalateAfter, g.Kind, clip(oneLine(g.Detail), 300))
			seat, _ := s.activeSupervisor(ctx, to)
			if s.privateSupervisor(ctx, seat.Space) {
				why = sigDecide
			}
			return superviseSignal{Todo: g.Todo, SpaceSlug: seat.Space, RaisedBy: to, Kind: sigDecide, To: here.Main, Unreachable: true, Recipient: to, Key: "supervisor-unreachable@" + g.Todo + "@" + g.Kind + "@" + g.Key, Detail: why, At: g.At}, true
		})
		changed = changed || !keep
	}
	if changed {
		// A missing source has no list event of its own. Deliver to main (or a newly assigned recipient) from its list.
		mainMachine := here.mainRouteMachine()
		if s.sameMachine(mainMachine, here.MachineID) {
			s.drainRelays(here.MachineID, list)
		} else if mainList, err := s.sessions(ctx, mainMachine); err == nil {
			s.drainRelays(mainMachine, mainList)
		}
	}
}

func (s *Service) usageLimitEscalationDue(ctx context.Context, list []proto.Session, machine, id string, now time.Time) bool {
	row, ok := s.supervisorSessionRow(ctx, list, machine, id)
	if !ok || row.Status == proto.StatusWorking || row.TurnErrorKind != proto.TurnErrorUsageLimit || row.TurnError == "" {
		return false
	}
	if !supervisequeue.HoldForSessionAt(&row, true, false, now) {
		return false
	}
	return !s.limitFallbackInFlight(ctx, cmp.Or(machine, row.MachineID), id)
}

func (s *Service) supervisorSessionRow(ctx context.Context, list []proto.Session, machine, id string) (proto.Session, bool) {
	if i := slices.IndexFunc(list, func(row proto.Session) bool { return row.SessionID == id }); i >= 0 {
		return list[i], true
	}
	if row, ok := s.nodeSession(machine, id); ok {
		return row, true
	}
	return s.session(ctx, machine, id)
}

func (s *Service) limitFallbackInFlight(ctx context.Context, machine, sid string) bool {
	if s.store() == nil {
		return false
	}
	state, _, err := s.convswitch().Load(ctx)
	if err != nil {
		return true
	}
	for _, batch := range state.Batches {
		if batch.Fallback == nil || batch.Fallback.Done || len(batch.Items) != 1 {
			continue
		}
		item := batch.Items[0]
		if !s.sameMachine(item.Machine, machine) || item.ConversationID != sid {
			continue
		}
		if item.Outcome == convswitch.Queued || item.Outcome == convswitch.Switching ||
			(item.Outcome == convswitch.Switched && !batch.Fallback.Continued) {
			return true
		}
	}
	return false
}
