package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

type todoNodeReceipt struct {
	agentSendReply
	WaitsOnComputer bool `json:"waits_on_computer"`
}

func (r todoNodeReceipt) queued() bool { return r.Queued || r.CompactAfterTurn || r.WaitsOnComputer }

func (s *Service) todoOutbox() (todoruntime.Outbox, bool) {
	st, ok := s.store().(todoruntime.Settings)
	return todoruntime.NewOutbox(st), ok
}

func (s *Service) refreshTodoFreshness(ctx context.Context, todoID string) {
	sources, _ := s.store().(freshness.Store)
	_, err := freshness.RefreshTodo(ctx, sources, todoID, time.Now().UTC())
	if err != nil {
		s.logf("todo %s: freshness: %v", todoID, err)
	}
}

func (s *Service) observeMachineFreshness(ctx context.Context, machineID string, connectedAt time.Time) {
	sources, _ := s.store().(freshness.Store)
	if err := freshness.ObserveMachineOnline(ctx, sources, machineID, connectedAt); err != nil {
		s.logf("machine %s: freshness: %v", machineID, err)
	}
}

func wakeDeliveryKey(g supervisequeue.Signal) todoruntime.Key {
	switch g.Kind {
	case supervisequeue.SigBlockersUnblocked:
		return todoruntime.NewKey(g.Todo, g.Key, todoruntime.BlockerWake())
	case supervisequeue.SigTodoReady:
		return todoruntime.NewKey(g.Todo, g.Key, todoruntime.UpstreamWake())
	case supervisequeue.SigParentCloseout:
		return todoruntime.NewKey(g.Todo, g.Key, todoruntime.ParentWake())
	case supervisequeue.SigPRMerged:
		return todoruntime.NewKey(g.Todo, g.Key, todoruntime.PRMergeWake())
	case supervisequeue.SigRecovered:
		return todoruntime.NewKey(g.Todo, g.Key, todoruntime.RestartRecovery())
	case supervisequeue.SigInbox:
		return todoruntime.NewKey(g.Todo, g.Key, todoruntime.InboxForwardWake())
	default:
		return todoruntime.NewKey(g.Todo, g.Kind+"\n"+g.Key, todoruntime.PRStatusWake())
	}
}

// enqueueTodoWake takes ownership from an already-committed, replayable source before scheduling a digest.
func (s *Service) enqueueTodoWake(ctx context.Context, g supervisequeue.Signal, covers ...todoruntime.Key) error {
	if !s.supervisionAllowed(ctx, g) {
		return nil
	}
	if t, ok := s.book().Now(g.Todo); ok && s.reporterStopped(ctx, t.Origin) {
		return nil
	}
	box, ok := s.todoOutbox()
	if !ok {
		if s.store() == nil {
			s.signal(g)
			return nil
		}
		return errors.New("to-do delivery store unavailable")
	}
	key := wakeDeliveryKey(g)
	g.Deliveries = []todoruntime.Key{key}
	if g.At.IsZero() {
		g.At = time.Now().UTC()
	}
	for _, pr := range g.MergedPRs {
		covers = append(covers, wakeDeliveryKey(supervisequeue.Signal{Todo: g.Todo, Kind: supervisequeue.SigPRMerged, Key: prMergeSignalKeyFor(pr, g.GenerationKey)}))
	}
	if g.ClosedChildren != nil {
		covers = append(covers, wakeDeliveryKey(supervisequeue.Signal{Todo: g.Todo, Kind: supervisequeue.SigParentCloseout, Key: g.ClosedChildren.Key}))
	}
	if entry, inserted, err := box.Enqueue(ctx, key, g, covers...); err != nil {
		return err
	} else if inserted {
		s.signal(g)
	} else if g.Kind == supervisequeue.SigTodoReady && entry.State() == todoruntime.Acked() {
		// Repair a missed wait write on replay without repeating the notification.
		return s.releaseAfterWait(ctx, g, entry.Predates)
	}
	return nil
}

