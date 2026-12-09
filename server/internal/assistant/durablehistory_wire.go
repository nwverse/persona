package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of durable conversation history (docs/assistant/assistant.md "Durable assistant history"): what it
// reads of the fleet, the settings and the logical conversations, in words of its own, and what stays here for the
// rest of the package: the read marks, the page meta that files of the to-do, task and supervise lane read, and the
// loop that also runs the logical, conversation-switch and machine-fallback sweeps.

// The read marks durable history shares with the logical layer (histguard): a synchronization read of the source, a
// call routed to one physical source of a logical conversation, a sweep that keeps only logical conversations' sources.
type historySourceKey = histguard.SourceKey
type logicalSourceKey = histguard.LogicalSourceKey
type logicalHistoryOnlyKey = histguard.LogicalHistoryOnlyKey

// withLiveHistoryRead and withFrozenSegmentRead delegate to histguard so internal/assistant stays thin.
func withLiveHistoryRead(ctx context.Context) context.Context { return histguard.WithLiveRead(ctx) }
func withoutLiveHistoryRead(ctx context.Context) context.Context {
	return histguard.WithoutLiveRead(ctx)
}
func withFrozenSegmentRead(ctx context.Context, history string, end int) context.Context {
	return histguard.WithFrozenSegment(ctx, history, end)
}

// historyPageMeta separates coverage/staleness partiality from per-item payload
// truncation on internal durable history reads without changing the wire semantics
// of historyPage.Partial.
type historyPageMeta struct {
	observed          bool
	coveragePartial   bool
	payloadIncomplete bool
}

func withHistoryPageMeta(ctx context.Context, meta *historyPageMeta) context.Context {
	return histguard.WithPageMeta(ctx, func(coveragePartial, payloadIncomplete bool) {
		if meta != nil {
			meta.observed, meta.coveragePartial, meta.payloadIncomplete = true, coveragePartial, payloadIncomplete
		}
	})
}

func (s *Service) historySession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if s.devs != nil {
		if c, ok := s.physicalDevices().Session(machine, sid); ok {
			if m, exists := s.fleetMachine(machine); exists {
				c.Assistant = m.isAssistant(c)
			}
			return c, true
		}
		// Never fall back to logicalDevices.Session on physical segment reads:
		// the logical row carries the active tail segment's revision, not the retired root's.
		if _, wrapped := s.devs.(*logicalDevices); wrapped && ctx.Value(logicalSourceKey{}) != nil {
			return proto.Session{}, false
		}
	}
	return s.session(ctx, machine, sid)
}

// historyEligible never enrolls a coding Agent merely because its launcher also runs assistants.
func (s *Service) historyEligible(ctx context.Context, machine, sid string) bool {
	if sid == "" || s.conversationAvailable(ctx, machine, sid) != nil {
		return false
	}
	cfg := s.settings(ctx)
	if s.isShadowedAssistant(cfg, machine, sid) {
		return false
	}
	if c, ok := s.historySession(ctx, machine, sid); ok {
		return c.Assistant && c.PaneID == ""
	}
	return sid == cfg.Main && machine == cfg.mainRouteMachine()
}

func intValue(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// historyLoop does bounded revision-driven pulls, without a session subscription
// or a connected UI. It also catches up after manager/node reconnects and rollback.
func (s *Service) historyLoop(ctx context.Context) {
	if _, ok := s.store().(conversationHistoryStore); !ok {
		return
	}
	s.historyWake()
	s.history.mu.Lock()
	wake := s.history.wake
	s.history.mu.Unlock()
	for {
		s.logicalSweep(ctx)
		s.wakeConversationSwitches()
		s.machineFallbackSweep(ctx, time.Now())
		if st := s.historyDB(ctx); st != nil {
			s.historySweep(ctx, st)
		} else if st, ok := s.store().(conversationHistoryStore); ok {
			rows, _, err := s.readLogicalIndex(false)
			if err == nil && len(rows) > 0 {
				syncCtx := context.WithValue(context.WithValue(ctx, logicalSourceKey{}, true), logicalHistoryOnlyKey{}, true)
				s.historySweep(syncCtx, st)
			}
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
		// Multiple revisions in one burst share a pull, and source reads stay bounded.
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// historyListed is machine's sessions as the history sweep reads them: the physical list, each marked an assistant's
// by its machine; false when the machine lists none.
func (s *Service) historyListed(ctx context.Context, machine string) ([]proto.Session, bool) {
	if physical := s.physicalDevices(); physical != nil {
		list, known := physical.Sessions(machine)
		if !known {
			return nil, false
		}
		if m, ok := s.fleetMachine(machine); ok {
			for i := range list {
				list[i].Assistant = m.isAssistant(list[i])
			}
		}
		return list, true
	}
	list, err := s.sessions(ctx, machine)
	return list, err == nil
}

// historyShadows says, with the settings as they are now, whether an assistant conversation is shadowed by another, so
// the history sweep leaves it alone.
func (s *Service) historyShadows(ctx context.Context) func(machine, sid string) bool {
	cfg := s.settings(ctx)
	return func(machine, sid string) bool { return s.isShadowedAssistant(cfg, machine, sid) }
}

// historyLogicalConversation is the logical conversation machine's physical session sid belongs to; nil without one
// or without a store that keeps them.
func (s *Service) historyLogicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	if logical, ok := s.store().(logicalConversationStore); ok {
		return s.physicalLogicalConversation(ctx, logical, machine, sid)
	}
	return nil, nil
}

// historyObserveLogical tells the logical conversation machine's session sid belongs to that durable history stored its
// history up to end at revision (previous: the generation stored before); nothing without a store that keeps logical
// conversations.
func (s *Service) historyObserveLogical(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error {
	logical, ok := s.store().(logicalConversationStore)
	if !ok {
		return nil
	}
	if err := histguard.ObserveLogicalSource(ctx, previous, history, end,
		func(cctx context.Context) (histguard.ActiveLogicalState, bool) {
			return s.activeLogicalState(cctx, logical, machine, sid)
		},
		func(cctx context.Context) error {
			return logical.ObserveConversationSource(cctx, machine, sid, history)
		},
		s.logicalChanged, func(m string, payload map[string]any) { s.logicalEmit(m, "session.items", payload) }); err != nil {
		return err
	}
	if err := logical.ObserveConversationRevision(ctx, machine, sid, revision); err != nil {
		return err
	}
	s.logicalChanged()
	return nil
}
