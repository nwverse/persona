package recovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

type registryTestStore struct {
	restores int
}

func (registryTestStore) List(context.Context, extension.Record) (any, error) {
	return map[string]any{"accounts": []any{}}, nil
}

func (s *registryTestStore) Restore(context.Context, extension.Record, string, time.Time) error {
	s.restores++
	return nil
}

type registryTestLookup struct{ record extension.Record }

func (l registryTestLookup) SnapshotExact(id string) *extension.Extension {
	if l.record.ID == "" || l.record.ID != id {
		return nil
	}
	return &extension.Extension{Record: l.record}
}

func resetRoutes(t *testing.T) {
	t.Helper()
	saved := routes
	routes = nil
	t.Cleanup(func() { routes = saved })
}

func validTestRoute() Route {
	return NewRoute("mail", "mail-names", func(any) (Store, bool) { return &registryTestStore{}, true })
}

func TestProvideValidatesDescriptorAndDuplicates(t *testing.T) {
	resetRoutes(t)
	factory := func(any) (Store, bool) { return &registryTestStore{}, true }
	for _, route := range []Route{
		NewRoute("", "segment", factory),
		NewRoute("mail", "", factory),
		NewRoute("mail", "bad/segment", factory),
		NewRoute("mail", "mail-names", nil),
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("Provide(%+v) did not panic", route)
				}
			}()
			Provide(route)
		}()
	}
	Provide(validTestRoute())
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("duplicate route did not panic")
			}
		}()
		Provide(validTestRoute())
	}()
	if len(routes) != 1 {
		t.Fatalf("routes = %d, want 1", len(routes))
	}
}

func TestMountWithoutRuntimeRefusesRestoreInsteadOfPanic(t *testing.T) {
	resetRoutes(t)
	store := &registryTestStore{}
	Provide(NewRoute("mail", "mail-names", func(any) (Store, bool) { return store, true }))
	mux := http.NewServeMux()
	Mount(mux, func(h http.HandlerFunc) http.HandlerFunc { return h }, nil,
		registryTestLookup{record: extension.Record{ID: "mail"}}, nil)

	body := `{"account_id":"current","generation":"2026-12-31T00:00:00Z","confirm_same_account":true}`
	r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/extensions/mail/storage/mail-names/restore", strings.NewReader(body))
	r.SetPathValue("id", "mail")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if store.restores != 0 {
		t.Fatalf("restore ran without a runtime barrier: %d", store.restores)
	}
}
