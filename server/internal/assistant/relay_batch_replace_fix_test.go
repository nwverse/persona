package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRelayBatchAttemptedReplacementKeepsDirectSend(t *testing.T) {
	for _, tc := range []struct {
		name     string
		writeErr error
	}{
		{name: "saved"},
		{name: "queue write failed", writeErr: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &countingFailStore{countingRelayStore: newCountingRelayStore()}
			s, f := batchServiceOn(t, st)
			mainStatus(f, proto.StatusIdle)
			tries := relayTries(f, "conv1")
			older := evMsg("example-monitor", "a", "")
			older.At = older.At.Add(-time.Minute)
			loseDirectEventReply(t, s, f, func() {
				// This update had already arrived but was still waiting to enter the queue when the direct try began.
				if _, _, err := s.queueExtensionEvent("server", "conv1", false, older, true, false, nil, false); err != nil {
					t.Fatal(err)
				}
				queueEvent(t, s, "b")
				st.failWith(tc.writeErr)
			})

			res, err := event(s, "example-monitor", `{"key":"a","title":"Direct event a"}`)
			if err != nil || res.Delivery != assistantwire.EventQueued {
				t.Fatalf("direct event: %+v %v, want queued", res, err)
			}
			ids := triesOf(f, tries)
			q := queueOf(s, "conv1")
			if len(ids) != 1 || ids[0] == "" || len(q) != 2 || q[0].Parts != "" || q[0].Title != "Event b" ||
				q[1].Parts != "" || q[1].Title != "Direct event a" || !q[1].Attempted || q[1].TriedAt.IsZero() || relayMsgID("conv1", q[1]) != ids[0] {
				t.Fatalf("direct tries %v, queue %+v, want B and the original attempted direct send", ids, q)
			}
			saved := storedRelayState(t, st).Queue["conv1"]
			if tc.writeErr == nil {
				if !slices.Equal(saved, q) {
					t.Fatalf("saved queue %+v, want the reduced batch and the original direct attempt", saved)
				}
			} else if len(saved) != 1 || !slices.Equal(partTitles(saved[0]), []string{"Event a", "Event b"}) {
				t.Fatalf("saved queue %+v, want the pre-write batch after the failed save", saved)
			}

			st.failWith(nil)
			mainStatus(f, proto.StatusIdle)
			drainRelayTest(t, s, batchIdle)
			if saved := storedRelayState(t, st).Queue["conv1"]; len(saved) != 1 || saved[0] != q[1] {
				t.Fatalf("saved queue %+v, want the original direct attempt after B drains", saved)
			}
			drainRelayTest(t, s, batchIdle)
			texts := f.sentTexts("conv1")
			if ids = triesOf(f, tries); len(ids) != 2 || len(texts) != 2 || !strings.Contains(texts[1], "Event b") || len(queueOf(s, "conv1")) != 0 {
				t.Fatalf("tries %v, sent %q, want the original direct send confirmed and only B sent by the drain", ids, texts)
			}
		})
	}
}

func loseDirectEventReply(t *testing.T, s *Service, f *fakeHub, enqueue func()) {
	t.Helper()
	s.hub = &gatedHub{
		Hub: f,
		onSend: func(ctx context.Context, p DeviceCall) (json.RawMessage, error, bool) {
			if f.sent() > 0 {
				return nil, nil, false
			}
			if _, err := f.DeviceCall(ctx, p); err != nil {
				return nil, err, true
			}
			// The node has written the direct send. Queue more events during its turn before the reply times out.
			text, _ := f.lastSend(t)["text"].(string)
			f.mu.Lock()
			f.items = append(f.items, proto.Item{Seq: len(f.items) + 1, Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()})
			f.mu.Unlock()
			mainStatus(f, proto.StatusWorking)
			enqueue()
			return nil, context.DeadlineExceeded, true
		},
	}
}

