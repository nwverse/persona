package views

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestNewPanicsOnNilHost(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("New(nil) must panic")
		}
	}()
	New(nil)
}

type scopeContractPageStore struct {
	platformtest.MemStore
	PageStore
	page     db.AssistantPageRow
	paused   bool
	noChange bool
}

func (s *scopeContractPageStore) AssistantPage(_ context.Context, id string) (*db.AssistantPageRow, error) {
	if id != s.page.ID {
		return nil, db.ErrAssistantPageNotFound
	}
	row := s.page
	row.Paused = s.paused
	return &row, nil
}

func (s *scopeContractPageStore) PauseAssistantPage(_ context.Context, id string, pause bool, _ time.Time) (*db.AssistantPageRow, bool, error) {
	if id != s.page.ID {
		return nil, false, db.ErrAssistantPageNotFound
	}
	changed := !s.noChange && s.paused != pause
	s.paused = pause
	row := s.page
	row.Paused = s.paused
	return &row, changed, nil
}

func (s *scopeContractPageStore) AssistantPageActions(_ context.Context, _ string, _ int) ([]db.AssistantPageActionRow, error) {
	return nil, nil
}

func (s *scopeContractPageStore) AssistantPageReadings(_ context.Context, _ string, _ int) ([]db.AssistantPageReadingRow, error) {
	return nil, nil
}

func (s *scopeContractPageStore) HasAssistantPageDataGrant(_ context.Context, _, _, _ string) (bool, error) {
	return s.page.RoutineID != "", nil
}

type contractPageRoutines struct {
	PageRoutines
	routineConv   bool
	accessChanged int
}

func (r *contractPageRoutines) RoutineConversation(context.Context, string, string) (bool, error) {
	return r.routineConv, nil
}

func (r *contractPageRoutines) Times(context.Context, string) (time.Time, time.Time, time.Time, bool) {
	return time.Time{}, time.Time{}, time.Time{}, false
}

func (r *contractPageRoutines) AccessChanged(context.Context) {
	r.accessChanged++
}

type contractViewsHost struct {
	onStore
	dashboards      bool
	outward         bool
	startingOutward bool
	startingRoutine bool
	starting        bool
	scopeCalls      int
	routines        PageRoutines
}

func (h *contractViewsHost) AssistantID() string                    { return assistantwire.AssistantID }
func (h *contractViewsHost) DashboardsSetting(context.Context) bool { return h.dashboards }
func (h *contractViewsHost) GuestOf(context.Context, string, string) ([]string, bool, error) {
	return nil, false, nil
}
func (h *contractViewsHost) OutwardReader(context.Context, string, string) bool { return h.outward }
func (h *contractViewsHost) IsBackground(context.Context, string) bool          { return false }
func (h *contractViewsHost) SupervisionHoldKey(_ context.Context, self string) string {
	return self
}
func (h *contractViewsHost) MainChat(context.Context) (string, string) { return "server", "main-1" }
func (h *contractViewsHost) SameMachine(a, b string) bool              { return a == b }
func (h *contractViewsHost) CanonicalMachine(machine string) string    { return machine }
func (h *contractViewsHost) AgentCallerSpace(context.Context, string, string) string {
	return ""
}
func (h *contractViewsHost) StartingPageScope(context.Context, string, string) (outward, routine, starting bool) {
	h.scopeCalls++
	return h.startingOutward, h.startingRoutine, h.starting
}
func (h *contractViewsHost) PageRoutines() PageRoutines { return h.routines }

func TestStartingPageScopeExplicitContract(t *testing.T) {
	ctx := context.Background()
	st := &scopeContractPageStore{}

	t.Run("starting_outward_denies_page_and_web_publish_even_when_outward_reader_false", func(t *testing.T) {
		routines := &contractPageRoutines{}
		h := &contractViewsHost{
			onStore:         onStore{fakeHub: newFakeHub().withMachine(), store: st},
			dashboards:      true,
			outward:         false,
			startingOutward: true,
			starting:        true,
			routines:        routines,
		}
		c := New(h)
		if c.WebPublishListed(ctx, "server", "conv-1") {
			t.Fatal("starting outward conversation must not list web_publish")
		}
		if _, err := c.PageCallerOf(ctx, "server", "conv-1", true); err == nil || !strings.Contains(err.Error(), "writes to other people") {
			t.Fatalf("PageCallerOf(listing=true) = %v, want outward refusal", err)
		}
		if h.scopeCalls != 2 {
			t.Fatalf("StartingPageScope called %d times, want 2", h.scopeCalls)
		}
	})

	t.Run("starting_owner_overrides_outward_reader_on_listing", func(t *testing.T) {
		routines := &contractPageRoutines{}
		h := &contractViewsHost{
			onStore:         onStore{fakeHub: newFakeHub().withMachine(), store: st},
			dashboards:      true,
			outward:         true,
			startingOutward: false,
			starting:        true,
			routines:        routines,
		}
		c := New(h)
		if !c.WebPublishListed(ctx, "server", "main-1") {
			t.Fatal("starting owner conversation must keep web_publish")
		}
		if _, err := c.PageCallerOf(ctx, "server", "main-1", true); err != nil {
			t.Fatalf("PageCallerOf(listing=true) = %v, want nil", err)
		}
	})

	t.Run("starting_routine_denies_page_caller_even_when_routine_conversation_false", func(t *testing.T) {
		routines := &contractPageRoutines{routineConv: false}
		h := &contractViewsHost{
			onStore:         onStore{fakeHub: newFakeHub().withMachine(), store: st},
			dashboards:      true,
			startingRoutine: true,
			starting:        true,
			routines:        routines,
		}
		c := New(h)
		if _, err := c.PageCallerOf(ctx, "server", "conv-rt", true); err == nil || !strings.Contains(err.Error(), "scheduled routine") {
			t.Fatalf("PageCallerOf(listing=true) = %v, want routine refusal", err)
		}
	})
}

