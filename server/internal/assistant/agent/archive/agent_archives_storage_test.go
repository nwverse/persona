package archive

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

type archiveFailStore struct {
	*platformtest.MemStore
	failRead, failWrite bool
}

func (s *archiveFailStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == SettingKey && s.failRead {
		return false, errors.New("archive read failed")
	}
	return s.MemStore.Setting(ctx, key, out)
}
func (s *archiveFailStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == SettingKey && s.failWrite {
		return errors.New("archive write failed")
	}
	return s.MemStore.PutSetting(ctx, key, value)
}

func TestAgentSessionArchiveStorageFailure(t *testing.T) {
	ft, rows := archiveFixture(t)
	h := ft.o
	mid := "mac"
	store := &archiveFailStore{MemStore: ft.st, failRead: true}
	ft.h.SetStore(store)
	if w := archiveRequest(h, mid, "codex-session", "full", true); w.Code != 500 {
		t.Fatalf("read failure: %d", w.Code)
	}
	store.failRead, store.failWrite = false, true
	if w := archiveRequest(h, mid, "codex-session", "full", true); w.Code != 500 {
		t.Fatalf("write failure: %d", w.Code)
	}
	if len(archiveRows(t, h)) != 0 {
		t.Fatal("failed write changed visibility")
	}
	store.failWrite = false
	if w := archiveRequest(h, mid, "codex-session", "full", true); w.Code != 200 {
		t.Fatal(w.Body)
	}
	store.failWrite = true
	if w := archiveRequest(h, mid, "codex-session", "full", false); w.Code != 500 {
		t.Fatalf("failed restore: %d", w.Code)
	}
	if !h.ledger.records[archiveread.RuntimeListID(mid, "codex-session")].Archived {
		t.Fatal("failed restore committed in memory")
	}
	// A failed automatic restore must be retried even after the source goes idle.
	rows[1].Status = proto.StatusWorking
	ft.list(rows)
	if _, _, err := h.Inventory(t.Context(), mid); err == nil {
		t.Fatal("automatic restore did not report the failed write")
	}
	rows[1].Status = proto.StatusOffline
	store.failWrite = false
	ft.list(rows)
	inventory(t, h)
	if len(archiveRows(t, h)) != 0 {
		t.Fatal("busy observation lost after write failure")
	}
}

// archiveStall is m whose agent archive reads (read) or writes (!read) run stall instead.
type stalledStore struct {
	*platformtest.MemStore
	setting    func(context.Context, string, any) (bool, error)
	putSetting func(context.Context, string, any) error
}

func (s *stalledStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.setting(ctx, key, out)
}
func (s *stalledStore) PutSetting(ctx context.Context, key string, value any) error {
	return s.putSetting(ctx, key, value)
}

func archiveStall(m *platformtest.MemStore, read bool, stall func(ctx context.Context) error) *stalledStore {
	return &stalledStore{MemStore: m, setting: func(ctx context.Context, key string, out any) (bool, error) {
		if key == SettingKey && read {
			return false, stall(ctx)
		}
		return m.Setting(ctx, key, out)
	}, putSetting: func(ctx context.Context, key string, value any) error {
		if key == SettingKey && !read {
			return stall(ctx)
		}
		return m.PutSetting(ctx, key, value)
	}}
}

func TestAgentSessionArchiveBoundedStorageAndLock(t *testing.T) {
	for _, read := range []bool{true, false} {
		name := "write"
		if read {
			name = "read"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // the mutation's second of deadline passes on the fake clock
				ft, rows := archiveFixture(t)
				h := ft.o
				mid := "mac"
				if !read {
					ft.list(rows)
					inventory(t, h)
				}
				entered := make(chan struct{})
				store := archiveStall(ft.st, read, func(ctx context.Context) error {
					close(entered)
					<-ctx.Done()
					return ctx.Err()
				})
				ft.h.SetStore(store)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- h.Record(ctx, rows[0], true) }()
				<-entered
				// A contending paginated/list reader can cancel its wait for the gate.
				waiter, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
				defer stop()
				start := time.Now()
				if _, _, err := h.Sessions(waiter, mid, rows, h.Mark()); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("lock wait: %v", err)
				}
				if time.Since(start) > 500*time.Millisecond {
					t.Fatal("lock ignored reader deadline")
				}
				// Visibility reads do not acquire the mutation gate at all.
				h.Published().Row(mid, rows[0].SessionID)
				if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("store wait: %v", err)
				}
				if _, ok := h.ledger.records[archiveread.RuntimeListID(mid, rows[0].SessionID)]; ok {
					t.Fatal("timed-out mutation committed")
				}
			})
		})
	}
}

