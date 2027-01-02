package work

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func TestClosedTurnLogKeepsRecentEntriesWithinBound(t *testing.T) {
	s := New()
	done := time.Now()
	todo := todobook.Todo{ID: "todo_recent", DoneAt: &done}
	first := func(session string) bool {
		return s.FirstClosedDiagnostic(todo, "box", session, "ignored start")
	}
	for i := range maxClosedTurnLogs {
		if !first(strconv.Itoa(i)) {
			t.Fatalf("new session %d was suppressed", i)
		}
	}
	if first("0") {
		t.Fatal("logged a repeated start")
	}
	if !first("new") || first("0") || !first("1") {
		t.Fatal("adding a new entry should evict the least recently seen diagnostic")
	}
	if n := len(s.closedTurnLogs); n != maxClosedTurnLogs {
		t.Fatalf("retained %d diagnostics, want %d", n, maxClosedTurnLogs)
	}
	todo.ID = "todo_other"
	if !first("0") {
		t.Fatal("suppressed a different task closed at the same instant")
	}
}

func TestClosedTurnLoggedCapBoundsMemory(t *testing.T) {
	s := New()
	now := time.Now().UTC()
	for i := 0; i < closedTurnLoggedCap+10; i++ {
		td := todobook.Todo{ID: fmt.Sprintf("todo_%04d", i), DoneAt: &now}
		if !s.FirstClosedEdge(td, "box", "s1", true) {
			t.Fatalf("first call for %s unexpectedly suppressed", td.ID)
		}
		if s.FirstClosedEdge(td, "box", "s1", true) {
			t.Fatalf("repeat call for %s was not suppressed", td.ID)
		}
	}
	s.mu.Lock()
	n := len(s.closedTurnLogged)
	s.mu.Unlock()
	if n > closedTurnLoggedCap {
		t.Fatalf("closedTurnLogged grew to %d > cap %d", n, closedTurnLoggedCap)
	}
}
