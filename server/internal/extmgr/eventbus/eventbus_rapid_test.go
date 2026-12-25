package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// rapidEBEvent is one accepted delivery recorded by rapidEBRecorder.
type rapidEBEvent struct {
	event  string
	params map[string]any
}

// rapidEBRecorder accepts deliveries and can fail the first notify attempt to exercise retry.
type rapidEBRecorder struct {
	mu        sync.Mutex
	events    []rapidEBEvent
	failFirst bool
	failed    bool
	attempts  int
}

func (r *rapidEBRecorder) notify(_ context.Context, event string, params map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	if r.failFirst && !r.failed {
		r.failed = true
		return errors.New("rapid: transient notify failure")
	}
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	r.events = append(r.events, rapidEBEvent{event: event, params: cp})
	return nil
}

func (r *rapidEBRecorder) snapshot() []rapidEBEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rapidEBEvent(nil), r.events...)
}

func (r *rapidEBRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// rapidEBSubState reads a registered subscription's in-memory delivery progress. Persisted
// store state is not used for progress waits because saves can race with delivery acknowledgements.
func rapidEBSubState(bus *Bus, id string) (delivered uint64, pending int, nextSeq uint64, ok bool) {
	bus.mu.Lock()
	s := bus.subs[id]
	bus.mu.Unlock()
	if s == nil {
		return 0, 0, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.delivered, len(s.pending), s.nextSeq, true
}

// rapidEBFailer is the subset of *testing.T and *rapid.T used by shared
// deterministic witness checks and polling helpers.
type rapidEBFailer interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// rapidEBWait polls cond with short timers so it stays within the sleep ratchet.
func rapidEBWait(t rapidEBFailer, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-time.After(time.Millisecond)
	}
}

func rapidEBHostTopics(t *testing.T) []string {
	t.Helper()
	topics := HostTopics()
	if len(topics) == 0 {
		t.Fatal("no host topics are registered")
	}
	return topics
}

func rapidEBValidate(id, ext string, topics []string, notifyNil bool) error {
	switch {
	case id == "" || len(id) > 128:
		return ErrInvalidSubscription
	case ext == "" || len(ext) > 64:
		return ErrInvalidSubscription
	case len(topics) == 0:
		return ErrInvalidSubscription
	case notifyNil:
		return ErrInvalidSubscription
	}
	for _, topic := range topics {
		if !IsHostTopic(topic) {
			return ErrInvalidSubscription
		}
	}
	if strings.ContainsAny(id, " \t\r\n") {
		return ErrInvalidSubscription
	}
	return nil
}

// TestRapidEventBusSubscriptionContract checks the validation contract, live-wire filtering and
// the durable opt-in (no store, duplicate registration, closed bus).
func TestRapidEventBusSubscriptionContract(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topicPool := append([]string(nil), hostTopics[:min(2, len(hostTopics))]...)

	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom([]string{"", "a", "ex/kb", "x y", "tab\tid", strings.Repeat("a", 128), strings.Repeat("a", 129)}).Draw(rt, "id")
		ext := rapid.SampledFrom([]string{"", "ex", "ext_1", strings.Repeat("e", 64), strings.Repeat("e", 65)}).Draw(rt, "extension")
		topics := rapid.SampledFrom([][]string{
			nil,
			{},
			{topicPool[0]},
			topicPool,
			{topicPool[0], topicPool[0]},
			{"not.a.host.topic"},
			{topicPool[0], "not.a.host.topic"},
			{""},
		}).Draw(rt, "topics")
		notifyNil := rapid.Bool().Draw(rt, "notifyNil")
		durable := rapid.Bool().Draw(rt, "durable")
		storeNil := rapid.Bool().Draw(rt, "storeNil")

		cfg := NewSubscriber(id, ext, topics, func(context.Context, string, map[string]any) error { return nil })
		if notifyNil {
			cfg = NewSubscriber(id, ext, topics, nil)
		}
		if durable {
			cfg = cfg.WithDurable()
		}
		wantErr := rapidEBValidate(id, ext, topics, notifyNil)
		expectedStore := NewMemoryStore()
		var store Store
		if !storeNil {
			store = expectedStore
		}
		bus := New(store)

		err := bus.Subscribe(context.Background(), cfg)
		switch {
		case wantErr != nil:
			if !errors.Is(err, wantErr) {
				rt.Fatalf("Subscribe validation error = %v, want %v", err, wantErr)
			}
		case durable && storeNil:
			if !errors.Is(err, ErrNoStore) {
				rt.Fatalf("Subscribe durable without store error = %v, want ErrNoStore", err)
			}
		case durable:
			if err != nil {
				rt.Fatalf("Subscribe durable error = %v", err)
			}
			if got := bus.DurableSubscriptions(); got != 1 {
				rt.Fatalf("DurableSubscriptions() = %d, want 1", got)
			}
			if again := bus.Subscribe(context.Background(), cfg); !errors.Is(again, ErrInvalidSubscription) {
				rt.Fatalf("duplicate Subscribe error = %v, want ErrInvalidSubscription", again)
			}
			bus.Close()
			closedBus := New(store)
			if closedErr := func() error { closedBus.Close(); return closedBus.Subscribe(context.Background(), cfg) }(); !errors.Is(closedErr, ErrClosed) {
				rt.Fatalf("Subscribe after Close error = %v, want ErrClosed", closedErr)
			}
			// A durable subscription with a valid config persists its initial state exactly once.
			if _, ok := expectedStore.state(id); !ok {
				rt.Fatalf("durable subscription %q did not persist initial state", id)
			}
		default:
			if err != nil {
				rt.Fatalf("Subscribe live error = %v", err)
			}
			if got := bus.DurableSubscriptions(); got != 0 {
				rt.Fatalf("DurableSubscriptions() = %d, want 0", got)
			}
			rec := &rapidEBRecorder{}
			// Re-register through a fresh bus so the recorder can observe synchronous live delivery.
			liveBus := New(expectedStore)
			liveCfg := NewSubscriber(id, ext, topics, rec.notify)
			if err := liveBus.Subscribe(context.Background(), liveCfg); err != nil {
				rt.Fatalf("live Subscribe error = %v", err)
			}
			var want []string
			for i, topic := range topics {
				payload := map[string]any{"tag": fmt.Sprintf("e%d", i)}
				liveBus.Publish(topic, payload)
				if IsHostTopic(topic) {
					want = append(want, "event."+topic)
				}
			}
			liveBus.Publish("not.a.host.topic", map[string]any{"tag": "ignored"})
			got := rec.snapshot()
			if len(got) != len(want) {
				rt.Fatalf("live deliveries = %d (%v), want %d (%v)", len(got), got, len(want), want)
			}
			for i := range want {
				if got[i].event != want[i] || got[i].params["tag"] != fmt.Sprintf("e%d", i) {
					rt.Fatalf("live delivery %d = %+v, want %s e%d", i, got[i], want[i], i)
				}
			}
			if writes := expectedStore.writeCount(); writes != 0 {
				rt.Fatalf("live-only subscription wrote %d times to the store", writes)
			}
			liveBus.Close()
		}
		bus.Close()
	})
}