func queueOversizedReplacementFixture(t *testing.T, s *Service) string {
	t.Helper()
	queueEvent(t, s, "a")
	for _, key := range []string{"b", "c", "d", "e"} {
		if _, err := event(s, "example-monitor", largeInlineEventParams(key, "Event "+key)); err != nil {
			t.Fatal(err)
		}
	}
	return largeInlineEventParams("a", "New event a")
}

func TestRelayBatchOversizedReplacementCommitsOnce(t *testing.T) {
	st := &countingFailStore{countingRelayStore: newCountingRelayStore()}
	s, _ := batchServiceOn(t, st)
	params := queueOversizedReplacementFixture(t, s)
	before := queueOf(s, "conv1")
	if len(before) != 2 || !slices.Equal(partTitles(before[0]), []string{"Event a", "Event b", "Event c", "Event d"}) {
		t.Fatal("expected A through D in the first batch and E waiting behind it")
	}
	savedBefore := storedRelayState(t, st).Queue["conv1"]
	st.failWith(errors.New("relay store unavailable"))
	res, err := event(s, "example-monitor", params)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeAssistantOffline || res.Delivery != "" {
		t.Fatalf("failed write: %+v %v, want assistant_offline", res, err)
	}
	if !slices.Equal(queueOf(s, "conv1"), before) || !slices.Equal(storedRelayState(t, st).Queue["conv1"], savedBefore) {
		t.Fatal("the failed write changed the waiting queue")
	}

	st.failWith(nil)
	writes := st.relayWrites()
	res, err = event(s, "example-monitor", params)
	if err != nil || res.Delivery != assistantwire.EventQueued || st.relayWrites() != writes+1 {
		t.Fatalf("retry: %+v %v with %d writes, want queued with one write", res, err, st.relayWrites()-writes)
	}
	q := storedRelayState(t, st).Queue["conv1"]
	if len(q) != 3 || !slices.Equal(partTitles(q[0]), []string{"Event b", "Event c", "Event d"}) ||
		q[1] != savedBefore[1] || q[2].Parts != "" || q[2].Title != "New event a" {
		t.Fatal("expected the reduced batch, E, and the standalone replacement in the saved queue")
	}
}

func TestRelayBatchRejectedReplacementKeepsPendingSave(t *testing.T) {
	st := &countingFailStore{countingRelayStore: newCountingRelayStore()}
	s, f := batchServiceOn(t, st)
	f.mu.Lock()
	f.known["conv-side"] = true
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: "conv-side", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
	)
	params := queueOversizedReplacementFixture(t, s)
	before := queueOf(s, "conv1")
	st.failWith(context.DeadlineExceeded)
	res, err := event(s, "example-monitor", `{"key":"side","title":"Side event","conversation_id":"conv-side"}`)
	if err != nil || res.Delivery != assistantwire.EventQueued {
		t.Fatalf("side event: %+v %v, want queued pending a save retry", res, err)
	}
	side := queueOf(s, "conv-side")
	if len(side) != 1 || len(storedRelayState(t, st).Queue["conv-side"]) != 0 {
		t.Fatal("expected a side event accepted in memory while writes fail")
	}

	res, err = event(s, "example-monitor", params)
	if convCode(err) != assistantwire.CodeAssistantOffline || res.Delivery != "" {
		t.Fatalf("replacement: %+v %v, want assistant_offline", res, err)
	}
	if !slices.Equal(queueOf(s, "conv1"), before) || !slices.Equal(queueOf(s, "conv-side"), side) {
		t.Fatal("checking the failed replacement changed an existing queue")
	}

	st.failWith(nil)
	waitFor(t, "the original retry to save the side event", func() bool {
		return slices.Equal(storedRelayState(t, st).Queue["conv-side"], side)
	})
	if !slices.Equal(storedRelayState(t, st).Queue["conv1"], before) {
		t.Fatal("retry saved the rejected replacement")
	}
}

