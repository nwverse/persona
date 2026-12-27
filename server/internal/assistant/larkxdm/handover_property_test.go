package larkxdm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// gatedHost hands every delivery of a turn (a start, or a send into a kept session) to the test, which answers it
// with success or failure, and records which hand-over made it. Its first MachineID call can wait at machineGate, as a
// stalled settings read would. The methods a turn calls concurrently are safe for concurrent use.
type gatedHost struct {
	*testHost
	st          Store
	deliveries  chan delivery
	machineGate chan struct{} // when set, the first MachineID call closes machineIn and waits for it to close
	machineIn   chan struct{}
	machineOnce sync.Once
	ids         atomic.Int32
}

type delivery struct {
	request  string
	handover int
	answer   chan error
}

type handoverIndex struct{}

func newGatedHost(store Store) *gatedHost {
	if store == nil {
		store = &testStore{}
	}
	return &gatedHost{testHost: &testHost{store: &testStore{}}, st: store, deliveries: make(chan delivery)}
}

func (h *gatedHost) Store() Store { return h.st }

func (h *gatedHost) newID() string { return fmt.Sprintf("sess_%d", h.ids.Add(1)) }

func (h *gatedHost) MachineID(ctx context.Context) string {
	if h.machineGate != nil {
		h.machineOnce.Do(func() {
			close(h.machineIn)
			<-h.machineGate
		})
	}
	return "mac"
}

func (h *gatedHost) deliver(ctx context.Context, text string) error {
	i, _ := ctx.Value(handoverIndex{}).(int)
	d := delivery{request: requestIn(text), handover: i, answer: make(chan error)}
	h.deliveries <- d
	return <-d.answer
}

func (h *gatedHost) StartGuest(ctx context.Context, _, id, _, prompt string, _ []string, _ string, _, _ bool) (string, error) {
	if err := h.deliver(ctx, prompt); err != nil {
		return "", err
	}
	return id, nil
}

func (h *gatedHost) SendOnce(ctx context.Context, _ string, p map[string]any) error {
	id, _ := p["client_msg_id"].(string)
	return h.deliver(ctx, id)
}

func (h *gatedHost) SessionReusable(context.Context, string, string) bool { return true }

func (h *gatedHost) Audit(context.Context, string, string, assistantwire.LarkxDMGuestTurn, string) {}

// requestIn is the request id a delivery carries: the turn prompt's "Request ID" line, or the send's client_msg_id.
func requestIn(text string) string {
	for _, r := range []string{"om_a", "om_b"} {
		if strings.Contains(text, r) {
			return r
		}
	}
	return ""
}

// onceFailStore fails the next save once failNext is set, as a store that drops one write would.
type onceFailStore struct {
	*testStore
	failNext atomic.Bool
}

func (s *onceFailStore) PutSetting(ctx context.Context, key string, value any) error {
	if s.failNext.CompareAndSwap(true, false) {
		return errors.New("store unavailable")
	}
	return s.testStore.PutSetting(ctx, key, value)
}

func gatedService(h *gatedHost) *Service {
	s := &Service{newID: h.newID}
	s.Bind(h)
	b := s.larkxDMBook()
	b.records, b.loaded = map[string]*record{}, true
	return s
}

func handOver(s *Service, i int, request string) <-chan error {
	done := make(chan error, 1)
	turn := basePhase1Turn()
	turn.RequestID = assistantwire.LarkxDMRequestID(request)
	go func() { done <- s.Start(context.WithValue(context.Background(), handoverIndex{}, i), turn) }()
	return done
}

// Hand-overs of a conversation's requests, any number at once, launched together or while the first delivery is held,
// with the held deliveries answered in an order and with outcomes rapid draws: a request is never delivered twice at
// once nor delivered twice in all, and a hand-over that ends without an error and without delivering its request finds
// it delivered, so a failed start is never left without a retry. Two requests share the conversation, so a hand-over
// that ends one request never lets a second hand-over of the other overlap with one under way. A delivery is held
// until nothing else has arrived for a moment, so a second delivery of the same request beside it would be seen.
func TestHandOversNeverOverlapNorLoseARetry(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 5).Draw(rt, "hand-overs")
		requests := make([]string, n)
		late := make([]bool, n) // launched while the first delivery is held, rather than at once
		for i := range n {
			requests[i] = rapid.SampledFrom([]string{"om_a", "om_b"}).Draw(rt, fmt.Sprintf("request %d", i))
			late[i] = i > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("late %d", i))
		}
		h := newGatedHost(nil)
		s := gatedService(h)
		type result struct {
			i   int
			err error
		}
		results := make(chan result, n)
		launched := make([]bool, n)
		launch := func(wave bool) {
			for i := range n {
				if !launched[i] && late[i] == wave {
					launched[i] = true
					go func() { results <- result{i, <-handOver(s, i, requests[i])} }()
				}
			}
		}
		launch(false)
		ended, deliveries := 0, 0
		errs := make([]error, n)
		delivered := map[string]int{}
		attempted := make([]bool, n)
		var pending []delivery
		idle := time.Now()
		for ended < n {
			wait := 5 * time.Second
			if len(pending) > 0 {
				wait = 30 * time.Millisecond // answer one once nothing else has arrived for a moment
			}
			select {
			case d := <-h.deliveries:
				deliveries++
				attempted[d.handover] = true
				for _, p := range pending {
					if p.request == d.request {
						rt.Fatalf("%s delivered twice at once (hand-overs %d and %d)", d.request, p.handover, d.handover)
					}
				}
				pending = append(pending, d)
				if deliveries == 1 {
					launch(true) // the late ones arrive while this delivery is held
				}
				idle = time.Now()
			case r := <-results:
				ended++
				errs[r.i] = r.err
				if ended == countTrue(launched) {
					launch(true) // nothing was delivered while the first ones ran: the late ones come now
				}
				idle = time.Now()
			case <-time.After(wait):
				if len(pending) == 0 {
					rt.Fatalf("hand-overs hang: %d of %d ended after %d deliveries (idle since %v)", ended, n, deliveries, idle)
				}
				k := rapid.IntRange(0, len(pending)-1).Draw(rt, "answer")
				d := pending[k]
				pending = append(pending[:k], pending[k+1:]...)
				if rapid.Bool().Draw(rt, "fails") {
					d.answer <- errors.New("start failed")
					continue
				}
				delivered[d.request]++
				if delivered[d.request] > 1 {
					rt.Fatalf("%s delivered twice", d.request)
				}
				d.answer <- nil
			}
		}
		for i := range n {
			if errs[i] == nil && !attempted[i] && delivered[requests[i]] == 0 {
				rt.Fatalf("hand-over %d of %s ended without an error and without delivering it, and nobody delivered it", i, requests[i])
			}
		}
	})
}

func countTrue(v []bool) int {
	n := 0
	for _, b := range v {
		if b {
			n++
		}
	}
	return n
}
