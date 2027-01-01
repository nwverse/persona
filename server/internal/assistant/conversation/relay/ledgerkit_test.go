package relay

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/db"
)

// ledgerHost is everybody a ledger works with. It has the state as stored, and what others were told.
type ledgerHost struct {
	mu        sync.Mutex
	stored    []byte
	writes    int
	unread    error                               // what a read meets
	write     func(st state) (keep bool, e error) // under the ledger's lock: whether it is stored, and what the writer hears
	stopping  bool
	drained   chan string
	kept      []string // CancelWakes, KeptChanged and Handoff, in order
	unnoted   []string // the conclusions MarkConclusions cannot note
	committed func()   // when MarkConclusions is called
}

func newLedger(h *ledgerHost) *Ledger {
	if h.drained == nil {
		h.drained = make(chan string, 16)
	}
	return New(Hosts{Persistence: h, Recovery: h, Drains: h, Serial: h, Kept: h}, new(keptwatch.Woken), nil, nil)
}

// ledgerOf is a ledger that finds st stored.
func ledgerOf(t *testing.T, h *ledgerHost, st state) *Ledger {
	t.Helper()
	h.stored = jsonOf(t, st)
	b := newLedger(h)
	if !b.EnsureLoaded(t.Context()) {
		t.Fatal("the state does not load")
	}
	t.Cleanup(b.StopHolds)
	return b
}

// timed reports whether a timer waits to look at id's queue. It is taken off by the timer's own goroutine.
func (b *Ledger) timed(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.holds[id] != nil
}

func jsonOf(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func viaJSON[T any](t *testing.T, v T) (out T) {
	t.Helper()
	if err := json.Unmarshal(jsonOf(t, v), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func failIf(t *testing.T, bad bool, format string, args ...any) {
	t.Helper()
	if bad {
		t.Fatalf(format, args...)
	}
}

// onWrite has every write from here on answered by write (nil: it is stored). A save may be waiting to be tried again.
func (h *ledgerHost) onWrite(write func(state) (bool, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.write = write
}

// saved is what a hub that starts now finds.
func (h *ledgerHost) saved(t *testing.T) (st state) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.stored) > 0 {
		if err := json.Unmarshal(h.stored, &st); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func (h *ledgerHost) RelayStorage() Storage              { return h }
func (h *ledgerHost) RelayContext() context.Context      { return context.Background() }
func (h *ledgerHost) RelayLease() *db.ManagerWriterLease { return nil }
func (h *ledgerHost) ObserveRelayWrite(error)            {}
func (h *ledgerHost) Logf(string, ...any)                {}

func (h *ledgerHost) Setting(_ context.Context, _ string, out any) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unread != nil || len(h.stored) == 0 {
		return false, h.unread
	}
	return true, json.Unmarshal(h.stored, out)
}

func (h *ledgerHost) PutSetting(_ context.Context, _ string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	h.mu.Lock()
	write := h.write
	h.mu.Unlock()
	keep := true
	if write != nil {
		var st state
		if err := json.Unmarshal(raw, &st); err != nil {
			return err
		}
		keep, err = write(st)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.writes++
	if keep {
		h.stored = raw
	}
	return err
}

func (h *ledgerHost) RestoreMessage(string, Message)            {}
func (h *ledgerHost) LegacyBackground(string, Message) []string { return nil }
func (h *ledgerHost) RelayStopping() bool                       { return h.stopping }
func (h *ledgerHost) DrainConversation(_, id string)            { h.drained <- id }
func (h *ledgerHost) RetryGap() time.Duration                   { return time.Minute }
func (h *ledgerHost) BeginWakeCheck(string) func()              { return func() {} }

func (h *ledgerHost) MarkConclusions(context.Context, []Message) []string {
	if h.committed != nil {
		h.committed()
	}
	return h.unnoted
}
func (h *ledgerHost) CancelWakes(_ context.Context, to string, senders []string) {
	for _, from := range senders {
		h.kept = append(h.kept, "cancel "+from+" "+to)
	}
}
func (h *ledgerHost) KeptChanged(context.Context)           { h.kept = append(h.kept, "changed") }
func (h *ledgerHost) Handoff(to, event string, _ time.Time) { h.kept = append(h.kept, event+" "+to) }

func linesOf(queues map[string][]Message) (l Lines[Message]) {
	l.store(queues)
	return l
}