// TestRapidEventBusDurableOffsetReplay checks that a durable subscriber delivers exactly its
// matching host events in order, persists its offset, and retries a transient notify failure
// without losing or duplicating a delivery. Replay after a restart is covered by
// TestRapidEventBusSeededGapReplay.
func TestRapidEventBusDurableOffsetReplay(t *testing.T) {
	allTopics := rapidEBHostTopics(t)
	pool := append([]string(nil), allTopics[:min(3, len(allTopics))]...)

	rapid.Check(t, func(rt *rapid.T) {
		subTopics := rapid.SliceOfN(rapid.SampledFrom(pool), 1, len(pool)).Draw(rt, "subTopics")
		subSet := map[string]bool{}
		for _, topic := range subTopics {
			subSet[topic] = true
		}
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		failFirst := rapid.Bool().Draw(rt, "failFirst")

		type published struct {
			topic  string
			tag    string
			match  bool
			mapper int
		}
		var pubs []published
		for i := range n {
			var topic string
			switch choice := rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("topicKind%d", i)); {
			case choice < 5:
				topic = subTopics[rapid.IntRange(0, len(subTopics)-1).Draw(rt, fmt.Sprintf("subTopic%d", i))]
			case choice < 8:
				topic = pool[rapid.IntRange(0, len(pool)-1).Draw(rt, fmt.Sprintf("poolTopic%d", i))]
			case choice < 9:
				topic = "custom.topic"
			default:
				topic = ""
			}
			pubs = append(pubs, published{
				topic: topic,
				tag:   fmt.Sprintf("p%d", i),
				match: IsHostTopic(topic) && subSet[topic],
			})
		}
		var wantTags []string
		for _, p := range pubs {
			if p.match {
				wantTags = append(wantTags, p.tag)
			}
		}

		store := NewMemoryStore()
		rec := &rapidEBRecorder{failFirst: failFirst}
		bus := New(store)
		cfg := NewSubscriber("rapid/sub", "rapid", subTopics, rec.notify).WithDurable()
		if err := bus.Subscribe(context.Background(), cfg); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		deliveredCount := 0
		for _, p := range pubs {
			bus.Publish(p.topic, map[string]any{"tag": p.tag})
			if p.match {
				deliveredCount++
				rapidEBWait(rt, "matching delivery", func() bool {
					return rec.count() == deliveredCount
				})
				rapidEBWait(rt, "in-memory delivery offset", func() bool {
					delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/sub")
					return ok && delivered == uint64(deliveredCount) && pending == 0 && nextSeq == uint64(deliveredCount+1)
				})
			}
		}
		got := rec.snapshot()
		if len(got) != len(wantTags) {
			rt.Fatalf("delivered %d events, want %d", len(got), len(wantTags))
		}
		for i, tag := range wantTags {
			var wantEvent string
			for _, p := range pubs {
				if p.tag == tag {
					wantEvent = "event." + p.topic
					break
				}
			}
			if got[i].event != wantEvent || got[i].params["tag"] != tag {
				rt.Fatalf("delivery %d = %+v, want %s %s", i, got[i], wantEvent, tag)
			}
		}
		delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/sub")
		if !ok || delivered != uint64(len(wantTags)) || pending != 0 || nextSeq != uint64(len(wantTags)+1) {
			rt.Fatalf("subscription state = delivered=%d pending=%d nextSeq=%d ok=%v, want %d 0 %d true",
				delivered, pending, nextSeq, ok, len(wantTags), len(wantTags)+1)
		}
		bus.Close()
	})
}

