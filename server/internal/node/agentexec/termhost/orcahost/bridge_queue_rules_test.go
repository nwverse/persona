package orcahost

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
)

// The moves make the order asked for, one a message at most, and only one where one message was dragged.
func TestOrcaQueueMoves(t *testing.T) {
	apply := func(now []string, moves []orcaQueueMove) []string {
		got := slices.Clone(now)
		for _, m := range moves {
			i := slices.Index(got, m.id)
			got = slices.Delete(got, i, i+1)
			at := len(got)
			if m.before != "" {
				at = slices.Index(got, m.before)
			}
			got = slices.Insert(got, at, m.id)
		}
		return got
	}
	now := []string{"a", "b", "c", "d", "e", "f"}
	for from := range now {
		for to := range now {
			want := slices.Delete(slices.Clone(now), from, from+1)
			want = slices.Insert(want, to, now[from])
			moves := orcaQueueMoves(now, want)
			if got := apply(now, moves); !slices.Equal(got, want) || len(moves) > 1 || from == to && len(moves) != 0 {
				t.Fatalf("drag %d to %d: %v by %v, want %v", from, to, got, moves, want)
			}
		}
	}
	for range 200 {
		want := slices.Clone(now)
		rand.Shuffle(len(want), func(i, j int) { want[i], want[j] = want[j], want[i] })
		if got := apply(now, orcaQueueMoves(now, want)); !slices.Equal(got, want) {
			t.Fatalf("%v by %v, want %v", got, orcaQueueMoves(now, want), want)
		}
	}
	if moves := orcaQueueMoves(nil, nil); moves != nil {
		t.Fatalf("an empty queue: %v", moves)
	}
}

// When a chat's queue is read with its head: at every refresh while the chat works; at rest once the chat changed, after a
// change made here, and now and then while a message waits; not again right after it could not be read.
func TestOrcaQueueDue(t *testing.T) {
	b := NewBridge(nil, nil, nil, nil)
	chat := func(state string, rev int64) orcaChat {
		return orcaChat{orca: "chat", agent: "codex", row: &orcart.AgentRow{State: state}, rev: rev}
	}
	st := &orcart.Status{Capabilities: []string{orcart.CapChatQueue}}
	read := func(waiting ...orcart.JournalItem) { b.noteQueue("chat", &orcart.Head{Queue: waiting}, time.Now()) }
	due := func(what string, c orcaChat, want bool) {
		t.Helper()
		if got := b.queueDue(c, st); got != want {
			t.Errorf("%s: due %v", what, got)
		}
	}
	if b.queueDue(chat("working", 1), &orcart.Status{}) {
		t.Error("due on an Orca without queues")
	}
	due("the first time", chat("done", 1), true)
	read()
	due("at rest", chat("done", 1), false)
	due("stopped since", chat("done", 2), true)
	read()
	due("at work", chat("working", 2), true)
	read(orcart.JournalItem{ItemID: "a"})
	due("still at work", chat("working", 2), true)
	read(orcart.JournalItem{ItemID: "a"})
	due("a message waits at rest", chat("done", 2), false)
	b.queues["chat"].readAt = time.Now().Add(-orcaQueueRest)
	due("…for a while", chat("done", 2), true)
	read()
	due("nothing waits any more", chat("done", 2), false)
	underWay := time.Now()
	b.queueChanged("chat")
	due("changed here", chat("done", 2), true)
	b.noteQueue("chat", &orcart.Head{}, underWay)
	due("…and only a read from before then came in", chat("done", 2), true)
	b.noteQueue("chat", &orcart.Head{Working: true, Taken: map[string]bool{"a": false}}, time.Now())
	due("Orca starts the next message", chat("done", 2), true)
	b.noteQueue("chat", &orcart.Head{Working: true}, time.Now())
	if !b.queues["chat"].live { // found by TestRapidOrcaChatQueue
		t.Error("a chat that works by its page while its row is behind is not watched between two refreshes")
	}
	read()
	due("it did", chat("done", 2), false)
	b.noteQueue("chat", nil, time.Now())
	due("it could not be read", chat("working", 3), false)
}