func TestPauseAndResumeInvokeExplicitPageRoutinesAccessChanged(t *testing.T) {
	ctx := context.Background()
	pageID := db.NewAssistantPageID()
	newStore := func(routineID string) *scopeContractPageStore {
		return &scopeContractPageStore{
			page: db.AssistantPageRow{
				ID:        pageID,
				Title:     "Daily metrics",
				OwnerKind: db.AssistantPageOwnerMain,
				Status:    db.AssistantPageActive,
				Version:   1,
				RoutineID: routineID,
				View:      json.RawMessage(`{"fallback":"Metrics","sections":[{"items":[{"type":"text","key":"k1","text":"ok"}]}]}`),
				Watch:     json.RawMessage(`{"question":"Count","display":"number"}`),
				ContentAt: time.Now().UTC(),
			},
		}
	}

	t.Run("bound_page_notifies_access_changed_on_pause_and_resume", func(t *testing.T) {
		st := newStore("rt_metrics")
		routines := &contractPageRoutines{}
		h := &contractViewsHost{
			onStore:    onStore{fakeHub: newFakeHub().withMachine(), store: st},
			dashboards: true,
			routines:   routines,
		}
		c := New(h)

		if _, err := c.PageUI(ctx, i18n.En, pageID, wire.UIRequest{Action: "persona.pause", Context: &wire.UIContext{UIVersion: 10}}, "phone"); err != nil {
			t.Fatalf("persona.pause: %v", err)
		}
		if routines.accessChanged != 1 {
			t.Fatalf("AccessChanged after pause = %d, want 1", routines.accessChanged)
		}
		// Repeating pause when already paused is a no-op and must not re-notify.
		if _, err := c.PageUI(ctx, i18n.En, pageID, wire.UIRequest{Action: "persona.pause", Context: &wire.UIContext{UIVersion: 10}}, "phone"); err != nil {
			t.Fatalf("repeat persona.pause: %v", err)
		}
		if routines.accessChanged != 1 {
			t.Fatalf("AccessChanged after no-op pause = %d, want 1", routines.accessChanged)
		}
		if _, err := c.PageUI(ctx, i18n.En, pageID, wire.UIRequest{Action: "persona.resume", Context: &wire.UIContext{UIVersion: 10}}, "phone"); err != nil {
			t.Fatalf("persona.resume: %v", err)
		}
		if routines.accessChanged != 2 {
			t.Fatalf("AccessChanged after resume = %d, want 2", routines.accessChanged)
		}
	})

	t.Run("unbound_page_does_not_notify_access_changed", func(t *testing.T) {
		st := newStore("")
		routines := &contractPageRoutines{}
		h := &contractViewsHost{
			onStore:    onStore{fakeHub: newFakeHub().withMachine(), store: st},
			dashboards: true,
			routines:   routines,
		}
		c := New(h)
		if _, err := c.PageUI(ctx, i18n.En, pageID, wire.UIRequest{Action: "persona.pause", Context: &wire.UIContext{UIVersion: 10}}, "phone"); err != nil {
			t.Fatalf("persona.pause unbound: %v", err)
		}
		if routines.accessChanged != 0 {
			t.Fatalf("AccessChanged on unbound page = %d, want 0", routines.accessChanged)
		}
	})

	t.Run("nil_page_routines_fails_fast_instead_of_silently_skipping_invalidation", func(t *testing.T) {
		st := newStore("rt_metrics")
		h := &contractViewsHost{
			onStore:    onStore{fakeHub: newFakeHub().withMachine(), store: st},
			dashboards: true,
			routines:   nil,
		}
		c := New(h)
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected fail-fast panic when PageRoutines() is nil on bound page pause")
			}
		}()
		_, _ = c.PageUI(ctx, i18n.En, pageID, wire.UIRequest{Action: "persona.pause", Context: &wire.UIContext{UIVersion: 10}}, "phone")
	})

	var _ platform.Store = (*scopeContractPageStore)(nil)
}