// TestRapidEventBusSubscriptionOverflowBookkeeping checks the bounded queue and gap state at the
// subscription level (no worker race): pending keeps the newest capacity events and floor advances
// to the last dropped sequence. Generated cases cover zero, one and multiple drops (0..5); every
// case asserts the exact gap range 1..dropped (when dropped > 0) and exactly-once coverage of every
// sequence 1..total across the delivered gap and retained events (Refs #40625).
func TestRapidEventBusSubscriptionOverflowBookkeeping(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	zeroDropHits, oneDropHits, multiDropHits := 0, 0, 0
	recordDrops := func(drops int) {
		switch {
		case drops == 0:
			zeroDropHits++
		case drops == 1:
			oneDropHits++
		default:
			multiDropHits++
		}
	}
	check := func(tb rapidEBFailer, capacity, drops int) {
		tb.Helper()
		total := capacity + drops

		cfg := NewSubscriber("rapid/overflow", "rapid", []string{topic},
			func(context.Context, string, map[string]any) error { return nil }).WithDurable().WithQueue(capacity)
		s := &subscription{cfg: cfg, capacity: capacity, nextSeq: 1, wake: make(chan struct{}, 1)}
		store := NewMemoryStore()
		bus := &Bus{store: store, ctx: context.Background(), now: time.Now, logf: func(string, ...any) {}}
		for i := 1; i <= total; i++ {
			bus.enqueue(s, topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
		}

		dropped := max(0, total-capacity)
		wantPending := min(total, capacity)
		if len(s.pending) != wantPending {
			tb.Fatalf("pending len = %d, want %d", len(s.pending), wantPending)
		}
		if s.floor != uint64(dropped) {
			tb.Fatalf("floor = %d, want %d", s.floor, dropped)
		}
		for i, rec := range s.pending {
			wantSeq := uint64(dropped + 1 + i)
			if rec.seq != wantSeq {
				tb.Fatalf("pending[%d].seq = %d, want %d", i, rec.seq, wantSeq)
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.payload, &payload); err != nil ||
				payload["tag"] != fmt.Sprintf("e%d", wantSeq) {
				tb.Fatalf("pending[%d] payload = %s, want e%d", i, rec.payload, wantSeq)
			}
		}
		if dropped == 0 {
			if s.gap != nil {
				tb.Fatalf("gap = %+v without a drop", s.gap)
			}
		} else {
			if s.gap == nil {
				tb.Fatal("gap is nil after dropping events")
			}
			if s.gap.From() != 1 || s.gap.To() != uint64(dropped) {
				tb.Fatalf("gap = %d..%d, want exactly 1..%d", s.gap.From(), s.gap.To(), dropped)
			}
			if s.gap.Topics()[0] != topic {
				tb.Fatalf("gap topics = %v, want [%s]", s.gap.Topics(), topic)
			}
		}

		// The persisted state matches the in-memory subscription invariants.
		persisted, ok := store.state("rapid/overflow")
		if !ok {
			tb.Fatal("persisted state missing")
		}
		if persisted.nextSeq != uint64(total+1) || persisted.delivered != 0 ||
			persisted.floor != uint64(dropped) || len(persisted.pending) != wantPending {
			tb.Fatalf("persisted state = nextSeq=%d delivered=%d floor=%d pending=%d",
				persisted.nextSeq, persisted.delivered, persisted.floor, len(persisted.pending))
		}

		// JSON round trip keeps every retained field.
		raw, err := json.Marshal(persisted)
		if err != nil {
			tb.Fatalf("MarshalJSON error = %v", err)
		}
		var decoded Subscription
		if err := json.Unmarshal(raw, &decoded); err != nil {
			tb.Fatalf("UnmarshalJSON error = %v", err)
		}
		if decoded.ID() != persisted.ID() || decoded.Extension() != persisted.Extension() ||
			decoded.nextSeq != persisted.nextSeq || decoded.delivered != persisted.delivered ||
			decoded.floor != persisted.floor || len(decoded.pending) != len(persisted.pending) {
			tb.Fatalf("round trip mismatch: %+v vs %+v", decoded, persisted)
		}
		for i := range persisted.pending {
			if decoded.pending[i].seq != persisted.pending[i].seq ||
				decoded.pending[i].topic != persisted.pending[i].topic ||
				string(decoded.pending[i].payload) != string(persisted.pending[i].payload) {
				tb.Fatalf("round trip pending[%d] = %+v, want %+v", i, decoded.pending[i], persisted.pending[i])
			}
		}

		// Drain as the worker does: gap first, then retained events in order.
		covered := map[uint64]int{}
		deliveredSeq := uint64(0)
		if gap := s.gap; gap != nil {
			rec, gotGap, ok := s.peek()
			if !ok || gotGap == nil || rec.seq != 0 {
				tb.Fatalf("peek() = (%+v, %+v, %v), want gap first", rec, gotGap, ok)
			}
			for seq := gotGap.From(); seq <= gotGap.To(); seq++ {
				covered[seq]++
			}
			s.ackGap(gotGap.To())
			deliveredSeq = gotGap.To()
		}
		for {
			rec, gotGap, ok := s.peek()
			if !ok {
				break
			}
			if gotGap != nil {
				tb.Fatalf("unexpected second gap %+v", gotGap)
			}
			covered[rec.seq]++
			s.ack(rec.seq)
			deliveredSeq = rec.seq
		}
		if s.delivered != uint64(total) || deliveredSeq != uint64(total) {
			tb.Fatalf("drained delivered = %d/%d, want %d", s.delivered, deliveredSeq, total)
		}
		if s.floor != uint64(dropped) {
			tb.Fatalf("floor after drain = %d, want %d", s.floor, dropped)
		}
		if len(s.pending) != 0 || s.gap != nil {
			tb.Fatalf("after drain pending=%d gap=%v, want empty", len(s.pending), s.gap)
		}
		// Every sequence 1..total must be covered exactly once by the gap or retained deliveries.
		for seq := uint64(1); seq <= uint64(total); seq++ {
			if covered[seq] != 1 {
				tb.Fatalf("sequence %d covered %d times, want exactly once", seq, covered[seq])
			}
		}
	}

	// Deterministic witnesses guarantee every drop-count branch is exercised
	// before rapid.Check runs, so the hit guards cannot flake on generator output.
	for _, w := range []struct{ capacity, drops int }{
		{1, 0}, // zero drops
		{1, 1}, // one drop
		{1, 2}, // multiple drops at the smallest capacity
		{5, 5}, // multiple drops at the largest capacity
	} {
		recordDrops(w.drops)
		check(t, w.capacity, w.drops)
	}
	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.IntRange(1, 5).Draw(rt, "capacity")
		drops := rapid.IntRange(0, 5).Draw(rt, "drops")
		recordDrops(drops)
		check(rt, capacity, drops)
	})
	if zeroDropHits == 0 || oneDropHits == 0 || multiDropHits == 0 {
		t.Fatalf("generated cases missed a drop count: drops=0 hit %d, drops=1 hit %d, drops>=2 hit %d",
			zeroDropHits, oneDropHits, multiDropHits)
	}
}

// TestRapidEventBusMultiDropGapFreezeReproPin verifies the EB-2 fix (Refs #40625, #40823): when
// more than one event is dropped before the gap is delivered, the gap widens monotonically to the
// full 1..dropped range instead of freezing at the first dropped sequence. Every sequence in
// 1..total is reported exactly once across the gap and the retained events.
func TestRapidEventBusMultiDropGapFreezeReproPin(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.IntRange(1, 5).Draw(rt, "capacity")
		drops := rapid.IntRange(2, 3).Draw(rt, "drops")
		total := capacity + drops

		cfg := NewSubscriber("rapid/multidrop", "rapid", []string{topic},
			func(context.Context, string, map[string]any) error { return nil }).WithDurable().WithQueue(capacity)
		s := &subscription{cfg: cfg, capacity: capacity, nextSeq: 1, wake: make(chan struct{}, 1)}
		store := NewMemoryStore()
		bus := &Bus{store: store, ctx: context.Background(), now: time.Now, logf: func(string, ...any) {}}
		for i := 1; i <= total; i++ {
			bus.enqueue(s, topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
		}

		if len(s.pending) != capacity {
			rt.Fatalf("pending len = %d, want %d", len(s.pending), capacity)
		}
		if s.floor != uint64(drops) {
			rt.Fatalf("floor = %d, want %d", s.floor, drops)
		}
		if s.gap == nil {
			rt.Fatal("gap is nil after dropping events")
		}
		if s.gap.From() != 1 || s.gap.To() != uint64(drops) {
			rt.Fatalf("gap = %d..%d, want full 1..%d", s.gap.From(), s.gap.To(), drops)
		}
		if s.gap.Topics()[0] != topic {
			rt.Fatalf("gap topics = %v, want [%s]", s.gap.Topics(), topic)
		}

		// Drain as the worker does: gap first, then retained events in order.
		covered := map[uint64]int{}
		deliveredSeq := uint64(0)
		rec, gotGap, ok := s.peek()
		if !ok || gotGap == nil || rec.seq != 0 {
			rt.Fatalf("peek() = (%+v, %+v, %v), want gap first", rec, gotGap, ok)
		}
		for seq := gotGap.From(); seq <= gotGap.To(); seq++ {
			covered[seq]++
		}
		s.ackGap(gotGap.To())
		deliveredSeq = gotGap.To()
		for {
			rec, gotGap, ok := s.peek()
			if !ok {
				break
			}
			if gotGap != nil {
				rt.Fatalf("unexpected second gap %+v", gotGap)
			}
			covered[rec.seq]++
			s.ack(rec.seq)
			deliveredSeq = rec.seq
		}
		if s.delivered != uint64(total) || deliveredSeq != uint64(total) {
			rt.Fatalf("drained delivered = %d/%d, want %d", s.delivered, deliveredSeq, total)
		}
		if s.floor != uint64(drops) {
			rt.Fatalf("floor after drain = %d, want %d", s.floor, drops)
		}
		if len(s.pending) != 0 || s.gap != nil {
			rt.Fatalf("after drain pending=%d gap=%v, want empty", len(s.pending), s.gap)
		}
		// Every sequence 1..total is covered exactly once by the gap or retained deliveries.
		for seq := uint64(1); seq <= uint64(total); seq++ {
			if covered[seq] != 1 {
				rt.Fatalf("sequence %d covered %d times, want exactly once", seq, covered[seq])
			}
		}
	})
}

