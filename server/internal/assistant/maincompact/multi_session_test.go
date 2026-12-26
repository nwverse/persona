package maincompact

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The book tracks the main conversation and several direction leads at once; the old
// single-slot eviction dropped every other ref on each new Note/TryCompact.
func TestBookKeepsMultipleSessions(t *testing.T) {
	b, _, _ := newTestBook()
	ctx := context.Background()
	policy := defaultPolicy()

	main := NewRef("server", "main-multi-1111")
	lead1 := NewRef("server", "lead-multi-2222")
	lead2 := NewRef("server", "lead-multi-3333")

	row := func(id string, tokens int32, rev int64) proto.Session {
		return proto.Session{
			SessionID: id, Assistant: true, Agent: "claude", Launcher: "claude",
			Status: proto.StatusDone, Rev: rev, ContextTokens: tokens, ContextWindow: 1_048_576,
		}
	}
	hMain := newFakeHost()
	hMain.setSession(row(main.Session(), 350_000, 10))
	hLead1 := newFakeHost()
	hLead1.setSession(row(lead1.Session(), 360_000, 10))
	hLead2 := newFakeHost()
	hLead2.setSession(row(lead2.Session(), 370_000, 10))

	b.NoteTurnEnded(main)
	b.NoteTurnEnded(lead1)
	b.NoteTurnEnded(lead2)

	if _, ok := b.StateSnapshot(main); !ok {
		t.Fatal("main state was evicted by a later lead")
	}
	if _, ok := b.StateSnapshot(lead1); !ok {
		t.Fatal("lead1 state was evicted by a later lead")
	}

	if _, _ = b.TryCompact(ctx, hMain, main, policy, false); hMain.compacts.Load() != 1 {
		t.Fatalf("main compacted=%d want 1", hMain.compacts.Load())
	}
	if _, _ = b.TryCompact(ctx, hLead1, lead1, policy, false); hLead1.compacts.Load() != 1 {
		t.Fatalf("lead1 compacted=%d want 1", hLead1.compacts.Load())
	}
	if _, _ = b.TryCompact(ctx, hLead2, lead2, policy, false); hLead2.compacts.Load() != 1 {
		t.Fatalf("lead2 compacted=%d want 1", hLead2.compacts.Load())
	}
}

// The map stays bounded as the tracked set changes.
func TestBookEvictsBeyondBound(t *testing.T) {
	var b Book
	for i := 0; i < maxTrackedSessions+10; i++ {
		b.NoteInput(NewRef("server", fmt.Sprintf("session-%04d", i)))
	}
	b.mu.Lock()
	n := len(b.bySession)
	b.mu.Unlock()
	if n > maxTrackedSessions {
		t.Fatalf("tracked sessions=%d exceed bound %d", n, maxTrackedSessions)
	}
}

// bookAt is a book whose clock is *now.
func bookAt(now *time.Time) *Book {
	b := &Book{}
	b.SetNow(func() time.Time { return *now })
	return b
}

// mark sets what the tracked-only paths and a running compaction leave on ref's entry.
func (b *Book) mark(ref Ref, observed, inFlight bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.stateLocked(ref)
	st.observed, st.inFlight = observed, inFlight
}

func (b *Book) has(ref Ref) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bySession[ref] != nil
}

// The notes of untracked conversations never push out a tracked one's: once the map is full, an unobserved entry goes
// first, the least recently touched of them.
func TestBookEvictsUntrackedNotesFirst(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	b := bookAt(&now)
	var tracked []Ref
	for i := range 10 {
		ref := NewRef("server", fmt.Sprintf("tracked-%02d", i))
		b.mark(ref, true, false)
		tracked = append(tracked, ref)
		now = now.Add(time.Second)
	}
	for i := range maxTrackedSessions + 50 {
		b.NoteInput(NewRef("server", fmt.Sprintf("side-%04d", i)))
		now = now.Add(time.Second)
	}
	for _, ref := range tracked {
		if !b.has(ref) {
			t.Fatalf("tracked %v was evicted by untracked notes", ref)
		}
	}
	if b.has(NewRef("server", "side-0000")) || !b.has(NewRef("server", fmt.Sprintf("side-%04d", maxTrackedSessions+49))) {
		t.Fatal("the least recently touched untracked note must go first and the newest stay")
	}
	b.mu.Lock()
	n := len(b.bySession)
	b.mu.Unlock()
	if n != maxTrackedSessions {
		t.Fatalf("entries = %d, want %d", n, maxTrackedSessions)
	}
}

