package maincompact

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type bookEntry struct {
	observed, inFlight bool
	touched            time.Time
}

// entries is the book's per-session flags that eviction reads.
func (b *Book) entries() map[Ref]bookEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[Ref]bookEntry, len(b.bySession))
	for ref, st := range b.bySession {
		out[ref] = bookEntry{st.observed, st.inFlight, st.touched}
	}
	return out
}

// evictionVictim is the entry other than keep that the book must evict from a full map: first one no tracked path
// observed, then any not in flight, then any; the least recently touched, by machine and session among equals.
func evictionVictim(entries map[Ref]bookEntry, keep Ref) (Ref, bool) {
	tiers := []func(bookEntry) bool{
		func(e bookEntry) bool { return !e.inFlight && !e.observed },
		func(e bookEntry) bool { return !e.inFlight },
		func(bookEntry) bool { return true },
	}
	for _, eligible := range tiers {
		var refs []Ref
		for ref, e := range entries {
			if ref != keep && eligible(e) {
				refs = append(refs, ref)
			}
		}
		if len(refs) == 0 {
			continue
		}
		return slices.MinFunc(refs, func(a, b Ref) int {
			if c := entries[a].touched.Compare(entries[b].touched); c != 0 {
				return c
			}
			if a.machine != b.machine {
				return compareStrings(a.machine, b.machine)
			}
			return compareStrings(a.session, b.session)
		}), true
	}
	return Ref{}, false
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Any sequence of notes (every conversation), session rows (the tracked conversations, idle, compacting or done) and
// clock steps keeps the book at most maxTrackedSessions entries, always keeps the conversation just used, touched now,
// and evicts exactly the entry the eviction rule names: no observed entry while an unobserved one can go, no entry in
// flight while another can go, the least recently touched first, deterministically among equals.
func TestBookEvictionFollowsItsRule(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
		b := &Book{pendingTimeout: 24 * time.Hour}
		b.SetNow(func() time.Time { return now })
		steps := rapid.IntRange(1, 600).Draw(rt, "steps")
		for step := range steps {
			i := rapid.IntRange(0, 199).Draw(rt, "conversation")
			ref := NewRef(fmt.Sprintf("m%d", i%2), fmt.Sprintf("s%03d", i))
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			if rapid.Bool().Draw(rt, "clock steps") {
				now = now.Add(time.Second)
			}
			before := b.entries()
			_, exists := before[ref]
			victim, evicts := Ref{}, false
			if !exists && len(before) >= maxTrackedSessions {
				victim, evicts = evictionVictim(before, ref)
			}
			row := proto.Session{SessionID: ref.session, Status: proto.StatusIdle}
			switch op {
			case 0:
				b.NoteInput(ref)
			case 1:
				b.NoteTurnEnded(ref)
			case 2:
				b.ObserveSessions(ref, []proto.Session{row})
			case 3:
				row.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: now}
				b.ObserveSessions(ref, []proto.Session{row})
			case 4:
				row.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: now.Add(-time.Minute)}
				b.ObserveSessions(ref, []proto.Session{row})
			}
			after := b.entries()
			if len(after) > maxTrackedSessions {
				rt.Fatalf("step %d: %d entries, over %d", step, len(after), maxTrackedSessions)
			}
			if e, ok := after[ref]; !ok || !e.touched.Equal(now) {
				rt.Fatalf("step %d: %v present=%v touched %v, want present and touched %v", step, ref, ok, e.touched, now)
			}
			for r := range before {
				_, kept := after[r]
				if gone := evicts && r == victim; kept == gone {
					rt.Fatalf("step %d: %v kept=%v, the rule evicts %v (evicts=%v)", step, r, kept, victim, evicts)
				}
			}
			if want := len(before) + map[bool]int{true: 0, false: 1}[exists] - map[bool]int{true: 1, false: 0}[evicts]; len(after) != want {
				rt.Fatalf("step %d: %d entries, want %d", step, len(after), want)
			}
		}
	})
}