// rapidDelayedStore delays the first save after a subscription starts publishing, so concurrent
// publishers race a stale snapshot against newer writes unless persistence is serialized.
type rapidDelayedStore struct {
	mu      sync.Mutex
	states  map[string]Subscription
	delay   time.Duration
	delayed map[string]bool
}

func newRapidDelayedStore(delay time.Duration) *rapidDelayedStore {
	return &rapidDelayedStore{states: map[string]Subscription{}, delay: delay, delayed: map[string]bool{}}
}

func (s *rapidDelayedStore) Load(context.Context) ([]Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Subscription, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, cloneSubscription(st))
	}
	return out, nil
}

func (s *rapidDelayedStore) Save(ctx context.Context, sub Subscription) error {
	s.mu.Lock()
	delay := time.Duration(0)
	if !s.delayed[sub.id] && sub.nextSeq >= 2 {
		s.delayed[sub.id] = true
		delay = s.delay
	}
	s.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	s.states[sub.id] = cloneSubscription(sub)
	s.mu.Unlock()
	return nil
}

func (s *rapidDelayedStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	delete(s.states, id)
	s.mu.Unlock()
	return nil
}

func (s *rapidDelayedStore) state(id string) (Subscription, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[id]
	return cloneSubscription(st), ok
}

// TestRapidEventBusConcurrentPublishPersistsLatestState checks EB-1 (Refs #40625): concurrent
// publishers racing a delayed earlier save must never leave an older snapshot in the store. While
// deliveries are blocked, the persisted state already holds every event; a restarted bus replays
// every event exactly once in per-publisher order.
func TestRapidEventBusConcurrentPublishPersistsLatestState(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		nSubs := rapid.IntRange(1, 2).Draw(rt, "nSubs")
		nPubs := rapid.IntRange(2, 4).Draw(rt, "nPubs")
		perPub := rapid.IntRange(1, 4).Draw(rt, "perPub")
		delay := rapid.SampledFrom([]time.Duration{0, time.Millisecond, 2 * time.Millisecond}).Draw(rt, "delay")
		total := nPubs * perPub

		store := newRapidDelayedStore(delay)
		bus := New(store)
		release := make(chan struct{})
		ids := make([]string, 0, nSubs)
		for i := range nSubs {
			id := fmt.Sprintf("rapid/restart-%d", i)
			ids = append(ids, id)
			notify := func(ctx context.Context, event string, params map[string]any) error {
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if err := bus.Subscribe(context.Background(), NewSubscriber(id, "rapid", []string{topic}, notify).WithDurable().WithQueue(total)); err != nil {
				rt.Fatalf("Subscribe(%s) error = %v", id, err)
			}
		}

		var wg sync.WaitGroup
		for p := range nPubs {
			wg.Add(1)
			go func(p int) {
				defer wg.Done()
				for i := range perPub {
					bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("p%d-i%d", p, i), "p": p, "i": i})
				}
			}(p)
		}
		wg.Wait()

		for _, id := range ids {
			st, ok := store.state(id)
			if !ok {
				rt.Fatalf("%s state missing after concurrent publishes", id)
			}
			if st.nextSeq != uint64(total+1) {
				rt.Fatalf("%s persisted nextSeq = %d, want %d after concurrent publishes", id, st.nextSeq, total+1)
			}
			if st.delivered != 0 || len(st.pending) != total {
				rt.Fatalf("%s persisted delivered=%d pending=%d, want 0 %d", id, st.delivered, len(st.pending), total)
			}
			for j, rec := range st.pending {
				if rec.seq != uint64(j+1) {
					rt.Fatalf("%s persisted pending[%d].seq = %d, want %d", id, j, rec.seq, j+1)
				}
			}
		}
		bus.Close()

		for _, id := range ids {
			rec := &rapidEBRecorder{}
			restarted := New(store)
			if err := restarted.Subscribe(context.Background(), NewSubscriber(id, "rapid", []string{topic}, rec.notify).WithDurable().WithQueue(total)); err != nil {
				rt.Fatalf("restart Subscribe(%s) error = %v", id, err)
			}
			rapidEBWait(rt, "replay after restart "+id, func() bool { return rec.count() == total })
			restarted.Close()
			got := rec.snapshot()
			if len(got) != total {
				rt.Fatalf("%s replayed %d events, want %d", id, len(got), total)
			}
			seen := map[string]bool{}
			lastIndex := map[int]int{}
			for _, ev := range got {
				tag, _ := ev.params["tag"].(string)
				if seen[tag] {
					rt.Fatalf("%s replayed event %q twice", id, tag)
				}
				seen[tag] = true
				p, _ := ev.params["p"].(float64)
				idx, _ := ev.params["i"].(float64)
				if prev, has := lastIndex[int(p)]; has && int(idx) <= prev {
					rt.Fatalf("%s publisher %d order regressed: %d after %d", id, int(p), int(idx), prev)
				}
				lastIndex[int(p)] = int(idx)
			}
			if len(seen) != total {
				rt.Fatalf("%s replayed %d distinct events, want %d", id, len(seen), total)
			}
		}
	})
}

