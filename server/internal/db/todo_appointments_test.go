package db

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestConcurrentAppointmentCreationAndStaleWriters(t *testing.T) {
	database := open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	owner := assistantwire.AppointmentInstallation{StorageID: "slot", Extension: "example", InstalledAt: now}
	due := now.Add(time.Hour)
	results := make(chan error, 2)
	start := make(chan struct{})
	for index := range 2 {
		go func() {
			<-start
			appointment := TodoAppointment{Owner: owner, Ref: "next", Binding: wire.AppointmentBinding(fmt.Sprintf("binding-%d", index)),
				Approval: wire.AppointmentApprovalID(fmt.Sprintf("approval-%d", index))}
			results <- database.CreateTodo(ctx, TodoRow{ID: fmt.Sprintf("todo_%d", index), Title: "Visit", CreatedAt: now,
				UpdatedAt: now, DueAt: &due, ItemType: ItemTypePersonal, Appointment: &appointment})
		}()
	}
	close(start)
	winners := 0
	for range 2 {
		if err := <-results; err == nil {
			winners++
		} else if !errors.Is(err, ErrAppointmentChanged) {
			t.Fatal(err)
		}
	}
	rows, err := database.ListTodos(ctx)
	if err != nil || winners != 1 || len(rows) != 1 {
		t.Fatalf("%d winners, %d to-dos: %v", winners, len(rows), err)
	}
	bound, err := database.Appointment(ctx, owner, "next")
	if err != nil || bound.TodoID != rows[0].ID || !bound.DueAt.Equal(due) {
		t.Fatalf("binding did not commit with its to-do: %+v %v", bound, err)
	}
	replay := bound
	replay.Ref, replay.Binding = "different", "different"
	if err := database.CreateTodo(ctx, TodoRow{ID: "todo_replay", Title: "Visit", CreatedAt: now, UpdatedAt: now,
		DueAt: &due, ItemType: ItemTypePersonal, Appointment: &replay}); !errors.Is(err, ErrAppointmentChanged) {
		t.Fatalf("one approval created two bookings: %v", err)
	}
	stale := WithAppointmentGuard(ctx, bound)
	manual := due.Add(time.Hour)
	if _, err := database.EditTodo(ctx, bound.TodoID, TodoEdit{SetDue: true, DueAt: &manual}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := database.DeleteTodo(stale, bound.TodoID); !errors.Is(err, ErrAppointmentChanged) {
		t.Fatalf("cancel after owner edit: %v", err)
	}
	done := true
	if _, err := database.EditTodo(stale, bound.TodoID, TodoEdit{Done: &done}, now.Add(2*time.Second)); !errors.Is(err, ErrAppointmentChanged) {
		t.Fatalf("finish after owner edit: %v", err)
	}
	itemType := ItemTypeTask
	if _, err := database.EditTodo(ctx, bound.TodoID, TodoEdit{ItemType: &itemType}, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	current, err := database.Appointment(ctx, owner, "next")
	if err != nil || current.TodoID != "" || current.DueAt != nil || current.Binding != bound.Binding {
		t.Fatalf("a task must not remain writable as a personal appointment: %+v %v", current, err)
	}
}
