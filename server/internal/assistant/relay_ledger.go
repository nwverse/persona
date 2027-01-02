package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/handoffstats"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
)

// relayWriteTimeout bounds one write that settles a delivery.
const relayWriteTimeout = 5 * time.Second

// relayHosts is how the ledger of the messages that wait for conversations (conversation/relay) works with s.
func relayHosts(s *Service) relay.Hosts {
	return relay.Hosts{Persistence: relayPersistence{s}, Recovery: relayRecovery{s}, Drains: drainHost{s}, Serial: new(cardLocks), Kept: keptEffects{s}}
}

// relayPersistence is where the ledger is saved.
type relayPersistence struct{ s *Service }

func (p relayPersistence) RelayStorage() relay.Storage {
	if st := p.s.store(); st != nil {
		return st
	}
	return nil
}
func (p relayPersistence) RelayContext() context.Context      { return p.s.runCtx() }
func (p relayPersistence) RelayLease() *db.ManagerWriterLease { return p.s.boundWriterLease() }
func (p relayPersistence) ObserveRelayWrite(err error)        { p.s.observeStoreWriteErr(err) }
func (p relayPersistence) Logf(format string, args ...any)    { p.s.logf(format, args...) }

// relayRecovery puts back what others knew of a waiting message before a restart.
type relayRecovery struct{ s *Service }

func (r relayRecovery) RestoreMessage(to string, m relay.Message) {
	r.s.autonomyEngine().RestoreRelayMark(to, relay.MessageID(to, m), m.Text, m.Source(), m.DeliveryQueued, m.TriedAt, m.DoubtedAt) // a restart's taint (autonomy/taint)
	r.s.autonomyEngine().SetSessionContentTaint("", to, m.ContentTaint, time.Now())
}

func (r relayRecovery) LegacyBackground(to string, m relay.Message) (todos []string) {
	if signals, structured := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals); structured {
		here := r.s.settings(context.Background())
		for _, g := range signals {
			// Structured recovery requires explicit per-delivery evidence, not a guess from the settings of today.
			if r.s.restoredLegacyBackgroundNotice(here, to, g) {
				todos = append(todos, g.Todo)
			}
		}
		return todos
	}
	// A pre-signals digest names each assignment in its numbered entry header. IDs in evidence or links do not count.
	for _, match := range legacySuperviseEntryIDRe.FindAllStringSubmatch(m.Text, -1) {
		todos = append(todos, match[1])
	}
	return todos
}

// drainHost has the ledger's timers drain a conversation's queue.
type drainHost struct{ s *Service }

func (h drainHost) RelayStopping() bool     { return h.s.stopping.Load() }
func (h drainHost) RetryGap() time.Duration { return relayRetryGap }
func (h drainHost) DrainConversation(machine, id string) {
	h.s.drainConversations(machine, []string{id})
}

// keptEffects is what follows when quiet messages were taken or dropped.
type keptEffects struct{ s *Service }

func (k keptEffects) MarkConclusions(ctx context.Context, items []relay.Message) []string {
	sched := k.s.backgroundComponents.schedule.Load()
	var mark func(string) bool
	if sched != nil {
		bg := context.WithoutCancel(ctx)
		mark = func(runID string) bool { return sched.MarkConclusionRelayed(bg, runID) }
	}
	return scheduledrun.MarkConsumedConclusionRuns(items, func(m relay.Message) string { return m.Tool }, func(m relay.Message) string { return m.OnceID }, mark)
}
func (k keptEffects) CancelWakes(ctx context.Context, to string, senders []string) {
	k.s.cancelFanoutWakes(ctx, to, senders)
}
func (k keptEffects) KeptChanged(ctx context.Context) {
	if k.s.hub != nil {
		k.s.publish(ctx)
	}
}
func (k keptEffects) Handoff(to, event string, handed time.Time) {
	k.s.handoffEvent(to, event, handoffstats.Kept, handed)
}

// relayCards is where a message's card is now, for the ledger.
type relayCards struct{ s *Service }

func (c relayCards) LiveRung(to string, m relay.Message, now time.Time) (rung, machine string, carried bool) {
	return c.s.fleet.cards.LiveRung(cardWakeOf(m, to), now)
}
func (c relayCards) WakePending(to string, m relay.Message, now time.Time) bool {
	_, pending := c.s.fleet.cards.Woken(cardWakeOf(m, to), now)
	return pending
}

// roundHost is what a drain's round asks of a conversation at the moment its message is picked (relay.Live).
type roundHost struct{ s *Service }

func (h roundHost) InTurnBusy(id string) bool    { return h.s.a2aInTurn.Busy(id) }
func (h roundHost) PendingSwitch(id string) bool { return h.s.convswitch().HasPendingBatch(id) }
func (h roundHost) WakeSwitch()                  { h.s.convswitch().Wake() }