func (s *Service) outboxOwnsReviewWake(ctx context.Context, g supervisequeue.Signal) (bool, error) {
	if g.Kind != supervisequeue.SigReview || g.Recipient != "" {
		return false, nil
	}
	t, ok := s.book().Now(g.Todo)
	if !ok || t.Supervision == nil || len(t.Supervision.Reviews) == 0 || t.Supervision.Reviews[len(t.Supervision.Reviews)-1].Verdict != todobook.ReviewParked {
		return false, nil
	}
	box, ok := s.todoOutbox()
	if !ok {
		return false, nil
	}
	_, owned, err := box.Lookup(ctx, wakeDeliveryKey(g))
	return owned, err
}

func (s *Service) todoSignalLive(ctx context.Context, g supervisequeue.Signal) (bool, error) {
	if !g.HasTodoDelivery() {
		return true, nil
	}
	box, ok := s.todoOutbox()
	if !ok {
		return false, errors.New("to-do delivery store unavailable")
	}
	for _, key := range g.Deliveries {
		if key.Purpose() == todoruntime.ExternalRunFollowUp() && !s.externalRunFollowUpCurrent(g) {
			continue
		}
		e, found, err := box.Lookup(ctx, key)
		if err != nil {
			return false, err
		}
		if found && e.State() != todoruntime.Acked() {
			return true, nil
		}
	}
	return false, nil
}

