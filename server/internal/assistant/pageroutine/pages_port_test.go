package pageroutine

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
)

func TestNewPanicsOnNilHost(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("New(nil) must panic")
		}
	}()
	New(nil)
}

type narrowUnbindStore struct {
	views.PageStore
	unboundRow *db.AssistantPageRow
	fullRow    *db.AssistantPageRow
}

func (s *narrowUnbindStore) UnbindAssistantPageByRoutine(_ context.Context, _ string, _ time.Time) (*db.AssistantPageRow, error) {
	return s.unboundRow, nil
}

func (s *narrowUnbindStore) AssistantPage(_ context.Context, _ string) (*db.AssistantPageRow, error) {
	return s.fullRow, nil
}

type recordingPages struct {
	manager        bool
	store          views.PageStore
	dashboardsOn   bool
	unboundPage    string
	unboundRoutine string
	unboundEpoch   int64
	redrawnID      string
	changedID      string
	changedKind    views.PageChange
}

func (p *recordingPages) PagesManager() bool                 { return p.manager }
func (p *recordingPages) PageStore() (views.PageStore, bool) { return p.store, p.store != nil }
func (p *recordingPages) DashboardsOn(context.Context) bool  { return p.dashboardsOn }
func (p *recordingPages) PageCallerOf(context.Context, string, string, bool) (views.PageCaller, error) {
	return views.PageCaller{}, nil
}
func (p *recordingPages) WritablePage(context.Context, views.PageStore, views.PageCaller, string) (*db.AssistantPageRow, error) {
	return nil, nil
}
func (p *recordingPages) FillKeys(context.Context, views.PageStore, string) error { return nil }
func (p *recordingPages) RedrawPageOffer(_ context.Context, row *db.AssistantPageRow, _ *wire.View) {
	if row != nil {
		p.redrawnID = row.ID
	}
}
func (p *recordingPages) PageChanged(ui string, c views.PageChange) {
	p.changedID, p.changedKind = ui, c
}
func (p *recordingPages) PageRoutineUnbound(pageID, routineID string, epoch int64) {
	p.unboundPage, p.unboundRoutine, p.unboundEpoch = pageID, routineID, epoch
}

type narrowPagesHost struct {
	*fakeHost
	pages         Pages
	accessChanged int
}

func (h *narrowPagesHost) AccessChanged(context.Context) { h.accessChanged++ }

func (h *narrowPagesHost) options() []Option {
	return append(h.fakeHost.options(), WithComponents(nil, func() Runtime { return h }, func() Pages { return h.pages }))
}

func TestPagesNarrowPortWithoutViewsComponent(t *testing.T) {
	ctx := context.Background()

	t.Run("unbind_kept_page_notifies_narrow_pages_and_access_changed", func(t *testing.T) {
		_, base := newFake(t)
		st := &narrowUnbindStore{
			unboundRow: &db.AssistantPageRow{
				ID:           "pg_0000000000000001",
				Status:       db.AssistantPageActive,
				RoutineEpoch: 7,
			},
		}
		pages := &recordingPages{manager: true, store: st, dashboardsOn: true}
		h := &narrowPagesHost{fakeHost: base, pages: pages}
		c := New(h, h.options()...)

		c.Unbound(ctx, "rt_1")
		if h.accessChanged != 1 {
			t.Fatalf("AccessChanged = %d, want 1", h.accessChanged)
		}
		if pages.unboundPage != "pg_0000000000000001" || pages.unboundRoutine != "rt_1" || pages.unboundEpoch != 7 {
			t.Fatalf("PageRoutineUnbound = (%q, %q, %d)", pages.unboundPage, pages.unboundRoutine, pages.unboundEpoch)
		}
		if pages.changedID != "pg_0000000000000001" || pages.changedKind != views.PageContent {
			t.Fatalf("PageChanged = (%q, %v), want content change", pages.changedID, pages.changedKind)
		}
	})

	t.Run("unbind_draft_page_redraws_offer_via_narrow_pages", func(t *testing.T) {
		_, base := newFake(t)
		draft := &db.AssistantPageRow{
			ID:           "pg_0000000000000002",
			Status:       db.AssistantPageDraft,
			RoutineEpoch: 3,
		}
		st := &narrowUnbindStore{unboundRow: draft, fullRow: draft}
		pages := &recordingPages{manager: true, store: st, dashboardsOn: true}
		h := &narrowPagesHost{fakeHost: base, pages: pages}
		c := New(h, h.options()...)

		c.Unbound(ctx, "rt_draft")
		if pages.redrawnID != draft.ID || pages.changedID != "" {
			t.Fatalf("draft unbind redrawn=%q changed=%q, want redrawn=%q changed=\"\"", pages.redrawnID, pages.changedID, draft.ID)
		}
	})

	t.Run("status_changed_and_access_changed_delegate", func(t *testing.T) {
		_, base := newFake(t)
		pages := &recordingPages{manager: true}
		h := &narrowPagesHost{fakeHost: base, pages: pages}
		c := New(h, h.options()...)

		c.StatusChanged("pg_0000000000000003")
		if pages.changedID != "pg_0000000000000003" || pages.changedKind != views.PageStatus {
			t.Fatalf("StatusChanged = (%q, %v), want status change", pages.changedID, pages.changedKind)
		}
		c.AccessChanged(ctx)
		if h.accessChanged != 1 {
			t.Fatalf("AccessChanged = %d, want 1", h.accessChanged)
		}
	})
}
