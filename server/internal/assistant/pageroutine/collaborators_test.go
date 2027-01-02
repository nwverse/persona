package pageroutine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestNewPanicsOnTypedNilHost(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("New((*fakeHost)(nil)) must panic")
		}
	}()
	var nilHost *fakeHost
	New(nilHost)
}

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	const (
		routine = "rt_fail_closed"
		pageID  = "pg_0000000000000077"
	)

	makeCases := func(t *testing.T) []struct {
		name string
		comp *Component
	} {
		t.Helper()
		base := &fakeHost{FakeBase: platformtest.NewBase(t)}
		var typedNilPages *recordingPages
		var typedNilRuntime *fakeHost
		return []struct {
			name string
			comp *Component
		}{
			{
				name: "nil_component",
				comp: nil,
			},
			{
				name: "omitted_options",
				comp: New(base),
			},
			{
				name: "explicit_nil_option",
				comp: New(base, nil),
			},
			{
				name: "explicit_nil_callbacks",
				comp: New(base,
					WithMachineIdentity(nil, nil),
					WithCallerPolicy(nil, nil, nil),
					WithSessionOrigin(nil),
					WithComponents(nil, nil, nil),
				),
			},
			{
				name: "nil_returning_getters",
				comp: New(base,
					WithComponents(
						func() *schedule.Component { return nil },
						func() Runtime { return nil },
						func() Pages { return nil },
					),
				),
			},
			{
				name: "typed_nil_returning_getters",
				comp: New(base,
					WithComponents(
						func() *schedule.Component { return nil },
						func() Runtime { return typedNilRuntime },
						func() Pages { return typedNilPages },
					),
				),
			},
			{
				name: "runtime_with_nil_starts",
				comp: New(base,
					WithComponents(
						func() *schedule.Component { return nil },
						func() Runtime { return &startingHost{fakeHost: base, starts: nil} },
						func() Pages { return nil },
					),
				),
			},
		}
	}

	for _, tc := range makeCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.comp

			// Machine identity defaults.
			if got := c.canonicalMachine("box-1"); got != "box-1" {
				t.Fatalf("canonicalMachine = %q, want box-1", got)
			}
			if !c.sameMachine("box-1", "box-1") {
				t.Fatal("sameMachine(box-1, box-1) = false, want true")
			}
			if c.sameMachine("", "") || c.sameMachine("box-1", "box-2") {
				t.Fatal("sameMachine fallback matched empty or distinct machines")
			}

			// Caller policy defaults must fail closed.
			if _, guest, err := c.guestOf(ctx, "box-1", "sess-1"); err == nil || guest {
				t.Fatalf("guestOf = (guest=%v, err=%v), want (false, non-nil error)", guest, err)
			}
			if c.backgroundSupervisor(ctx, "sess-1") {
				t.Fatal("backgroundSupervisor = true when unwired, want false")
			}
			if !c.outwardReader(ctx, "box-1", "sess-1") {
				t.Fatal("outwardReader = false when unwired, want conservative true")
			}

			// SessionOrigin default must fail closed with a non-nil error.
			if _, _, _, found, err := c.sessionOrigin(ctx, "box-1", "sess-1"); err == nil || found {
				t.Fatalf("sessionOrigin = (found=%v, err=%v), want (false, non-nil error)", found, err)
			}
			if ref, isTask, err := c.OriginTaskRefChecked(ctx, "box-1", "sess-1"); err == nil || isTask || ref != "" {
				t.Fatalf("OriginTaskRefChecked = (%q, %v, %v), want identity error", ref, isTask, err)
			} else {
				var auth *sessionauth.PageRoutineAuthorization
				if !errors.As(err, &auth) || auth.Reason() != "identity_read" {
					t.Fatalf("OriginTaskRefChecked err = %v, want identity_read", err)
				}
			}

			// Schedule / Runtime / Pages methods must fail closed without panicking.
			if id := c.Begin(ctx, "box-1", routine, routine, "sess-1"); id != "" {
				t.Fatalf("Begin = %q, want empty", id)
			}
			if err := c.Bind(ctx, "pending-1", "box-1", "sess-1"); err == nil {
				t.Fatal("Bind with unwired runtime returned nil error")
			}
			c.Finish(ctx, "pending-1", errors.New("abandoned"))
			if visitor, starting := c.StartingVisitor(ctx, "box-1", "sess-1"); visitor || starting {
				t.Fatalf("StartingVisitor = (%v, %v), want (false, false)", visitor, starting)
			}
			c.RunRecorded(ctx, routine, "run-1", "box-1", "sess-1")
			c.AccessChanged(ctx)
			c.Removed(ctx, pageID, routine)
			c.Restored(ctx, pageID, routine)
			c.Arm(ctx, pageID, routine, time.Now())
			c.Deleted(ctx, pageID, routine)
			c.Unbound(ctx, routine)
			c.CleanOrphans(ctx)
			if _, _, _, ok := c.Times(ctx, routine); ok {
				t.Fatal("Times = ok, want false")
			}
			if _, ok := c.BusyRun(ctx, routine, schedule.ErrTaskBusy); ok {
				t.Fatal("BusyRun = ok, want false")
			}
			if isRoutine, err := c.RoutineConversation(ctx, "box-1", "sess-1"); err == nil || isRoutine {
				t.Fatalf("RoutineConversation = (%v, %v), want (false, non-nil error)", isRoutine, err)
			}
			if _, _, ok, err := c.Of(ctx, "box-1", "sess-1"); err == nil || ok {
				t.Fatalf("Of = (ok=%v, err=%v), want (false, non-nil error)", ok, err)
			}
			// IsConversation withholds on identity-read failure (#34674).
			if !c.IsConversation(ctx, "box-1", "sess-1") {
				t.Fatal("IsConversation = false on unwired schedule, want fail-closed true")
			}
			if !c.IsSession(ctx, "sess-1") {
				t.Fatal("IsSession = false on unwired schedule, want fail-closed true")
			}
			if _, _, _, _, err := c.Grant(ctx, "box-1", "sess-1", routine, pageID, "patch", pageID, false); err == nil {
				t.Fatal("Grant = nil error, want fail-closed error")
			}
			if header, err := c.PrepareRun(ctx, schedule.Task{ID: routine, PageID: pageID}); err == nil || header != "" {
				t.Fatalf("PrepareRun = (%q, %v), want skip error", header, err)
			}
			_ = c.Rule(ctx, routine, i18n.En)
			if _, err := c.WritablePage(ctx, "box-1", "sess-1", pageID, false); err == nil {
				t.Fatal("WritablePage = nil error, want fail-closed error")
			}
			c.Refresh(ctx, pageID)
			c.StatusChanged(pageID)
		})
	}
}

func TestGrantIndividualUnwiredCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	const (
		routine = "rt_policy_check"
		pageID  = "pg_0000000000000088"
	)

	newStore := func() *grantTestPageStore {
		return &grantTestPageStore{
			pages: map[string]db.AssistantPageRow{
				pageID: {
					ID:        pageID,
					OwnerKind: db.AssistantPageOwnerMain,
					RoutineID: routine,
					Status:    db.AssistantPageActive,
					Version:   1,
					Watch:     json.RawMessage(`{"question":"Status","display":"status"}`),
				},
			},
			grants: map[string]bool{
				pageID + "\x00" + db.AssistantPageGrantRoutine + "\x00" + routine: true,
			},
		}
	}

	newSched := func(t *testing.T, st *grantTestPageStore) *schedule.Component {
		t.Helper()
		sched := schedule.New(grantTestScheduleHost{scheduleOn: scheduleOn{st: st}})
		now := time.Now().UTC()
		sc, err := sched.LockedSchedule(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sc.Tasks = []schedule.Task{{
			ID: routine, Title: "Daily", Prompt: "Refresh.", Repeat: schedule.RepeatDaily,
			Time: "09:00", Enabled: true, PageID: pageID,
			RunMachineID: "server", RunSessionID: "sess-1", LastSessionID: "sess-1", LastRun: now,
		}}
		sc.Runs = []schedule.ScheduleRun{{
			ID: "run-1", Kind: "routine", RefID: routine, At: now,
			Status: schedule.RunOK, MachineID: "server", SessionID: "sess-1", Conversation: "new",
		}}
		sc.Mu.Unlock()
		return sched
	}

	assertReason := func(t *testing.T, err error, wantReason string) {
		t.Helper()
		var auth *sessionauth.PageRoutineAuthorization
		if !errors.As(err, &auth) || auth.Reason() != wantReason {
			t.Fatalf("Grant err = %v, want reason %q", err, wantReason)
		}
	}

	t.Run("unwired_guest_of_fails_closed_as_identity_read", func(t *testing.T) {
		st := newStore()
		sched := newSched(t, st)
		_, base := newFake(t)
		starts := &sessionauth.PageRoutineStartBook{}
		starts.Begin("server", routine, pageID, "run-1", "sess-1", time.Now().UTC(), time.Now().UTC())
		c := New(base,
			WithCallerPolicy(nil, func(context.Context, string) bool { return false }, func(context.Context, string, string) bool { return false }),
			WithComponents(func() *schedule.Component { return sched }, func() Runtime { return &startingHost{fakeHost: base, starts: starts} }, func() Pages { return grantTestPages{store: st} }),
		)
		_, _, _, _, err := c.Grant(ctx, "server", "sess-1", routine, pageID, "patch", pageID, false)
		assertReason(t, err, "identity_read")
	})

	t.Run("unwired_outward_reader_fails_closed_as_outward_reader", func(t *testing.T) {
		st := newStore()
		sched := newSched(t, st)
		_, base := newFake(t)
		starts := &sessionauth.PageRoutineStartBook{}
		starts.Begin("server", routine, pageID, "run-1", "sess-1", time.Now().UTC(), time.Now().UTC())
		c := New(base,
			WithCallerPolicy(func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil }, func(context.Context, string) bool { return false }, nil),
			WithComponents(func() *schedule.Component { return sched }, func() Runtime { return &startingHost{fakeHost: base, starts: starts} }, func() Pages { return grantTestPages{store: st} }),
		)
		_, _, _, _, err := c.Grant(ctx, "server", "sess-1", routine, pageID, "patch", pageID, false)
		assertReason(t, err, "outward_reader")
	})

	t.Run("unwired_background_supervisor_defaults_false", func(t *testing.T) {
		st := newStore()
		sched := newSched(t, st)
		_, base := newFake(t)
		starts := &sessionauth.PageRoutineStartBook{}
		starts.Begin("server", routine, pageID, "run-1", "sess-1", time.Now().UTC(), time.Now().UTC())
		c := New(base,
			WithCallerPolicy(func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil }, nil, func(context.Context, string, string) bool { return false }),
			WithComponents(func() *schedule.Component { return sched }, func() Runtime { return &startingHost{fakeHost: base, starts: starts} }, func() Pages { return grantTestPages{store: st} }),
		)
		if _, _, _, _, err := c.Grant(ctx, "server", "sess-1", routine, pageID, "patch", pageID, false); err != nil {
			t.Fatalf("Grant with unwired BackgroundSupervisor = %v, want nil", err)
		}
	})

	t.Run("unwired_runtime_fails_closed_on_grant", func(t *testing.T) {
		st := newStore()
		sched := newSched(t, st)
		_, base := newFake(t)
		c := New(base,
			WithCallerPolicy(func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil }, func(context.Context, string) bool { return false }, func(context.Context, string, string) bool { return false }),
			WithComponents(func() *schedule.Component { return sched }, func() Runtime { return nil }, func() Pages { return grantTestPages{store: st} }),
		)
		_, _, _, _, err := c.Grant(ctx, "server", "sess-1", routine, pageID, "", "", true)
		assertReason(t, err, "identity_read")
	})

	t.Run("unwired_schedule_with_bound_pending_treats_starting_visitor_as_non_owner", func(t *testing.T) {
		_, base := newFake(t)
		starts := &sessionauth.PageRoutineStartBook{}
		starts.Begin("server", routine, pageID, "run-1", "sess-1", time.Now().UTC(), time.Now().UTC())
		c := New(base,
			WithComponents(nil, func() Runtime { return &startingHost{fakeHost: base, starts: starts} }, nil),
		)
		visitor, starting := c.StartingVisitor(ctx, "server", "sess-1")
		if !visitor || !starting {
			t.Fatalf("StartingVisitor = (%v, %v), want (true, true)", visitor, starting)
		}
	})

	t.Run("unwired_session_origin_never_falls_through_in_of", func(t *testing.T) {
		st := newStore()
		sched := newSched(t, st)
		_, base := newFake(t)
		starts := &sessionauth.PageRoutineStartBook{}
		c := New(base,
			WithComponents(func() *schedule.Component { return sched }, func() Runtime { return &startingHost{fakeHost: base, starts: starts} }, func() Pages { return grantTestPages{store: st} }),
		)
		_, _, ok, err := c.Of(ctx, "server", "sess-unknown")
		var auth *sessionauth.PageRoutineAuthorization
		if ok || !errors.As(err, &auth) || auth.Reason() != "identity_read" {
			t.Fatalf("Of with unwired SessionOrigin = (ok=%v, err=%v), want identity_read", ok, err)
		}
		if !c.IsConversation(ctx, "server", "sess-unknown") {
			t.Fatal("IsConversation with unwired SessionOrigin = false, want fail-closed true")
		}
	})

	t.Run("wired_options_delegate_directly", func(t *testing.T) {
		_, base := newFake(t)
		var canonicalGot, sameA, sameB string
		var guestCalled, bgCalled, outwardCalled, originCalled bool
		c := New(base,
			WithMachineIdentity(
				func(m string) string { canonicalGot = m; return "canon-" + m },
				func(a, b string) bool { sameA, sameB = a, b; return true },
			),
			WithCallerPolicy(
				func(context.Context, string, string) ([]string, bool, error) {
					guestCalled = true
					return []string{"g"}, true, nil
				},
				func(context.Context, string) bool { bgCalled = true; return true },
				func(context.Context, string, string) bool { outwardCalled = true; return false },
			),
			WithSessionOrigin(func(context.Context, string, string) (string, string, string, bool, error) {
				originCalled = true
				return conversationhistory.OriginTask, "canon-m1", "rt_origin", true, nil
			}),
		)
		if got := c.canonicalMachine("m1"); got != "canon-m1" || canonicalGot != "m1" {
			t.Fatalf("canonicalMachine = %q (got %q)", got, canonicalGot)
		}
		if !c.sameMachine("m1", "m2") || sameA != "m1" || sameB != "m2" {
			t.Fatalf("sameMachine did not delegate: %q, %q", sameA, sameB)
		}
		if _, guest, err := c.guestOf(ctx, "m1", "s1"); err != nil || !guest || !guestCalled {
			t.Fatalf("guestOf = (%v, %v, called=%v)", guest, err, guestCalled)
		}
		if !c.backgroundSupervisor(ctx, "s1") || !bgCalled {
			t.Fatal("backgroundSupervisor did not delegate")
		}
		if c.outwardReader(ctx, "m1", "s1") || !outwardCalled {
			t.Fatal("outwardReader did not delegate")
		}
		if ref, isTask, err := c.OriginTaskRefChecked(ctx, "m1", "s1"); err != nil || !isTask || ref != "rt_origin" || !originCalled {
			t.Fatalf("OriginTaskRefChecked = (%q, %v, %v, called=%v)", ref, isTask, err, originCalled)
		}
	})
}