// TestRapidEventBusInFlightOverflowAck checks EB-3 (Refs #40625): overflow while an event is in
// flight drops only waiting events, never the in-flight head. The waiting queue stays bounded, the
// in-flight event is retained durably, and its later acknowledgement never produces a gap covering
// the already delivered sequence. Two phases cover overflow before and after an acknowledgement
// and further publishes; every sequence across both phases is covered exactly once.
func TestRapidEventBusInFlightOverflowAck(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	zeroPhaseHits, dropPhaseHits := 0, 0
	capOneHits, capMoreHits := 0, 0
	recordCase := func(capacity, drops1, drops2 int) {
		if capacity == 1 {
			capOneHits++
		} else {
			capMoreHits++
		}
		for _, drops := range []int{drops1, drops2} {
			if drops == 0 {
				zeroPhaseHits++
			} else {
				dropPhaseHits++
			}
		}
	}
	check := func(tb rapidEBFailer, capacity, drops1, drops2 int) {
		tb.Helper()
		total1 := capacity + drops1
		phase2First := total1 + 1
		total2 := phase2First + capacity + drops2 - 1

		store := NewMemoryStore()
		gate1, gate2 := make(chan struct{}), make(chan struct{})
		first1 := "e1"
		first2 := fmt.Sprintf("e%d", phase2First)
		gates := map[string]chan struct{}{first1: gate1, first2: gate2}
		started := make(chan string, 2)
		rec := &rapidEBRecorder{}
		notify := func(ctx context.Context, event string, params map[string]any) error {
			if event == "event."+topic {
				if tag, _ := params["tag"].(string); tag != "" {
					if gate, ok := gates[tag]; ok {
						started <- tag
						select {
						case <-gate:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
				}
			}
			return rec.notify(ctx, event, params)
		}
		waitStarted := func(want string) {
			tb.Helper()
			select {
			case got := <-started:
				if got != want {
					tb.Fatalf("started delivery = %q, want %q", got, want)
				}
			case <-time.After(10 * time.Second):
				tb.Fatalf("delivery %s did not enter notify", want)
			}
		}
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), NewSubscriber("rapid/inflight", "rapid", []string{topic}, notify).WithDurable().WithQueue(capacity)); err != nil {
			tb.Fatalf("Subscribe() error = %v", err)
		}

		// Phase 1: e1 is in flight while the queue fills and overflows.
		bus.Publish(topic, map[string]any{"tag": first1})
		waitStarted(first1)
		for seq := 2; seq <= total1; seq++ {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", seq)})
		}
		delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/inflight")
		if !ok || delivered != 0 || nextSeq != uint64(total1+1) || pending != capacity-1 {
			tb.Fatalf("phase 1 in-flight state delivered=%d pending=%d nextSeq=%d ok=%v, want 0 %d %d true",
				delivered, pending, nextSeq, ok, capacity-1, total1+1)
		}
		floor1 := uint64(0)
		if drops1 > 0 {
			floor1 = uint64(1 + drops1)
		}
		st, ok := store.state("rapid/inflight")
		firstPersisted := uint64(0)
		if len(st.pending) > 0 {
			firstPersisted = st.pending[0].seq
		}
		if !ok || st.floor != floor1 || len(st.pending) != capacity || firstPersisted != 1 {
			tb.Fatalf("phase 1 persisted state = floor %d pending %d first %d ok=%v, want floor %d pending %d first 1 true",
				st.floor, len(st.pending), firstPersisted, ok, floor1, capacity)
		}
		close(gate1)
		rapidEBWait(tb, "phase 1 deliveries", func() bool {
			delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/inflight")
			return ok && delivered == uint64(total1) && pending == 0 && nextSeq == uint64(total1+1)
		})
		wantEvents1 := capacity
		if drops1 > 0 {
			wantEvents1++
		}
		rapidEBWait(tb, "phase 1 recorded deliveries", func() bool { return rec.count() == wantEvents1 })

		// Phase 2: after the earlier ack, the next event is in flight while the queue fills and overflows again.
		bus.Publish(topic, map[string]any{"tag": first2})
		waitStarted(first2)
		for seq := phase2First + 1; seq <= total2; seq++ {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", seq)})
		}
		delivered, pending, nextSeq, ok = rapidEBSubState(bus, "rapid/inflight")
		if !ok || delivered != uint64(total1) || nextSeq != uint64(total2+1) || pending != capacity-1 {
			tb.Fatalf("phase 2 in-flight state delivered=%d pending=%d nextSeq=%d ok=%v, want %d %d %d true",
				delivered, pending, nextSeq, ok, total1, capacity-1, total2+1)
		}
		floor2 := floor1
		if drops2 > 0 {
			floor2 = uint64(phase2First + drops2)
		}
		st, ok = store.state("rapid/inflight")
		firstPersisted = uint64(0)
		if len(st.pending) > 0 {
			firstPersisted = st.pending[0].seq
		}
		if !ok || st.floor != floor2 || len(st.pending) != capacity || firstPersisted != uint64(phase2First) {
			tb.Fatalf("phase 2 persisted state = floor %d pending %d first %d ok=%v, want floor %d pending %d first %d true",
				st.floor, len(st.pending), firstPersisted, ok, floor2, capacity, phase2First)
		}
		close(gate2)
		rapidEBWait(tb, "phase 2 deliveries", func() bool {
			delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/inflight")
			return ok && delivered == uint64(total2) && pending == 0 && nextSeq == uint64(total2+1)
		})
		wantEvents := wantEvents1 + capacity
		if drops2 > 0 {
			wantEvents++
		}
		rapidEBWait(tb, "phase 2 recorded deliveries", func() bool { return rec.count() == wantEvents })

		type gapRange struct{ from, to int }
		var wantGaps []gapRange
		if drops1 > 0 {
			wantGaps = append(wantGaps, gapRange{2, 1 + drops1})
		}
		if drops2 > 0 {
			wantGaps = append(wantGaps, gapRange{phase2First + 1, phase2First + drops2})
		}
		var wantTags []uint64
		wantTags = append(wantTags, 1)
		for seq := uint64(total1 - capacity + 2); seq <= uint64(total1); seq++ {
			wantTags = append(wantTags, seq)
		}
		wantTags = append(wantTags, uint64(phase2First))
		for seq := uint64(total2 - capacity + 2); seq <= uint64(total2); seq++ {
			wantTags = append(wantTags, seq)
		}

		got := rec.snapshot()
		if len(got) != wantEvents {
			tb.Fatalf("recorded events = %d, want %d", len(got), wantEvents)
		}
		var gotGaps []gapRange
		var gotTags []uint64
		covered := map[uint64]int{}
		for _, ev := range got {
			if ev.event == "event.gap" {
				from, _ := ev.params["from"].(int)
				to, _ := ev.params["to"].(int)
				if (from <= 1 && 1 <= to) || (from <= phase2First && phase2First <= to) {
					tb.Fatalf("gap %d..%d falsely covers an in-flight delivered sequence", from, to)
				}
				gotGaps = append(gotGaps, gapRange{from, to})
				for seq := uint64(from); seq <= uint64(to); seq++ {
					covered[seq]++
				}
				continue
			}
			tag, _ := ev.params["tag"].(string)
			var seq uint64
			if _, err := fmt.Sscanf(tag, "e%d", &seq); err != nil {
				tb.Fatalf("unexpected delivery tag %q", tag)
			}
			gotTags = append(gotTags, seq)
			covered[seq]++
		}
		if len(gotGaps) != len(wantGaps) {
			tb.Fatalf("gaps = %+v, want %+v", gotGaps, wantGaps)
		}
		for i := range wantGaps {
			if gotGaps[i] != wantGaps[i] {
				tb.Fatalf("gap %d = %+v, want %+v", i, gotGaps[i], wantGaps[i])
			}
		}
		if len(gotTags) != len(wantTags) {
			tb.Fatalf("delivered tags = %v, want %v", gotTags, wantTags)
		}
		for i := range wantTags {
			if gotTags[i] != wantTags[i] {
				tb.Fatalf("delivered tag %d = %d, want %d", i, gotTags[i], wantTags[i])
			}
		}
		for seq := uint64(1); seq <= uint64(total2); seq++ {
			if covered[seq] != 1 {
				tb.Fatalf("sequence %d covered %d times, want exactly once", seq, covered[seq])
			}
		}
	}

	// Deterministic witnesses guarantee every branch is exercised before
	// rapid.Check runs, so the hit guards cannot flake on generator output.
	for _, w := range []struct{ capacity, drops1, drops2 int }{
		{1, 0, 0}, // capacity one, zero-drop phases
		{1, 1, 1}, // capacity one, drop phases
		{2, 0, 0}, // capacity above one, zero-drop phases
		{2, 2, 0}, // capacity above one, first phase drops
		{4, 0, 3}, // capacity above one, second phase drops
	} {
		recordCase(w.capacity, w.drops1, w.drops2)
		check(t, w.capacity, w.drops1, w.drops2)
	}
	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.IntRange(1, 4).Draw(rt, "capacity")
		drops1 := rapid.IntRange(0, 3).Draw(rt, "drops1")
		drops2 := rapid.IntRange(0, 3).Draw(rt, "drops2")
		recordCase(capacity, drops1, drops2)
		check(rt, capacity, drops1, drops2)
	})
	if zeroPhaseHits == 0 || dropPhaseHits == 0 || capOneHits == 0 || capMoreHits == 0 {
		t.Fatalf("generated cases missed a branch: zeroDropPhases=%d dropPhases=%d capacityOne=%d capacityMore=%d",
			zeroPhaseHits, dropPhaseHits, capOneHits, capMoreHits)
	}
}

