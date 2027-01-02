package work

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/db"
)

// sendsMemStore is the in-memory Setting/PutSetting store the sends are kept through. Values are stored as their JSON
// bytes, exactly as the real database keeps the setting, so decoding exercises the persisted format.
type sendsMemStore struct {
	mu   sync.Mutex
	data map[string][]byte
	puts int
}

func (m *sendsMemStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.data[key]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return false, err
	}
	return true, nil
}

func (m *sendsMemStore) PutSetting(_ context.Context, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[key] = b
	m.puts++
	return nil
}

func (m *sendsMemStore) agents(t *testing.T) []storedAgent {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	var list []storedAgent
	if b, ok := m.data[SendsOutKey]; ok {
		if err := json.Unmarshal(b, &list); err != nil {
			t.Fatalf("decode %s: %v", SendsOutKey, err)
		}
	}
	return list
}

type sendsTestHost struct {
	allow     bool
	ensureErr error
	reopen    func(context.Context, string) error
	runCtx    context.Context

	reopenCalls int
	followups   []string
	directives  []time.Time
	settles     int
}

func (h *sendsTestHost) Reopen(ctx context.Context, id string) error {
	h.reopenCalls++
	if h.reopen != nil {
		return h.reopen(ctx, id)
	}
	return nil
}

func (h *sendsTestHost) AllowSend(_ context.Context, _ string, _ todobook.Todo) bool { return h.allow }
func (h *sendsTestHost) Call(context.Context, string, string, any, any) error        { return nil }

func (h *sendsTestHost) Followup(_ context.Context, self, machine, session string) {
	h.followups = append(h.followups, self+"/"+machine+"/"+session)
}

func (h *sendsTestHost) Directive(_ context.Context, _, _, _ string, at time.Time) {
	h.directives = append(h.directives, at)
}

func (h *sendsTestHost) Settle(_ context.Context, _, _, _ string, _ *bool) TurnSettle {
	h.settles++
	return SettleLater
}

func (h *sendsTestHost) RunCtx() context.Context {
	if h.runCtx != nil {
		return h.runCtx
	}
	return context.Background()
}

func (h *sendsTestHost) BeginWork(context.Context, todobook.Todo, bool, bool, time.Time, ...time.Time) {
}
func (h *sendsTestHost) RefreshLogical()                    {}
func (h *sendsTestHost) EnsureLoaded(context.Context) error { return h.ensureErr }
func (h *sendsTestHost) OwnerWait(todobook.Todo) bool       { return false }
func (h *sendsTestHost) Canonical(machine string) string    { return machine }

func newSendsState(now *time.Time, host *sendsTestHost, store *sendsMemStore) *State {
	book := todobook.New(todobook.Config{})
	// With no store the inventory load initializes the empty row maps in memory; EnsureLoaded is faked separately.
	if _, err := book.LoadInventory(context.Background(), todobook.InventoryDeps{}); err != nil {
		panic(err)
	}
	return New(
		WithRows(func() *todobook.Book { return book }),
		WithJudging(&roundbind.Judging{}),
		WithTaken(&taskapp.TakenSends{}),
		WithStore(func() any { return store }),
		WithClock(func() time.Time { return *now }),
		WithLogf(func(string, ...any) {}),
		WithHost(host),
		WithRetryAfter(time.Hour),
	)
}

// seedClosedTask puts a hub-closed review task in the book, still linked to machine/session.
func seedClosedTask(t *testing.T, b *todobook.Book, id, machine, session string, doneAt time.Time) {
	t.Helper()
	b.AddRow(context.Background(), db.TodoRow{
		ID:        id,
		Origin:    "conversation-" + id,
		DoneAt:    &doneAt,
		DoneBy:    db.DoneByReview,
		CreatedAt: doneAt,
		UpdatedAt: doneAt,
	})
	if _, err := b.LinkAgent(context.Background(), todobook.NewAgentLinkRequest(
		todobook.WithAgentLinkRequestTodoID(id),
		todobook.WithAgentLinkRequestMachineID(machine),
		todobook.WithAgentLinkRequestSessionID(session),
		todobook.WithAgentLinkRequestAllowDone(true),
		todobook.WithAgentLinkRequestFixedLinkedAt(doneAt),
		todobook.WithAgentLinkRequestStoreLink(func(time.Time) ([]string, error) { return nil, nil }),
	)); err != nil {
		t.Fatalf("link agent for %s: %v", id, err)
	}
}

