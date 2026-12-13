package appointments

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandaloneAppointmentLifecycle(test *testing.T) {
	test.Run("fresh", func(test *testing.T) { checkAppointmentLifecycle(test, nil, false) })
	test.Run("empty switch", func(test *testing.T) { checkAppointmentLifecycle(test, &db.ModuleSwitch{}, false) })
	test.Run("disabled", func(test *testing.T) {
		checkAppointmentLifecycle(test, &db.ModuleSwitch{Disabled: []string{modapi.PersonalTodosModule}}, false)
	})
	test.Run("disabled wins", func(test *testing.T) {
		checkAppointmentLifecycle(test, &db.ModuleSwitch{
			Enabled: []string{modapi.PersonalTodosModule}, Disabled: []string{modapi.PersonalTodosModule},
		}, false)
	})
}

func TestLinkedAppointmentLifecycle(test *testing.T) {
	checkAppointmentLifecycle(test, &db.ModuleSwitch{Enabled: []string{modapi.PersonalTodosModule}}, true)
}

func checkAppointmentLifecycle(test *testing.T, modules *db.ModuleSwitch, linked bool) {
	test.Helper()
	database := callDatabase(test)
	now := time.Now().UTC().Truncate(time.Microsecond)
	owner := assistantwire.AppointmentInstallation{Extension: "sample", StorageID: "slot", InstalledAt: now.Add(-time.Hour)}
	ctx := assistantwire.WithAppointmentCaller(test.Context(), owner, func() bool { return true })
	if modules != nil {
		if err := database.PutSetting(ctx, db.ModulesSettingKey, modules); err != nil {
			test.Fatal(err)
		}
	}
	host := &callHost{phone: &testPhone{database: database, onRing: func(context.Context, assistantwire.CallRing) assistantwire.CallRingResult {
		return assistantwire.CallRingResult{Devices: 1}
	}}}
	call := func(method string, input any) any {
		test.Helper()
		result, err := callRequest(ctx, host, method, input)
		if err != nil {
			test.Fatalf("%s: %v", method, err)
		}
		return result
	}
	approve := func(id wire.AppointmentApprovalID) {
		test.Helper()
		allow := true
		if err := database.FinishInteraction(ctx, string(id), "resolved", &proto.Resolution{Allow: &allow}); err != nil {
			test.Fatal(err)
		}
	}
	book := func(input wire.AppointmentBookParams) wire.AppointmentOccurrence {
		test.Helper()
		input.ApprovalID = call("appointments.book", input).(wire.AppointmentBooking).ApprovalID
		approve(input.ApprovalID)
		booking := call("appointments.book", input).(wire.AppointmentBooking)
		row, err := database.Appointment(ctx, owner, input.ExternalRef)
		if err != nil || (row.TodoID != "") != linked || row.Binding == "" || row.Binding != booking.Binding || row.DueAt == nil || !row.DueAt.Equal(input.DueAt) || row.Title != "Visit" {
			test.Fatalf("booking (linked=%v): %+v %v", linked, row, err)
		}
		if linked {
			todo, err := database.GetTodo(ctx, row.TodoID)
			if err != nil || todo == nil || todo.ItemType != db.ItemTypePersonal || todo.Title != row.Title || todo.DueAt == nil || !todo.DueAt.Equal(*row.DueAt) {
				test.Fatalf("personal projection: %+v %v", todo, err)
			}
		} else if rows, err := database.ListTodos(ctx); err != nil || len(rows) != 0 {
			test.Fatalf("unexpected personal projections: %d %v", len(rows), err)
		}
		return wire.AppointmentOccurrence{ExternalRef: row.Ref, Binding: row.Binding, ExpectedDueAt: input.DueAt}
	}
	first := book(wire.AppointmentBookParams{ExternalRef: "opaque-first", Title: "Visit", DueAt: now.Add(time.Hour)})
	second := book(wire.AppointmentBookParams{ExternalRef: "opaque-second", Title: "Visit", DueAt: now.Add(2 * time.Hour)})
	moved := book(wire.AppointmentBookParams{ExternalRef: first.ExternalRef, Binding: first.Binding, ExpectedDueAt: first.ExpectedDueAt, DueAt: now.Add(3 * time.Hour)})
	view := call("appointments.availability", wire.AppointmentQuery{ExternalRef: second.ExternalRef}).(wire.AppointmentAvailability)
	if moved.Binding != first.Binding || len(view.Conflicts) != 1 || !view.Conflicts[0].Equal(moved.ExpectedDueAt) {
		test.Fatalf("reschedule or self-exclusion: %+v %+v", moved, view)
	}
	if _, err := callRequest(ctx, host, "appointments.cancel", first); !errors.Is(err, changed) {
		test.Fatalf("stale cancel: %v", err)
	}
	ring := wire.AppointmentRingParams{Occurrence: moved, Mode: wire.AppointmentRingModeManual, Brief: "Visit"}
	ring.ApprovalID = call("appointments.ring", ring).(wire.AppointmentRingResult).ApprovalID
	approve(ring.ApprovalID)
	result := call("appointments.ring", ring).(wire.AppointmentRingResult)
	replay := call("appointments.ring", ring).(wire.AppointmentRingResult)
	status := wire.AppointmentStatusParams{Occurrence: moved, Receipt: result.Receipt}
	if result.Receipt == "" || result.Receipt != replay.Receipt || host.phone.rings.Load() != 1 || !call("appointments.status", status).(wire.AppointmentCallStatus).Found {
		test.Fatalf("receipt replay: %+v %+v", result, replay)
	}
	if call("appointments.cancel", moved).(wire.AppointmentBooking).State != wire.AppointmentStateCancelled ||
		call("appointments.finish", second).(wire.AppointmentBooking).State != wire.AppointmentStateDone {
		test.Fatal("incorrect terminal state")
	}
	if _, err := callRequest(ctx, host, "appointments.status", status); !errors.Is(err, changed) {
		test.Fatalf("status after cancellation: %v", err)
	}
	if view := call("appointments.availability", wire.AppointmentQuery{ExternalRef: "other"}).(wire.AppointmentAvailability); len(view.Conflicts) != 0 {
		test.Fatalf("terminal conflicts: %+v", view)
	}
	rows, err := database.ListTodos(ctx)
	if err != nil || (!linked && len(rows) != 0) || (linked && (len(rows) != 1 || rows[0].DoneAt == nil)) {
		test.Fatalf("terminal projections (linked=%v): %+v %v", linked, rows, err)
	}
}