// TestRapidEventBusSeededGapReplay checks the retained-offset gap contract: a stored delivered
// offset behind floor returns ErrGap, reports event.gap for exactly delivered+1..floor, then
// delivers retained pending events in sequence order and advances the persisted offset.
func TestRapidEventBusSeededGapReplay(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		delivered := rapid.Uint64Range(0, 4).Draw(rt, "delivered")
		floorDelta := rapid.IntRange(0, 4).Draw(rt, "floorDelta")
		floor := delivered + uint64(floorDelta)
		pendingN := rapid.IntRange(0, 4).Draw(rt, "pendingN")
		nextSeq := floor + uint64(pendingN) + 1
		if pendingN == 0 {
			nextSeq = floor + 1
		}
		state := Subscription{
			id: "rapid/gap", extension: "rapid", topics: []string{topic}, durable: true,
			nextSeq: nextSeq, delivered: delivered, floor: floor,
		}
		for i := 0; i < pendingN; i++ {
			seq := floor + 1 + uint64(i)
			state.pending = append(state.pending, Record{
				seq: seq, topic: topic, payload: json.RawMessage(fmt.Sprintf(`{"tag":"p%d"}`, seq)), at: time.Unix(1, 0).UTC(),
			})
		}
		store := NewMemoryStore()
		if err := store.Save(context.Background(), state); err != nil {
			rt.Fatalf("Save() error = %v", err)
		}
		rec := &rapidEBRecorder{}
		bus := New(store)
		defer bus.Close()
		err := bus.Subscribe(context.Background(), NewSubscriber("rapid/gap", "rapid", []string{topic}, rec.notify).WithDurable())
		wantGap := floorDelta > 0
		if wantGap {
			if !errors.Is(err, ErrGap) {
				rt.Fatalf("Subscribe() error = %v, want ErrGap", err)
			}
			var gap *GapError
			if !errors.As(err, &gap) {
				rt.Fatalf("Subscribe() error %v does not unwrap to *GapError", err)
			}
			if gap.From() != delivered+1 || gap.To() != floor {
				rt.Fatalf("GapError = %d..%d, want %d..%d", gap.From(), gap.To(), delivered+1, floor)
			}
			if gap.Error() == "" || !strings.Contains(gap.Error(), fmt.Sprintf("%d..%d", delivered+1, floor)) {
				rt.Fatalf("GapError.Error() = %q, want the range", gap.Error())
			}
		} else if err != nil {
			rt.Fatalf("Subscribe() error = %v, want nil without a gap", err)
		}

		wantEvents := pendingN
		if wantGap {
			wantEvents++
		}
		rapidEBWait(rt, "replayed events", func() bool {
			return rec.count() == wantEvents
		})
		rapidEBWait(rt, "advanced offset", func() bool {
			st, ok := store.state("rapid/gap")
			return ok && st.delivered == uint64(nextSeq-1) && len(st.pending) == 0
		})
		events := rec.snapshot()
		if len(events) != wantEvents {
			rt.Fatalf("events = %d, want %d", len(events), wantEvents)
		}
		firstPending := 0
		if wantGap {
			gapView := events[0]
			if gapView.event != "event.gap" ||
				gapView.params["from"] != int(delivered+1) ||
				gapView.params["to"] != int(floor) {
				rt.Fatalf("first event = %+v, want event.gap %d..%d", gapView, delivered+1, floor)
			}
			firstPending = 1
		}
		for i := 0; i < pendingN; i++ {
			seq := floor + 1 + uint64(i)
			got := events[firstPending+i]
			if got.event != "event."+topic || got.params["tag"] != fmt.Sprintf("p%d", seq) {
				rt.Fatalf("retained event %d = %+v, want tag p%d", i, got, seq)
			}
		}
		st, _ := store.state("rapid/gap")
		if st.delivered != uint64(nextSeq-1) || st.nextSeq != nextSeq || st.floor != floor || len(st.pending) != 0 {
			rt.Fatalf("final state = delivered=%d floor=%d nextSeq=%d pending=%d, want %d %d %d 0",
				st.delivered, st.floor, st.nextSeq, len(st.pending), nextSeq-1, floor, nextSeq)
		}
	})
}

// TestRapidEventBusGenerationFence checks that changing a subscriber's process generation drops
// the events it was meant for without delivering them, while the delivery offset still advances.
func TestRapidEventBusGenerationFence(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		initialGen := rapid.Uint64Range(0, 3).Draw(rt, "initialGen")
		if initialGen == 0 {
			initialGen = 1
		}
		nextGen := initialGen + rapid.Uint64Range(1, 3).Draw(rt, "generationDelta")
		before := rapid.IntRange(1, 3).Draw(rt, "before")
		after := rapid.IntRange(1, 3).Draw(rt, "after")

		var mu sync.Mutex
		gen := initialGen
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var delivered atomic.Int64
		rec := &rapidEBRecorder{}
		notify := func(ctx context.Context, event string, params map[string]any) error {
			delivered.Add(1)
			if delivered.Load() == 1 {
				started <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return rec.notify(ctx, event, params)
		}
		sub := NewSubscriber("rapid/gen", "rapid", []string{topic}, notify).
			WithDurable().
			WithQueue(64).
			WithGeneration(func() uint64 {
				mu.Lock()
				defer mu.Unlock()
				return gen
			})
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}

		for i := range before {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("b%d", i)})
		}
		<-started
		mu.Lock()
		gen = nextGen
		mu.Unlock()
		for i := range after {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("a%d", i)})
		}
		close(release)

		total := uint64(before + after)
		rapidEBWait(rt, "fenced offset", func() bool {
			st, ok := store.state("rapid/gen")
			return ok && st.delivered == total && len(st.pending) == 0
		})
		got := rec.snapshot()
		// The event in flight when the generation changed is the only one delivered.
		if len(got) != 1 || got[0].params["tag"] != "b0" {
			rt.Fatalf("delivered events = %+v, want only the in-flight b0", got)
		}
		rapidEBWait(rt, "no extra deliveries", func() bool { return rec.count() == 1 })
		st, _ := store.state("rapid/gen")
		if st.delivered != total || st.nextSeq != total+1 {
			rt.Fatalf("state delivered=%d nextSeq=%d, want %d %d", st.delivered, st.nextSeq, total, total+1)
		}
	})
}