func TestRelayBatchOversizedReplacementRecognizesLostWriteReply(t *testing.T) {
	st := &lostRelayWriteReplyStore{countingRelayStore: newCountingRelayStore()}
	s, f := batchServiceOn(t, st)
	params := queueOversizedReplacementFixture(t, s)
	writes := st.relayWrites()
	st.loseReply.Store(true)
	res, err := event(s, "example-monitor", params)
	if err != nil || res.Delivery != assistantwire.EventQueued || st.relayWrites() != writes+1 {
		t.Fatalf("replacement: %+v %v with %d writes, want the committed write acknowledged", res, err, st.relayWrites()-writes)
	}
	q := queueOf(s, "conv1")
	if len(q) != 3 || !slices.Equal(partTitles(q[0]), []string{"Event b", "Event c", "Event d"}) ||
		q[1].Title != "Event e" || q[2].Title != "New event a" || !slices.Equal(q, storedRelayState(t, st).Queue["conv1"]) {
		t.Fatalf("live queue %+v, want the committed replacement", q)
	}

	mainStatus(f, proto.StatusIdle)
	for range 3 {
		drainRelayTest(t, s, batchIdle)
	}
	texts := f.sentTexts("conv1")
	if len(texts) != 3 || strings.Contains(texts[0], "Event a") || !strings.Contains(texts[2], "New event a") || len(queueOf(s, "conv1")) != 0 {
		t.Fatalf("sent %q, want the reduced batch, E, then the new A", texts)
	}
}

type lostRelayWriteReplyStore struct {
	*countingRelayStore
	loseReply atomic.Bool
}

func (s *lostRelayWriteReplyStore) PutSetting(ctx context.Context, key string, v any) error {
	if err := s.countingRelayStore.PutSetting(ctx, key, v); err != nil {
		return err
	}
	if key == relayKey && s.loseReply.Swap(false) {
		return io.EOF
	}
	return nil
}

func TestRelayBatchReplacementSkipsProtectedBatch(t *testing.T) {
	s, _ := batchService(t)
	queueEvent(t, s, "a")
	queueEvent(t, s, "b")
	editQueue(s, func(q []relayMsg) { q[0].Attempted = true })
	protected := queueOf(s, "conv1")[0]

	res, err := event(s, "example-monitor", `{"key":"a","title":"Event a2"}`)
	if err != nil || res.Delivery != assistantwire.EventQueued {
		t.Fatalf("second update: %+v %v, want queued", res, err)
	}
	res, err = event(s, "example-monitor", `{"key":"a","title":"Event a3"}`)
	if err != nil || res.Delivery != assistantwire.EventReplaced {
		t.Fatalf("third update: %+v %v, want replaced", res, err)
	}
	q := queueOf(s, "conv1")
	if len(q) != 2 || q[0] != protected || q[1].Parts != "" || q[1].Title != "Event a3" {
		t.Fatalf("queue %+v, want the protected batch followed by the third update alone", q)
	}
}

func TestRelayBatchReplacementSkipsAttemptedStandalone(t *testing.T) {
	s, _ := batchService(t)
	queueEvent(t, s, "a")
	queueEvent(t, s, "b")
	editQueue(s, func(q []relayMsg) { q[0].Attempted = true })

	res, err := event(s, "example-monitor", `{"key":"a","title":"Event a2"}`)
	if err != nil || res.Delivery != assistantwire.EventQueued {
		t.Fatalf("second update: %+v %v, want queued", res, err)
	}
	editQueue(s, func(q []relayMsg) {
		q[1].TriedAt = time.Now().UTC()
		q[1].Looks = 1
		q[1].LookAfter = q[1].TriedAt.Add(relayLookGap)
	})
	before := queueOf(s, "conv1")

	res, err = event(s, "example-monitor", `{"key":"a","title":"Event a3"}`)
	if err != nil || res.Delivery != assistantwire.EventQueued {
		t.Fatalf("third update: %+v %v, want queued", res, err)
	}
	q := queueOf(s, "conv1")
	if len(q) != 3 || !slices.Equal(q[:2], before) || q[2].Parts != "" || q[2].Title != "Event a3" {
		t.Fatalf("queue %+v, want the protected batch and attempted standalone unchanged before the third update", q)
	}
}

