package autocompact

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type probeHost struct {
	*fakeHost
	summary string
	result  chan string
}

func (h *probeHost) Call(ctx context.Context, device, method string, params, out any) error {
	if method == assistantwire.DeviceAssistantHandoff {
		b, _ := json.Marshal(map[string]string{"summary": h.summary})
		return json.Unmarshal(b, out)
	}
	return h.fakeHost.Call(ctx, device, method, params, out)
}
func (h *probeHost) AuditWaits(ctx context.Context, mid, sid, text string) { h.result <- text }

func TestBoundaryProbe(t *testing.T) {
	now := time.Now()
	h := &probeHost{&fakeHost{}, "Waiting for the user: approval", make(chan string, 1)}
	c := New(h, &maincompact.Book{})
	ref := maincompact.NewRef("box", "main")
	for _, items := range [][]proto.Item{nil, {{Kind: proto.KindText, Text: h.summary}}, {{Kind: proto.KindNotice, Compact: &proto.Compact{}, TS: now.Add(-time.Hour)}}} {
		h.items = items
		c.audit(t.Context(), ref, h, now)
		if len(h.result) != 0 {
			t.Fatal("missing or stale boundary")
		}
	}
	h.items = []proto.Item{{Kind: proto.KindNotice, Compact: &proto.Compact{}, TS: now}}
	observe := func(state string) {
		c.ObserveSessions(t.Context(), "box", []string{"main"}, []proto.Session{{SessionID: "main", Compaction: &proto.Compaction{State: state, StartedAt: now}}})
	}
	observe(proto.CompactionRunning)
	observe(proto.CompactionDone)
	select {
	case v := <-h.result:
		if v != h.summary {
			t.Fatal(v)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing audit")
	}
}

type receiptBook struct {
	mu  sync.Mutex
	raw json.RawMessage
}

func (s *receiptBook) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := edit(s.raw)
	if next != nil {
		s.raw = next
	}
	return s.raw, err
}

type scan func(*truth.Projection)

func (f scan) ReadWaits(_ context.Context, p *truth.Projection) { f(p) }

func TestCorrectOnlyCompleteAndOnce(t *testing.T) {
	st := &receiptBook{}
	ctx := t.Context()
	var calls atomic.Int32
	const summary = "Waiting for user: private-marker"
	run := func(w truth.Projection) {
		Correct(ctx, st, w, "box", "main", summary, "en", func(key, text string) error {
			if strings.Contains(key+text, "private-marker") {
				t.Error("leaked summary")
			}
			if calls.Add(1) == 1 {
				return errors.New("enqueue failed")
			}
			return nil
		})
	}
	for _, src := range []string{"questions", "plans", "agents", "acceptance", "a2a", "timeout", "todos"} {
		run(truth.Read(ctx, scan(func(p *truth.Projection) { p.Missing(src) })))
	}
	run(truth.Projection{})
	run(truth.Read(ctx, scan(func(p *truth.Projection) { p.Ask("one") })))
	if calls.Load() != 0 {
		t.Fatal("invalid wake")
	}
	w := truth.Read(ctx, scan(func(*truth.Projection) {}))
	run(w)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { run(w) })
	}
	wg.Wait()
	if calls.Load() != 2 || strings.Contains(string(st.raw), "private-marker") {
		t.Fatal(calls.Load(), string(st.raw))
	}
}