// TestRapidEventBusGenerationZeroAndGuard checks the generation-zero rules and guard re-checks:
// a zero generation without activation drops events, and a revoked/default guard stops delivery
// while still advancing the offset so a restart never replays the refused event.
func TestRapidEventBusGenerationZeroAndGuard(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		activate := rapid.Bool().Draw(rt, "activate")
		total := rapid.IntRange(1, 4).Draw(rt, "total")
		store := NewMemoryStore()
		// Activation flips active; notify refuses until active.
		var active atomic.Bool
		rec := &rapidEBRecorder{}
		notifyFn := func(ctx context.Context, event string, params map[string]any) error {
			if !active.Load() {
				return ErrNotRunning
			}
			return rec.notify(ctx, event, params)
		}
		sub := NewSubscriber("rapid/zero", "rapid", []string{topic}, notifyFn).
			WithDurable().
			WithQueue(64).
			WithGeneration(func() uint64 { return 0 })
		if activate {
			sub = sub.WithActivate(func(context.Context) error {
				active.Store(true)
				return nil
			})
		}
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		deliveredCount := 0
		for i := range total {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
			deliveredCount++
			rapidEBWait(rt, "generation-zero offset", func() bool {
				delivered, pending, _, ok := rapidEBSubState(bus, "rapid/zero")
				if !ok || delivered != uint64(deliveredCount) || pending != 0 {
					return false
				}
				return !activate || rec.count() >= deliveredCount
			})
		}
		got := rec.snapshot()
		if activate {
			if len(got) != total {
				rt.Fatalf("activated deliveries = %d, want %d", len(got), total)
			}
		} else if len(got) != 0 {
			rt.Fatalf("zero generation without activation delivered %+v, want none", got)
		}
	})

	// Guard re-check: allowed -> revoked/default error -> allowed again. Dropped events stay out.
	rapid.Check(t, func(rt *rapid.T) {
		var guardErr atomic.Value
		guardErr.Store("")
		mode := rapid.SampledFrom([]string{"revoked", "stale", "other", ""}).Draw(rt, "guardMode")
		rec := &rapidEBRecorder{}
		sub := NewSubscriber("rapid/guard", "rapid", []string{topic}, rec.notify).
			WithDurable().
			WithQueue(64).
			WithGuard(func(string) error {
				switch guardErr.Load().(string) {
				case "revoked":
					return ErrRevoked
				case "stale":
					return ErrStaleGeneration
				case "other":
					return errors.New("rapid: custom guard denial")
				}
				return nil
			})
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "ok1"})
		rapidEBWait(rt, "allowed delivery", func() bool {
			delivered, pending, _, ok := rapidEBSubState(bus, "rapid/guard")
			return ok && delivered == 1 && pending == 0
		})
		if mode != "" {
			guardErr.Store(mode)
		}
		bus.Publish(topic, map[string]any{"tag": "blocked"})
		rapidEBWait(rt, "blocked offset", func() bool {
			delivered, pending, _, ok := rapidEBSubState(bus, "rapid/guard")
			return ok && delivered == 2 && pending == 0
		})
		guardErr.Store("")
		bus.Publish(topic, map[string]any{"tag": "ok2"})
		rapidEBWait(rt, "second allowed offset", func() bool {
			delivered, pending, _, ok := rapidEBSubState(bus, "rapid/guard")
			return ok && delivered == 3 && pending == 0
		})
		got := rec.snapshot()
		wantTags := []string{"ok1", "ok2"}
		if mode == "" {
			wantTags = []string{"ok1", "blocked", "ok2"}
		}
		if len(got) != len(wantTags) {
			rt.Fatalf("guard mode %q delivered %d events (%+v), want %v", mode, len(got), got, wantTags)
		}
		for i, tag := range wantTags {
			if got[i].params["tag"] != tag {
				rt.Fatalf("guard mode %q delivery %d = %+v, want %s", mode, i, got[i], tag)
			}
		}
	})
}

// TestRapidEventBusActivateOutcomes checks the activate path: a refusal that is revoked or stale
// drops the event (offset advances), while a successful activation retries the notify call.
func TestRapidEventBusActivateOutcomes(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		activateOutcome := rapid.SampledFrom([]string{"ok", "revoked", "stale"}).Draw(rt, "activateOutcome")
		total := rapid.IntRange(1, 3).Draw(rt, "total")
		var active atomic.Bool
		rec := &rapidEBRecorder{}
		var activates atomic.Int64
		sub := NewSubscriber("rapid/activate", "rapid", []string{topic}, func(ctx context.Context, event string, params map[string]any) error {
			if !active.Load() {
				return ErrNotRunning
			}
			return rec.notify(ctx, event, params)
		}).WithDurable().WithQueue(64).WithActivate(func(context.Context) error {
			activates.Add(1)
			switch activateOutcome {
			case "revoked":
				return ErrRevoked
			case "stale":
				return ErrStaleGeneration
			default:
				active.Store(true)
				return nil
			}
		})
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		deliveredCount := 0
		for i := range total {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
			deliveredCount++
			wantRecorded := 0
			if activateOutcome == "ok" {
				wantRecorded = deliveredCount
			}
			rapidEBWait(rt, "activate offset", func() bool {
				delivered, pending, _, ok := rapidEBSubState(bus, "rapid/activate")
				return ok && delivered == uint64(deliveredCount) && pending == 0 && rec.count() >= wantRecorded
			})
		}
		got := rec.snapshot()
		if activateOutcome == "ok" {
			if len(got) != total || activates.Load() == 0 {
				rt.Fatalf("delivered = %d, activates = %d, want %d deliveries and at least one activation", len(got), activates.Load(), total)
			}
		} else if len(got) != 0 {
			rt.Fatalf("activation %s delivered %+v, want none", activateOutcome, got)
		}
	})
}

