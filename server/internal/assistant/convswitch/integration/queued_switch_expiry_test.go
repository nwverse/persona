package integration_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// passLimit bounds how long the switch book waits for a sweep pass. A pass that has only to find the queue held is over
// at once; the manager's own limits are longer (2 minutes for the book, 10 for the pass).
const passLimit = 45 * time.Second

// expiryWatch follows the one sweep pass that ends operation for being past its limit. The pass goes on with the
// conversation it has just given back (TestExpiredSwitchDrainsQueuedInputInSameSweepPass has an ordinary switch's
// message go to the source there). Its context is its own, and is done exactly when the pass returns, or when its own
// limit is over, which the context tells apart. The book sets the messages aside only after that, so whatever the pass
// does, it does with the messages still queued and the switch still open.
type expiryWatch struct {
	operation string
	started   chan struct{} // closed with pass set

	mu      sync.Mutex
	pass    context.Context
	ends    int
	found   bool     // the pass itself found a message queued
	kept    []string // the messages set aside, once the pass had returned
	trouble string
}

func (w *expiryWatch) ended(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ends++; w.ends == 1 {
		w.pass = ctx
		close(w.started)
	}
}

func (w *expiryWatch) foundInput(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.found = w.found || w.pass != nil && w.pass.Done() == ctx.Done()
}

// returned waits for the pass to return by itself.
func (w *expiryWatch) returned(ctx context.Context) error {
	err := func() error {
		limit := time.NewTimer(passLimit)
		defer limit.Stop()
		select {
		case <-w.started:
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			return errors.New("no pass ended the switch")
		}
		select {
		case <-w.pass.Done():
			if errors.Is(w.pass.Err(), context.DeadlineExceeded) {
				return errors.New("the pass that ended the switch ran into its own limit")
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			return errors.New("the pass that ended the switch did not return")
		}
	}()
	if err != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.trouble = err.Error()
	}
	return err
}

func (s *queuedSwitchStore) CancelConversationSwitch(ctx context.Context, machine, session, operation string, expectedEpoch int64, reason string) (bool, error) {
	cancelled, err := s.DB.CancelConversationSwitch(ctx, machine, session, operation, expectedEpoch, reason)
	if w := s.expiry.Load(); w != nil && cancelled && operation == w.operation {
		w.ended(ctx)
	}
	return cancelled, err
}

func (s *queuedSwitchStore) ConversationInputPending(ctx context.Context, machine, session string) (bool, error) {
	pending, err := s.DB.ConversationInputPending(ctx, machine, session)
	if w := s.expiry.Load(); w != nil && pending && err == nil {
		w.foundInput(ctx)
	}
	return pending, err
}

func (s *queuedSwitchStore) WithholdConversationInputs(ctx context.Context, machine, session string) ([]string, error) {
	w := s.expiry.Load()
	if w == nil {
		kept, err := s.DB.WithholdConversationInputs(ctx, machine, session)
		if err == nil {
			err = s.aside.Load().pass(ctx)
		}
		return kept, err
	}
	if err := w.returned(ctx); err != nil {
		return nil, err
	}
	kept, err := s.DB.WithholdConversationInputs(ctx, machine, session)
	if err == nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.kept = append(w.kept, kept...)
	}
	return kept, err
}

// The computer never confirms the new connection, so the switch ends at its limit. The sweep pass that ends it goes on
// with the conversation at once, and must not hand the kept messages to the earlier connection.
func TestQueuedSwitchPastItsLimitKeepsMessagesInTheSamePass(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	r.send("m1")
	r.send("m2")
	r.hub.callMu.Lock()
	r.hub.fail["assistant.segment.prepare"] = errors.New("the link was lost after the request went out")
	r.hub.callMu.Unlock()
	r.setTurn(proto.StatusIdle)
	r.until("the preparation to be in doubt", func() bool {
		var n int
		must(t, r.observer.QueryRow(t.Context(), `SELECT count(*) FROM conversation_switches WHERE operation_id='op-1' AND phase='in_doubt'`).Scan(&n))
		return n == 1
	})
	r.hub.callMu.Lock()
	delete(r.hub.fail, "assistant.segment.prepare")
	r.hub.callMu.Unlock()
	r.wantSent()
	var queued int
	must(t, r.observer.QueryRow(t.Context(), `SELECT count(*) FROM conversation_inputs WHERE client_msg_id IN ('m1','m2') AND state='queued'`).Scan(&queued))
	if queued != 2 {
		t.Fatalf("%d messages wait for the switch, want 2", queued)
	}

	w := &expiryWatch{operation: "op-1", started: make(chan struct{})}
	r.d.expiry.Store(w)
	tag, err := r.observer.Exec(t.Context(), `UPDATE conversation_switches SET created_at=now()-interval '1 hour' WHERE operation_id='op-1' AND phase='in_doubt'`)
	must(t, err)
	if tag.RowsAffected() != 1 {
		t.Fatalf("aged %d switches, want 1", tag.RowsAffected())
	}
	r.until("the switch to fail", func() bool {
		if got := r.deliveries(); len(got) > 0 {
			t.Fatalf("misdelivered: the pass that ended the switch sent %v", got)
		}
		w.mu.Lock()
		trouble := w.trouble
		w.mu.Unlock()
		if trouble != "" {
			t.Fatalf("not a finding about the product: %s", trouble)
		}
		st := r.state()
		return st.Waiting != nil && st.Waiting.Phase == "failed"
	})
	w.mu.Lock()
	ends, found, kept := w.ends, w.found, slices.Sorted(slices.Values(w.kept))
	w.mu.Unlock()
	if ends != 1 || !found || !slices.Equal(kept, []string{"m1", "m2"}) {
		t.Fatalf("the switch ended %d times, its pass found a message: %t, set aside after it: %v", ends, found, kept)
	}
	if st := r.state(); st.Epoch != 1 || st.Waiting.Error == "" || len(r.preparations()) != 0 {
		t.Fatalf("prepared %v: %+v", r.preparations(), st)
	}
	r.wantSent()
	r.wantUnsent("m1", "m2")

	// Only the owner sends them again, each once, on the connection the conversation runs on.
	r.retry("m1")
	r.retry("m1")
	r.wantSent("m1>busy-chat")
	r.wantUnsent("m2")
	if !r.retry("m1") {
		t.Fatal("a retry after the delivery is taken for a new one")
	}
	r.retry("m2")
	r.wantSent("m1>busy-chat", "m2>busy-chat")
	r.wantTexts()
}