func assertSendsAgree(t *testing.T, s *State, store *sendsMemStore) {
	t.Helper()
	agents := store.agents(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(agents) != len(s.sendsOut) {
		t.Fatalf("persisted agents %d do not match memory %d: %+v", len(agents), len(s.sendsOut), agents)
	}
	byKey := map[[2]string]storedAgent{}
	for _, a := range agents {
		byKey[[2]string{a.Machine, a.Session}] = a
	}
	for key, o := range s.sendsOut {
		a, ok := byKey[key]
		if !ok {
			t.Fatalf("memory agent %v missing from persisted JSON", key)
		}
		if a.Held != o.held || !a.HeldAt.Equal(o.heldAt) || a.Ended != o.ended {
			t.Fatalf("held turn mismatch for %v: json=%+v memory held=%q heldAt=%v ended=%v", key, a, o.held, o.heldAt, o.ended)
		}
		if len(a.Sends) != len(o.notes) {
			t.Fatalf("send count mismatch for %v: json=%d memory=%d", key, len(a.Sends), len(o.notes))
		}
		for i, n := range o.notes {
			e := a.Sends[i]
			if e.Task != n.task || !e.DoneAt.Equal(n.doneAt) || !e.At.Equal(n.at) || !e.Until.Equal(n.until) || e.From != n.from {
				t.Fatalf("send %d mismatch for %v: json=%+v memory=%+v", i, key, e, storedSend{
					Task: n.task, DoneAt: n.doneAt, From: n.from, At: n.at, Until: n.until,
				})
			}
		}
	}
}

// TestOlderSendCannotClearReplacement: a late failure of an older ticket, a later acceptance, and pruning must act on
// pointer identity and on the acceptance time, never clearing the newer send that replaced it. The JSON the store
// keeps must match the in-memory state after every step.
func TestOlderSendCannotClearReplacement(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	host := &sendsTestHost{allow: true}
	store := &sendsMemStore{}
	s := newSendsState(&now, host, store)
	const mid, sid = "box", "session-1"
	d1 := now.Add(-time.Hour)
	seedClosedTask(t, s.rows(), "task1", mid, sid, d1)

	ctx := context.Background()
	older, err := s.NoteSend(ctx, "self", mid, sid, "task1", "more")
	if err != nil {
		t.Fatalf("older NoteSend: %v", err)
	}
	now = now.Add(time.Minute)
	newer, err := s.NoteSend(ctx, "self", mid, sid, "task1", "more")
	if err != nil {
		t.Fatalf("newer NoteSend: %v", err)
	}
	if !older.Reopens() || !newer.Reopens() {
		t.Fatal("both tickets should reopen the accepted task")
	}

	// A turn is held for the acceptance while both sends are out.
	s.mu.Lock()
	o := s.sendsOut[[2]string{mid, sid}]
	o.held, o.heldAt = "task1", d1
	s.mu.Unlock()

	// The older send fails late: only its own pointer goes; the newer pending send and the held turn stay.
	s.AnswerSend(ctx, older, errors.New("node refused it"))
	assertSendsAgree(t, s, store)
	agents := store.agents(t)
	if len(agents) != 1 || len(agents[0].Sends) != 1 {
		t.Fatalf("older failure must not clear the newer replacement: %+v", agents)
	}
	if got := agents[0].Sends[0].At; !got.Equal(newer.at) {
		t.Fatalf("persisted send at %v is the older one (%v)", got, older.at)
	}
	if agents[0].Held != "task1" {
		t.Fatalf("held turn lost after older failure: %+v", agents[0])
	}

	// Acceptance at acc answers every send noted before it: the newer one goes, and the held turn is let go.
	acc := now.Add(time.Minute)
	s.AcceptedSends(ctx, "task1", acc)
	assertSendsAgree(t, s, store)
	if got := store.agents(t); len(got) != 0 {
		t.Fatalf("acceptance must clear the earlier send and held turn: %+v", got)
	}

	// A send noted after the acceptance counts as ever.
	now = acc.Add(time.Minute)
	after, err := s.NoteSend(ctx, "self", mid, sid, "task1", "more")
	if err != nil {
		t.Fatalf("post-acceptance NoteSend: %v", err)
	}

	// The same acceptance event is delivered again late: strict Before keeps the later send.
	s.AcceptedSends(ctx, "task1", acc)
	if err := s.SaveSends(ctx); err != nil {
		t.Fatalf("saveSends: %v", err)
	}
	assertSendsAgree(t, s, store)
	agents = store.agents(t)
	if len(agents) != 1 || len(agents[0].Sends) != 1 || !agents[0].Sends[0].At.Equal(after.at) {
		t.Fatalf("a late duplicate acceptance cleared the newer send: %+v", agents)
	}

	// The task is accepted again on a later acceptance; pruning forgets the old send but keeps the current one and a
	// turn held for the current acceptance.
	d2 := d1.Add(2 * time.Hour)
	seedClosedTask(t, s.rows(), "task1", mid, sid, d2)
	now = now.Add(time.Minute)
	current, err := s.NoteSend(ctx, "self", mid, sid, "task1", "more")
	if err != nil {
		t.Fatalf("current NoteSend: %v", err)
	}
	s.mu.Lock()
	o = s.sendsOut[[2]string{mid, sid}]
	o.held, o.heldAt = "task1", d2
	s.mu.Unlock()
	s.pruneSends(ctx)
	if err := s.SaveSends(ctx); err != nil {
		t.Fatalf("saveSends after prune: %v", err)
	}
	assertSendsAgree(t, s, store)
	agents = store.agents(t)
	if len(agents) != 1 || len(agents[0].Sends) != 1 || !agents[0].Sends[0].At.Equal(current.at) {
		t.Fatalf("prune must keep the newer replacement: %+v", agents)
	}
	if agents[0].Held != "task1" || !agents[0].HeldAt.Equal(d2) {
		t.Fatalf("prune must not clear the replacement's held turn: %+v", agents[0])
	}
}

// TestSettlingSendSurvivesConcurrentPrune: while an answer is reopening the task (settling), a concurrent prune sees
// the held acceptance as stale because the task moved to a later acceptance; it must leave the held turn (and its later
// ended marker) alone, and the state must still be written through saveSends to the store.
func TestSettlingSendSurvivesConcurrentPrune(t *testing.T) {
	now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	host := &sendsTestHost{allow: true}
	reopenEntered := make(chan struct{}, 1)
	releaseReopen := make(chan struct{})
	host.reopen = func(_ context.Context, _ string) error {
		reopenEntered <- struct{}{}
		<-releaseReopen
		return nil
	}
	// context.DeadlineExceeded is classified unknown by callerror.SendUnknown.
	store := &sendsMemStore{}
	s := newSendsState(&now, host, store)
	const mid, sid = "box", "session-2"
	d1 := now.Add(-time.Hour)
	seedClosedTask(t, s.rows(), "task1", mid, sid, d1)

	ctx := context.Background()
	ticket, err := s.NoteSend(ctx, "self", mid, sid, "task1", "more")
	if err != nil {
		t.Fatalf("NoteSend: %v", err)
	}
	s.mu.Lock()
	o := s.sendsOut[[2]string{mid, sid}]
	o.held, o.heldAt = "task1", d1
	s.mu.Unlock()

	answered := make(chan struct{})
	go func() {
		defer close(answered)
		s.AnswerSend(ctx, ticket, context.DeadlineExceeded)
	}()
	select {
	case <-reopenEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("answer did not reach the reopen")
	}

	// The task moved to a later acceptance while the reopen was in flight.
	d2 := d1.Add(2 * time.Hour)
	seedClosedTask(t, s.rows(), "task1", mid, sid, d2)

	// Prune runs concurrently with settling; the held acceptance no longer matches the closed task.
	s.pruneSends(ctx)

	// A send for the current acceptance keeps the record (the old note was pruned as stale).
	now = now.Add(time.Minute)
	current, err := s.NoteSend(ctx, "self", mid, sid, "task1", "more")
	if err != nil {
		t.Fatalf("current NoteSend: %v", err)
	}

	// The turn ends while the answer is still taking it up; HoldEnd puts the end off. A false result here is reported
	// by the persisted-state assertion below with the mutation-specific message.
	if held := s.HoldEnd(ctx, mid, sid); !held {
		t.Errorf("HoldEnd must keep the settling turn held")
	}

	putsBefore := store.puts
	if err := s.SaveSends(ctx); err != nil {
		t.Fatalf("saveSends: %v", err)
	}
	if store.puts <= putsBefore {
		t.Fatal("saveSends did not call PutSetting")
	}
	assertSendsAgree(t, s, store)

	agents := store.agents(t)
	if len(agents) != 1 {
		t.Fatalf("prune lost settling turn: %+v", agents)
	}
	got := agents[0]
	if got.Held != "task1" || !got.HeldAt.Equal(d1) || !got.Ended || len(got.Sends) != 1 || !got.Sends[0].At.Equal(current.at) {
		t.Fatalf("prune lost settling turn: %+v", got)
	}

	close(releaseReopen)
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("AnswerSend did not finish after reopen release")
	}
}