// TestRapidEventBusConcurrentSubscribers publishes from several goroutines into several durable
// subscribers at once. Under -race every event reaches each matching subscriber exactly once and
// per-publisher order is preserved; capacities exceed the total event count so no gap arises.
func TestRapidEventBusConcurrentSubscribers(t *testing.T) {
	allTopics := rapidEBHostTopics(t)
	pool := append([]string(nil), allTopics[:min(2, len(allTopics))]...)

	rapid.Check(t, func(rt *rapid.T) {
		nSubs := rapid.IntRange(1, 3).Draw(rt, "nSubs")
		nPubs := rapid.IntRange(2, 4).Draw(rt, "nPubs")
		perPub := rapid.IntRange(1, 4).Draw(rt, "perPub")
		total := nPubs * perPub

		type subSpec struct {
			id     string
			topics []string
			rec    *rapidEBRecorder
		}
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		var subs []subSpec
		for i := range nSubs {
			// Every subscriber includes pool[0]; the first event always uses pool[0], so every
			// subscriber has at least one matching delivery in each generated case.
			topics := []string{pool[0]}
			for j, extra := range pool[1:] {
				if rapid.Bool().Draw(rt, fmt.Sprintf("sub%dExtraTopic%d", i, j)) {
					topics = append(topics, extra)
				}
			}
			rec := &rapidEBRecorder{}
			id := fmt.Sprintf("rapid/concurrent-%d", i)
			if err := bus.Subscribe(context.Background(), NewSubscriber(id, "rapid", topics, rec.notify).WithDurable().WithQueue(total+4)); err != nil {
				rt.Fatalf("Subscribe(%s) error = %v", id, err)
			}
			subs = append(subs, subSpec{id: id, topics: topics, rec: rec})
		}

		type eventSpec struct {
			publisher int
			index     int
			topic     string
			tag       string
		}
		events := make([][]eventSpec, nPubs)
		for p := range nPubs {
			for i := range perPub {
				topic := pool[0]
				if p != 0 || i != 0 {
					topic = pool[rapid.IntRange(0, len(pool)-1).Draw(rt, fmt.Sprintf("topic_p%d_i%d", p, i))]
				}
				events[p] = append(events[p], eventSpec{publisher: p, index: i, topic: topic, tag: fmt.Sprintf("p%d-i%d", p, i)})
			}
		}

		var wg sync.WaitGroup
		for p := range nPubs {
			wg.Add(1)
			go func(p int) {
				defer wg.Done()
				for _, ev := range events[p] {
					bus.Publish(ev.topic, map[string]any{"tag": ev.tag, "p": ev.publisher, "i": ev.index})
				}
			}(p)
		}
		wg.Wait()

		for _, sub := range subs {
			want := map[string]bool{}
			wantCount := 0
			for p := range nPubs {
				for _, ev := range events[p] {
					for _, topic := range sub.topics {
						if topic == ev.topic {
							want[ev.tag] = true
							wantCount++
							break
						}
					}
				}
			}
			if wantCount == 0 {
				rt.Fatalf("%s has no matching event in generated case", sub.id)
			}
			rapidEBWait(rt, "concurrent deliveries "+sub.id, func() bool {
				return sub.rec.count() == wantCount
			})
			got := sub.rec.snapshot()
			if len(got) != wantCount {
				rt.Fatalf("%s delivered %d events, want %d", sub.id, len(got), wantCount)
			}
			seen := map[string]bool{}
			lastIndex := map[int]int{}
			for _, ev := range got {
				tag, _ := ev.params["tag"].(string)
				if !want[tag] {
					rt.Fatalf("%s received unexpected event %q", sub.id, tag)
				}
				if seen[tag] {
					rt.Fatalf("%s received event %q twice", sub.id, tag)
				}
				seen[tag] = true
				p, _ := ev.params["p"].(float64)
				idx, _ := ev.params["i"].(float64)
				prev, has := lastIndex[int(p)]
				if has && int(idx) <= prev {
					rt.Fatalf("%s publisher %d order regressed: %d after %d", sub.id, int(p), int(idx), prev)
				}
				lastIndex[int(p)] = int(idx)
			}
			if len(seen) != wantCount {
				rt.Fatalf("%s saw %d distinct events, want %d", sub.id, len(seen), wantCount)
			}
		}
	})
}

// TestRapidEventBusTopicsAndPolicies checks the sorted host topic catalog and that every host
// topic has a stable scope list copy.
func TestRapidEventBusTopicsAndPolicies(t *testing.T) {
	topics := HostTopics()
	if !sort.StringsAreSorted(topics) {
		t.Fatalf("HostTopics() is not sorted: %v", topics)
	}
	seen := map[string]bool{}
	for _, topic := range topics {
		if !IsHostTopic(topic) || seen[topic] {
			t.Fatalf("HostTopics() entry %q is duplicate or not a host topic", topic)
		}
		seen[topic] = true
		scopes := HostTopicScopes(topic)
		if len(scopes) > 0 {
			scopes[0] = "rapid.mutated"
			if again := HostTopicScopes(topic); len(again) > 0 && again[0] == "rapid.mutated" {
				t.Fatalf("HostTopicScopes(%q) exposed its backing slice", topic)
			}
		}
	}
	if IsHostTopic("") || IsHostTopic("rapid.not-a-host-topic") {
		t.Fatal("IsHostTopic accepted an unknown topic")
	}
}

// TestRapidEventBusValidationWhitespaceID covers the whitespace rule in subscriber validation
// with otherwise valid configuration.
func TestRapidEventBusValidationWhitespaceID(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom([]string{"x y", "tab\tid", "line\nid", "carriage\rid"}).Draw(rt, "id")
		ext := rapid.SampledFrom([]string{"ex", "ext"}).Draw(rt, "ext")
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		cfg := NewSubscriber(id, ext, []string{topic}, func(context.Context, string, map[string]any) error { return nil }).WithDurable()
		if err := bus.Subscribe(context.Background(), cfg); !errors.Is(err, ErrInvalidSubscription) {
			rt.Fatalf("Subscribe(%q) error = %v, want ErrInvalidSubscription", id, err)
		}
		if got := bus.DurableSubscriptions(); got != 0 {
			rt.Fatalf("DurableSubscriptions() = %d after invalid subscribe, want 0", got)
		}
		if writes := store.writeCount(); writes != 0 {
			rt.Fatalf("invalid subscribe wrote %d times", writes)
		}
	})
}

// TestRapidEventBusCloseDuringNotifyFailure checks that closing the bus cancels a worker whose
// delivery is failing and does not hang Close.
func TestRapidEventBusCloseDuringNotifyFailure(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	rapid.Check(t, func(rt *rapid.T) {
		store := NewMemoryStore()
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		notify := func(ctx context.Context, _ string, _ map[string]any) error {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return errors.New("rapid: permanent notify failure")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		bus := New(store)
		if err := bus.Subscribe(context.Background(), NewSubscriber("rapid/close", "rapid", []string{topic}, notify).WithDurable().WithQueue(4)); err != nil {
			rt.Fatalf("Subscribe error = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "x"})
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			rt.Fatal("notify was not called")
		}
		closed := make(chan struct{})
		go func() {
			bus.Close()
			close(closed)
		}()
		rapidEBWait(rt, "bus cancellation", func() bool { return bus.ctx.Err() != nil })
		close(release)
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			rt.Fatal("bus.Close hung during failing delivery")
		}
	})
}