// noteTodoRelay records the durable queue's admission ID. The queue itself is the replayable claim if the
// manager stops before recording it here. Moving or splitting an untried relay preserves that admission ID.
func (s *Service) noteTodoRelay(ctx context.Context, msg relay.Message, ack bool) error {
	if msg.TodoDeliveryID == "" {
		return nil
	}
	box, ok := s.todoOutbox()
	if !ok {
		return errors.New("to-do delivery store unavailable")
	}
	list, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
	for _, g := range list {
		for _, key := range g.Deliveries {
			e, found, err := box.Lookup(ctx, key)
			if err != nil {
				return err
			}
			if !found || e.State() == todoruntime.Acked() {
				continue
			}
			if e.Transport().Kind() != todoruntime.Relay() || e.Transport().ID() != msg.TodoDeliveryID {
				if ack {
					continue // a receipt for an older transport cannot settle its replacement
				}
				if _, _, err := box.Dispatch(ctx, e, todoruntime.RelayTransport(msg.TodoDeliveryID)); err != nil {
					return err
				}
			} else if ack {
				if err := box.Ack(ctx, e); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// noteRelayAdmission is noteTodoRelay for a message that waits in the queue now. The send records it again, and so does a
// replay after a restart.
func (s *Service) noteRelayAdmission(msg relay.Message) {
	ctx, cancel := context.WithTimeout(context.Background(), relayWriteTimeout)
	defer cancel()
	if err := s.noteTodoRelay(ctx, msg, false); err != nil {
		s.logf("to-do Outbox: could not record relay admission: %v", err)
	}
}

func (s *Service) confirmTodoRelay(ctx context.Context, msg relay.Message) bool {
	if msg.TodoDeliveryID == "" {
		return true
	}
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayWriteTimeout)
	defer cancel()
	if err := s.noteTodoRelay(settle, msg, true); err != nil {
		s.logf("to-do Outbox: could not record the relay receipt: %v", err)
		return false // the relay retains the original attempt and will find its receipt again
	}
	return true
}

func (s *Service) activeTodoDeliveries(ctx context.Context) (map[todoruntime.Key]string, bool) {
	active := make(map[todoruntime.Key]string)
	mark := func(g supervisequeue.Signal, relayID string) {
		for _, key := range g.Deliveries {
			active[key] = relayID
		}
	}
	v, ok := s.relays.ReadSignals(ctx)
	for _, g := range v.Pending {
		mark(g, "")
	}
	for msg, list := range v.Digests() {
		for _, g := range list {
			if msg.TodoDeliveryID != "" {
				mark(g, msg.TodoDeliveryID)
			}
		}
	}
	return active, ok
}

func (s *Service) replayTodoOutbox(ctx context.Context) error {
	box, ok := s.todoOutbox()
	if !ok {
		return nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	active, loaded := s.activeTodoDeliveries(ctx)
	if !loaded {
		return errors.New("supervision relay store unavailable")
	}
	rows, err := box.Pending(ctx)
	if err != nil {
		return err
	}
	var failed error
	for _, e := range rows {
		if relayID, exists := active[e.Key()]; exists {
			if relayID != "" && e.Transport() != todoruntime.RelayTransport(relayID) {
				_, _, err := box.Dispatch(ctx, e, todoruntime.RelayTransport(relayID))
				failed = errors.Join(failed, err)
			}
			continue
		}
		var g supervisequeue.Signal
		if e.Key().Purpose() == todoruntime.PREvent() {
			if err := s.replayPREvent(ctx, box, e); err != nil {
				failed = errors.Join(failed, err)
			}
			continue
		}
		if err := e.Decode(&g); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		if err := s.replayTodoWake(ctx, box, e, g); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

func (s *Service) replayTodoWake(ctx context.Context, box todoruntime.Outbox, e todoruntime.Envelope, g supervisequeue.Signal) error {
	if e.Transport().Kind() == todoruntime.Leader() {
		landed, err := s.todoSessionReceipt(ctx, e.Transport())
		if err != nil {
			return err
		}
		if landed {
			return box.Ack(ctx, e)
		}
	}
	_, valid, retry := s.digestEntryForCurrentSignal(ctx, g, "")
	if retry {
		return nil
	}
	if !valid || !s.supervisionAllowed(ctx, g) {
		return stages.DropDelivery(ctx, box, e, namedClientID)
	}
	if s.externalRunFollowUpPaused(ctx, g) {
		return nil // the durable follow-up can resume once delivery is enabled again
	}
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	active, loaded := s.activeTodoDeliveries(ctx)
	if !loaded {
		return errors.New("supervision relay store unavailable")
	}
	if _, exists := active[e.Key()]; exists {
		return nil
	}
	b.mu.Lock()
	if b.sent[g.ID()] == g.Key {
		delete(b.sent, g.ID()) // this wake still belongs to the Outbox
	}
	b.mu.Unlock()
	s.signal(g)
	return nil
}

func (s *Service) todoSessionReceipt(ctx context.Context, to todoruntime.Transport) (bool, error) {
	ctx, cancel := context.WithTimeout(withLiveHistoryRead(ctx), relayCheckWait)
	defer cancel()
	var history struct{ Items []proto.Item }
	err := s.call(ctx, to.Machine(), DeviceSessionItems,
		map[string]any{"session_id": to.Session(), "turns": 3, "lazy_images": true}, &history)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(history.Items, func(it proto.Item) bool {
		return it.Role == "user" && !it.Queued && it.ClientMsgID == to.ID()
	}), nil
}

func (s *Service) beginTodoLeaderDelivery(ctx context.Context, lead todobook.TodoAgent, list []supervisequeue.Signal) (string, []todoruntime.Envelope, error) {
	if !slices.ContainsFunc(list, supervisequeue.Signal.HasTodoDelivery) {
		return "", nil, nil
	}
	box, ok := s.todoOutbox()
	if !ok {
		return "", nil, errors.New("to-do delivery store unavailable")
	}
	parts := []string{lead.MachineID, lead.SessionID}
	for _, g := range list {
		parts = append(parts, g.ID()+"\n"+g.Key)
	}
	slices.Sort(parts[2:])
	id := namedClientID(strings.Join(parts, "\x00"))
	to := todoruntime.NewTransport(todoruntime.Leader(), id, lead.MachineID, lead.SessionID)
	var attempts []todoruntime.Envelope
	for _, g := range list {
		for _, key := range g.Deliveries {
			e, found, err := box.Lookup(ctx, key)
			if err != nil {
				return "", nil, err
			}
			if !found || e.State() == todoruntime.Acked() {
				continue
			}
			attempt, won, err := box.Dispatch(ctx, e, to)
			if err != nil {
				return "", nil, err
			}
			if won {
				attempts = append(attempts, attempt)
			}
		}
	}
	return id, attempts, nil
}

func (s *Service) ackTodoLeaderDelivery(ctx context.Context, reply todoNodeReceipt, attempts []todoruntime.Envelope) error {
	if len(attempts) == 0 || reply.queued() || !reply.OK {
		return nil
	}
	if slices.ContainsFunc(attempts, func(e todoruntime.Envelope) bool { return e.Attempt() > 1 }) {
		if landed, err := s.todoSessionReceipt(ctx, attempts[0].Transport()); !landed {
			return err
		}
	}
	box, _ := s.todoOutbox()
	for _, e := range attempts {
		if err := box.Ack(context.WithoutCancel(ctx), e); err != nil {
			return err
		}
	}
	return nil
}