// Full of tracked entries, the book evicts the least recently touched one, never at random, and keeps one whose
// compaction is in flight while another can go; only when every other entry is in flight does the oldest of those go.
func TestBookEvictsLeastRecentlyTouchedTrackedEntry(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	b := bookAt(&now)
	ref := func(i int) Ref { return NewRef("server", fmt.Sprintf("lead-%04d", i)) }
	for i := range maxTrackedSessions {
		b.mark(ref(i), true, i == 0) // the oldest has a compaction in flight
		now = now.Add(time.Second)
	}
	b.mark(ref(1), true, false) // touched again: now the newest
	now = now.Add(time.Second)
	b.mark(ref(maxTrackedSessions), true, false)
	if !b.has(ref(0)) || !b.has(ref(1)) || b.has(ref(2)) {
		t.Fatalf("kept in flight %v, kept retouched %v, evicted oldest idle %v: want true, true, true", b.has(ref(0)), b.has(ref(1)), !b.has(ref(2)))
	}

	all := bookAt(&now)
	for i := range maxTrackedSessions {
		all.mark(ref(i), true, true)
		now = now.Add(time.Second)
	}
	all.NoteInput(NewRef("server", "new"))
	if all.has(ref(0)) || !all.has(ref(1)) || !all.has(NewRef("server", "new")) {
		t.Fatal("with every other entry in flight, the least recently touched one goes and the new one stays")
	}
}

func TestTakeAuditDistinguishesFailureAndReplay(t *testing.T) {
	b := &Book{}
	ref := NewRef("box", "main")
	now := time.Now()
	observe := func(state string, at time.Time) {
		b.ObserveSessions(ref, []proto.Session{{SessionID: "main", Compaction: &proto.Compaction{State: state, StartedAt: at}}})
	}
	observe(proto.CompactionRunning, now)
	observe(proto.CompactionFailed, now)
	if _, ok := b.TakeAudit(ref); ok {
		t.Fatal("failed")
	}
	next := now.Add(time.Minute)
	observe(proto.CompactionDone, next)
	if since, ok := b.TakeAudit(ref); !ok || !since.Equal(next) {
		t.Fatal(since, ok)
	}
	observe(proto.CompactionDone, next)
	if _, ok := b.TakeAudit(ref); ok {
		t.Fatal("replay")
	}
}

func TestNativeContextDropRequestsOneProbe(t *testing.T) {
	b, now, advance := newTestBook()
	ref := NewRef("box", "main")
	before := *now
	row := proto.Session{SessionID: "main", ContextTokens: 100000, Status: proto.StatusDone, UpdatedAt: before}
	b.ObserveSessions(ref, []proto.Session{row})
	if _, ready := b.TakeAudit(ref); ready {
		t.Fatal("initial observation")
	}
	advance(time.Minute)
	row.ContextTokens = 20000
	row.UpdatedAt = *now
	b.ObserveSessions(ref, []proto.Session{row})
	if since, ready := b.TakeAudit(ref); !ready || !since.Equal(before) {
		t.Fatal(since, ready)
	}
	b.ObserveSessions(ref, []proto.Session{row})
	if _, ready := b.TakeAudit(ref); ready {
		t.Fatal("replayed sample")
	}
}

func TestNativeDropWithoutTimestampSkipsAudit(t *testing.T) {
	b, _, _ := newTestBook()
	ref := NewRef("box", "main")
	b.mu.Lock()
	b.stateLocked(ref).peakTokens = 100000
	b.mu.Unlock()
	b.ObserveSessions(ref, []proto.Session{{SessionID: "main", ContextTokens: 20000, Status: proto.StatusDone}})
	if _, ok := b.TakeAudit(ref); ok {
		t.Fatal("unbounded historical probe")
	}
}
