//go:build !assistant_shard || assistant_todo

package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// TestTodoReopenReleasesWritersWhileWaitingForIdleClose keeps the service-level ordering check: a reopen blocked on
// the idle-close fence must not hold the book write sequence. An unrelated named book write is the probe; the former
// direct lock acquisition and the private book-unit races moved with the book to task/book.
func TestTodoReopenReleasesWritersWhileWaitingForIdleClose(t *testing.T) {
	e := newTodoEnv(t, nil)
	s := e.s
	id := e.create("Reopen after idle close").ID
	done := true
	if _, err := s.editTodo(t.Context(), id, db.TodoEdit{
		Done: &done, SetResponsible: true,
		Responsible: &db.TodoResponsible{Kind: db.ResponsibleSession, MachineID: "server", SessionID: "worker"},
	}); err != nil {
		t.Fatal(err)
	}
	// An independent row keeps the probe clear of the reopen's business guards.
	probeID := e.create("Writer probe").ID
	release, why, ok := s.book().ReserveIdleClose("server", []string{"worker"}, s.canonical, &s.idleCloseFences)
	if !ok {
		t.Fatalf("idle close fence: %s", why)
	}
	defer release()

	reopened := make(chan error, 1)
	go func() {
		_, err := s.editTodo(t.Context(), id, todoDoneEdit(false))
		reopened <- err
	}()
	waitFor(t, "reopen at the idle-close fence", func() bool {
		for _, stack := range goroutineStacks() {
			if strings.Contains(stack, "lockWriting") &&
				strings.Contains(stack, "TestTodoReopenReleasesWritersWhileWaitingForIdleClose") {
				return true
			}
		}
		return false
	})
	probed := make(chan error, 1)
	go func() {
		until := time.Now().Add(time.Hour)
		_, err := s.setTodoSomeday(t.Context(), probeID, &until)
		probed <- err
	}()
	select {
	case err := <-probed:
		if err != nil {
			t.Fatalf("unrelated writer probe failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reopen held the book write sequence while waiting for the idle-close fence")
	}
	select {
	case err := <-reopened:
		t.Fatalf("reopen returned before the idle-close fence was released: %v", err)
	default:
	}
	release()
	select {
	case err := <-reopened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reopen did not finish after the idle-close fence was released")
	}
}