func TestAgentSessionArchiveHTTPStorageDeadline(t *testing.T) {
	for _, read := range []bool{true, false} {
		ft, _ := archiveFixture(t)
		h := ft.o
		mid := "mac"
		var budget time.Duration
		store := archiveStall(ft.st, read, func(ctx context.Context) error {
			deadline, ok := ctx.Deadline()
			if !ok {
				budget = -1
			} else {
				budget = time.Until(deadline)
			}
			return context.DeadlineExceeded
		})
		ft.h.SetStore(store)
		var w *httptest.ResponseRecorder
		if read {
			w = httptest.NewRecorder()
			h.ListHTTP(w, httptest.NewRequest("GET", "/api/v1/sessions/archived", nil))
		} else {
			w = archiveRequest(h, mid, "codex-session", "full", true)
		}
		if w.Code != 500 || budget <= 0 || budget > Timeout {
			t.Fatalf("read=%v code=%d deadline=%v", read, w.Code, budget)
		}
	}
}

func TestAgentSessionArchiveStoreBecomesReady(t *testing.T) {
	ft, rows := archiveFixture(t)
	key := archiveread.RuntimeListID("mac", rows[0].SessionID)
	persisted := map[string]archiveread.Record{key: {Session: archiveread.KeepSession(archiveread.Snapshot(rows[0])), Archived: true, ChangedAt: time.Now().UTC()}}
	if err := ft.st.PutSetting(t.Context(), SettingKey, persisted); err != nil {
		t.Fatal(err)
	}
	ft.h.SetStore(nil)
	if got, _, err := ft.o.Inventory(t.Context(), "mac"); err == nil || len(got) != len(rows) {
		t.Fatalf("unready store broke normal inventory: %+v", got)
	}
	w := httptest.NewRecorder()
	ft.o.ListHTTP(w, httptest.NewRequest("GET", "/api/v1/sessions/archived", nil))
	if w.Code != 500 {
		t.Fatalf("unready store reported an empty success: %d %s", w.Code, w.Body)
	}
	if ft.o.ledger.loaded || ft.o.ledger.snapshot.Load() != nil {
		t.Fatal("unready store cached an empty archive")
	}
	ft.h.SetStore(ft.st)
	if got := archiveRows(t, ft.o); len(got) != 1 || got[0].SessionID != rows[0].SessionID {
		t.Fatalf("late store lost persisted archives: %+v", got)
	}
	if w := archiveRequest(ft.o, "mac", rows[1].SessionID, "full", true); w.Code != 200 {
		t.Fatal(w.Body)
	}
	var saved map[string]archiveread.Record
	if _, err := ft.st.Setting(t.Context(), SettingKey, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 || !saved[key].Archived {
		t.Fatalf("later write overwrote existing archives: %+v", saved)
	}
}

func TestStoredActivityOnlyReportsPersistedArchivedSessions(t *testing.T) {
	ft, rows := archiveFixture(t)
	ctx := t.Context()
	for i, row := range rows {
		if err := ft.o.Record(ctx, row, i == 0); err != nil {
			t.Fatal(err)
		}
	}
	activity, err := StoredActivity(ctx, ft.st)
	if err != nil {
		t.Fatal(err)
	}
	if len(activity) != 1 || !activity[archiveread.RuntimeListID("mac", rows[0].SessionID)].Equal(rows[0].UpdatedAt) {
		t.Fatalf("wrong archived activity: %v", activity)
	}
	unavailable := &archiveFailStore{MemStore: ft.st, failRead: true}
	if got, err := StoredActivity(ctx, unavailable); err == nil || got != nil {
		t.Fatalf("unreadable archive counted as known activity: %v, %v", got, err)
	}
}
