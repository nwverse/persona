package uiexport_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/navprefshttp"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/uiexport"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type placeSource struct{ extmgr.Pages }

func (placeSource) Places(context.Context, i18n.Lang, string, bool) []extmgr.UIPlace {
	return []extmgr.UIPlace{
		{Extension: extmgr.PagesExtension, ID: "existing-card", Placement: "overview_card"},
		{Extension: extmgr.PagesExtension, ID: "new-card", Placement: "overview_card", DefaultHidden: true},
		{Extension: extmgr.PagesExtension, ID: "existing-page", Placement: "nav_page"},
		{Extension: extmgr.PagesExtension, ID: "new-page", Placement: "nav_page", DefaultHidden: true},
	}
}

// manager is a running extensions Manager whose list of UI places goes through the export over store.
func manager(t *testing.T, store navprefshttp.Store) (http.Handler, context.Context) {
	t.Helper()
	var mu sync.Mutex
	ext := extmgr.New(extmgr.Options{
		Dir: t.TempDir(), Pages: placeSource{}, ExportUI: uiexport.New(func() navprefshttp.Store { return store }, &mu, t.Logf),
		Config: &extmgr.Config{}, Logf: func(string, ...any) {},
	})
	runCtx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- ext.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("extensions Manager did not stop")
		}
	})
	return ext, runCtx
}

func TestLegacyFeedsFilterAtExport(t *testing.T) {
	ext, ctx := manager(t, &platformtest.MemStore{})
	for _, path := range []string{"/api/v1/extensions/-/ui", "/api/v1/plugins/-/ui"} {
		r, w := httptest.NewRequest(http.MethodGet, path+"?pages_overview=1", nil).WithContext(ctx), httptest.NewRecorder()
		r.Header.Set(assistantwire.RoleHeader, "full") // as the hub relays a full device: no role is no authority (#32077)
		ext.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("legacy feed %s: %d %s", path, w.Code, w.Body)
		}
		var feed struct {
			UI []struct {
				Extension string `json:"extension"`
				Plugin    string `json:"plugin"`
				ID        string `json:"id"`
			} `json:"ui"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &feed); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, place := range feed.UI {
			if place.Extension == extmgr.PagesExtension || place.Plugin == extmgr.PagesExtension {
				ids = append(ids, place.ID)
			}
		}
		if !slices.Equal(ids, []string{"existing-card", "existing-page"}) {
			t.Fatalf("%s published %v", path, ids)
		}
	}
}

// The arrangement saved through navigation comes back resolved with the list of cards, only to a client that asks.
func TestOverviewLayoutComesWithTheCards(t *testing.T) {
	store := &platformtest.MemStore{}
	ext, ctx := manager(t, store)
	mux := http.NewServeMux()
	var mu sync.Mutex
	var sent []navprefs.Record
	navprefshttp.Routes(func(pattern string, h http.HandlerFunc) { mux.HandleFunc(pattern, h) }, func() navprefshttp.Store { return store }, &mu,
		func(_ context.Context, changed navprefs.Record) { sent = append(sent, changed) }, func(context.Context) bool { return false })
	put := func(body string) {
		t.Helper()
		r, w := httptest.NewRequest(http.MethodPut, "/api/v1/navigation", strings.NewReader(body)), httptest.NewRecorder()
		r.Header.Set(assistantwire.RoleHeader, "full")
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT: %d %s", w.Code, w.Body)
		}
	}
	layout := func() extwire.OverviewLayout {
		t.Helper()
		var got extwire.OverviewLayout
		if err := json.Unmarshal(list(t, ctx, ext, "pages_overview=1&overview=1")["overview"], &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	if _, there := list(t, ctx, ext, "pages_overview=1")["overview"]; there {
		t.Fatal("a client that did not ask got the layout")
	}
	if got := layout(); got.Phone || len(got.Items) != 5 {
		t.Fatalf("never arranged: %+v", got)
	}
	put(`{"overview":[{"extension":"-pages","id":"g_0123456789abcdef"},{"section":"tokens","hidden":true},{"section":"computers"},{"section":"knowledge"},{"section":"persona"}]}`)
	sent = nil
	put(`{"overview_phone":true}`)
	if len(sent) != 1 || sent[0].OverviewPhone == nil || !*sent[0].OverviewPhone || sent[0].Overview != nil {
		t.Fatalf("broadcast: %+v", sent)
	}
	got := layout()
	want := []extwire.OverviewItem{{Section: "tokens", Hidden: true}, {Section: "computers"}, {Section: "knowledge"}, {Section: "persona"},
		{Extension: "-pages", ID: "existing-card", Hidden: true}}
	if !got.Phone || !reflect.DeepEqual(got.Items, want) {
		t.Fatalf("arranged: %+v", got)
	}
}

type brokenStore struct{ navprefshttp.Store }

func (brokenStore) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("unreachable")
}

// Without the record the list still comes, and the client arranges on its own.
func TestNoLayoutWithoutTheRecord(t *testing.T) {
	for name, store := range map[string]navprefshttp.Store{"no database": nil, "unreadable": brokenStore{}} {
		t.Run(name, func(t *testing.T) {
			ext, ctx := manager(t, store)
			out := list(t, ctx, ext, "pages_overview=1&overview=1")
			if _, there := out["overview"]; there || len(out["ui"]) < len(`[{}]`) {
				t.Fatalf("answer: %s", out)
			}
		})
	}
}

func list(t *testing.T, ctx context.Context, ext http.Handler, query string) map[string]json.RawMessage {
	t.Helper()
	r, w := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/-/ui?"+query, nil).WithContext(ctx), httptest.NewRecorder()
	r.Header.Set(assistantwire.RoleHeader, "full")
	ext.ServeHTTP(w, r)
	var out map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil {
		t.Fatalf("list: %d %s (%v)", w.Code, w.Body, err)
	}
	return out
}