func TestRelayBatchDelayedDirectSendKeepsNewerUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		titles []string
	}{
		{name: "standalone", titles: []string{"Event a"}},
		{name: "batch", titles: []string{"Event b", "Event a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := eventService(t)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			tries := relayTries(f, "conv1")
			older := evMsg("example-monitor", "b", "")
			older.At = older.At.Add(-time.Minute)
			loseDirectEventReply(t, s, f, func() {
				if len(tc.titles) > 1 {
					// The batch starts with an older member. Replacement must compare against A's own time.
					if _, _, err := s.queueExtensionEvent("server", "conv1", false, older, true, false, nil, false); err != nil {
						t.Fatal(err)
					}
				}
				queueEvent(t, s, "a")
			})

			res, err := event(s, "example-monitor", `{"key":"a","title":"Direct event a"}`)
			if err != nil || res.Delivery != assistantwire.EventQueued {
				t.Fatalf("direct event: %+v %v, want queued", res, err)
			}
			q := storedRelayState(t, s.store()).Queue["conv1"]
			ids := triesOf(f, tries)
			if len(q) != 2 || !slices.Equal(partTitles(q[0]), tc.titles) || len(ids) != 1 || ids[0] == "" ||
				q[1].Parts != "" || q[1].TriedAt.IsZero() || relayMsgID("conv1", q[1]) != ids[0] {
				t.Fatalf("direct tries %v, queue %+v, want the newer A waiting and the original direct send intact", ids, q)
			}
			mainStatus(f, proto.StatusIdle)
			for range 2 {
				drainRelayTest(t, s, batchIdle)
			}
			texts := f.sentTexts("conv1")
			if ids = triesOf(f, tries); len(ids) != 2 || len(texts) != 2 || !strings.Contains(texts[1], "Event a") || len(queueOf(s, "conv1")) != 0 {
				t.Fatalf("tries %v, sent %q, want the newer A delivered and the original send confirmed", ids, texts)
			}
		})
	}
}

func TestRelayBatchQueueReservesSlotForDirectAttempt(t *testing.T) {
	st := newCountingRelayStore()
	s, f := batchServiceOn(t, st)
	mainStatus(f, proto.StatusIdle)
	tries := relayTries(f, "conv1")
	loseDirectEventReply(t, s, f, func() {
		queueEvent(t, s, "a")
		for i := range extEventQueueMost - 2 {
			queueEvent(t, s, fmt.Sprintf("b%d", i))
		}
		if _, err := event(s, "example-monitor", `{"key":"extra","title":"Extra event"}`); convCode(err) != assistantwire.CodeQueueFull {
			t.Fatalf("event past the reserved slot: %v, want queue_full", err)
		}
	})

	res, err := event(s, "example-monitor", `{"key":"a","title":"Direct event a"}`)
	if err != nil || res.Delivery != assistantwire.EventQueued {
		t.Fatalf("direct event: %+v %v, want queued", res, err)
	}
	q := storedRelayState(t, st).Queue["conv1"]
	ids := triesOf(f, tries)
	if n := queuedEventsLocked(q, "example-monitor"); n != extEventQueueMost {
		t.Fatalf("saved %d events, want %d", n, extEventQueueMost)
	}
	if !slices.Contains(partTitles(q[0]), "Event a") {
		t.Fatal("the newer A was displaced")
	}
	attempt := q[len(q)-1]
	if len(ids) != 1 || attempt.Title != "Direct event a" || attempt.Parts != "" || !attempt.Attempted ||
		attempt.TriedAt.IsZero() || relayMsgID("conv1", attempt) != ids[0] {
		t.Fatalf("direct tries %v, saved tail %+v, want the original direct attempt", ids, attempt)
	}
}
