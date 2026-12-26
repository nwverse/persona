package maincompact

import (
	"fmt"
	"testing"
	"time"
)

// fullBook is a book holding maxTrackedSessions conversations, each noted once, on a clock that advances a second a
// note, and the clock's current time.
func fullBook(b *testing.B) (*Book, *time.Time) {
	b.Helper()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	book := &Book{}
	book.SetNow(func() time.Time { return now })
	for i := range maxTrackedSessions {
		book.NoteInput(NewRef("box", fmt.Sprintf("seed-%04d", i)))
		now = now.Add(time.Second)
	}
	return book, &now
}

// A message's input note to a conversation the book already holds: the common case on the send path.
func BenchmarkBookNoteInputKnownConversation(b *testing.B) {
	book, _ := fullBook(b)
	ref := NewRef("box", "seed-0064")
	b.ReportAllocs()
	for b.Loop() {
		book.NoteInput(ref)
	}
}

// A message's input note to a conversation the full book does not hold: every note adds an entry and evicts one, the
// worst case for the eviction rule's scan.
func BenchmarkBookNoteInputNewConversationOnAFullBook(b *testing.B) {
	book, now := fullBook(b)
	refs := make([]Ref, 4096)
	for i := range refs {
		refs[i] = NewRef("box", fmt.Sprintf("new-%04d", i))
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		book.NoteInput(refs[i%len(refs)])
		*now = now.Add(time.Second)
		i++
	}
}
