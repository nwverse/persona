package captures

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/db"
)

// historyStore pages as the database does: newest first, strictly before the filter's position, at most Limit.
type historyStore struct {
	readerOnlyStore
	failAfter int // reads that succeed before the store fails; negative: it never does
	reads     int
}

func (st *historyStore) Captures(_ context.Context, f captureswire.Filter) ([]captureswire.Capture, error) {
	if st.failAfter >= 0 && st.reads >= st.failAfter {
		return nil, errors.New("store is gone")
	}
	st.reads++
	rows := slices.Clone(st.caps)
	slices.SortFunc(rows, func(a, b captureswire.Capture) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(string(b.ID), string(a.ID))
	})
	var out []captureswire.Capture
	for _, row := range rows {
		if len(f.Statuses) > 0 && !slices.Contains(f.Statuses, row.Status) {
			continue
		}
		if at := f.Before.CreatedAt; !at.IsZero() && (row.CreatedAt.After(at) || row.CreatedAt.Equal(at) && row.ID >= f.Before.ID) {
			continue
		}
		if out = append(out, row); len(out) == f.Limit {
			break
		}
	}
	return out, nil
}

type historyHost struct {
	muxHost
	store  *historyStore
	refuse bool
}

func (h historyHost) Store() platform.Store { return h.store }

func (h historyHost) Logf(string, ...any) {}

func (h historyHost) UserOnly(w http.ResponseWriter, _ *http.Request) bool {
	if h.refuse {
		http.Error(w, "full access only", http.StatusForbidden)
	}
	return !h.refuse
}

const historyRows = 450

// historyMux serves historyRows captures, three to each instant, so page edges fall between captures of one instant.
func historyMux(refuse bool, failAfter int) *http.ServeMux {
	st := &historyStore{failAfter: failAfter}
	st.tags = map[string][]db.InfoCategory{}
	base := time.Date(2026, 12, 1, 8, 0, 0, 123456000, time.UTC)
	for i := range historyRows {
		status := assistantwire.CaptureFiled
		if i%3 == 0 {
			status = assistantwire.CaptureNew
		}
		id := fmt.Sprintf("cap_%04d", i)
		st.caps = append(st.caps, captureswire.Capture{ID: captureswire.CaptureID(id), Kind: assistantwire.CaptureKindText,
			Text: "note " + id, Status: status, CreatedAt: base.Add(time.Duration(i/3) * time.Microsecond)})
		st.tags[id] = []db.InfoCategory{{Category: "finance"}}
	}
	mux := http.NewServeMux()
	New(historyHost{muxHost: muxHost{mux: mux}, store: st, refuse: refuse}).Routes()
	return mux
}

func getHistory(mux *http.ServeMux, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures"+target, nil))
	return rec
}

func readPages(t *testing.T, mux *http.ServeMux, query url.Values) (ids []string, pages int) {
	t.Helper()
	for {
		rec := getHistory(mux, "?"+query.Encode())
		var page assistantwire.Captures
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
			t.Fatalf("page %d: %d %s", pages, rec.Code, rec.Body.String())
		}
		pages++
		for _, row := range page.Captures {
			if !row.Tagged || !slices.Equal(row.Categories, []string{"finance"}) {
				t.Fatalf("page %d lost the categories of %+v", pages, row)
			}
			ids = append(ids, string(row.ID))
		}
		if page.Next == "" {
			return ids, pages
		}
		if pages > historyRows {
			t.Fatal("paging never ends")
		}
		query.Set("before", page.Next)
	}
}

func newestFirst(keep func(i int) bool) []string {
	var ids []string
	for i := historyRows - 1; i >= 0; i-- {
		if keep(i) {
			ids = append(ids, fmt.Sprintf("cap_%04d", i))
		}
	}
	return ids
}

func TestAnOlderClientsListIsUnchanged(t *testing.T) {
	mux := historyMux(false, -1)
	for _, target := range []string{"", "?status=filed"} {
		rec := getHistory(mux, target)
		var top map[string]json.RawMessage
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &top) != nil {
			t.Fatalf("%q: %d %s", target, rec.Code, rec.Body.String())
		}
		if keys := slices.Sorted(maps.Keys(top)); !slices.Equal(keys, []string{"captures"}) {
			t.Fatalf("%q: keys %v, want only captures", target, keys)
		}
		if rows := rawCaptures(t, rec.Body.Bytes()); len(rows) != captureListMax {
			t.Fatalf("%q: %d rows, want the newest %d", target, len(rows), captureListMax)
		}
	}
}

func TestEveryCaptureIsReachedByPaging(t *testing.T) {
	mux := historyMux(false, -1)
	for _, limit := range []string{"1", "7", "150", "200"} {
		ids, _ := readPages(t, mux, url.Values{"limit": {limit}})
		if want := newestFirst(func(int) bool { return true }); !slices.Equal(ids, want) {
			t.Fatalf("limit %s read %d captures, want all %d once, newest first", limit, len(ids), len(want))
		}
	}
	ids, pages := readPages(t, mux, url.Values{"limit": {"50"}, "status": {"new"}})
	if want := newestFirst(func(i int) bool { return i%3 == 0 }); !slices.Equal(ids, want) || pages != 3 {
		t.Fatalf("status=new read %d captures in %d pages, want %d in 3", len(ids), pages, len(want))
	}
}

func TestABadPageRequestIsRefused(t *testing.T) {
	mux := historyMux(false, -1)
	for _, target := range []string{"?limit=0", "?limit=201", "?limit=x", "?limit=", "?before=", "?before=x", "?before=12", "?before=12.", "?before=x.cap_1",
		"?limit=5&status=lost", "/export?status=lost"} {
		if rec := getHistory(mux, target); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", target, rec.Code, rec.Body.String())
		}
	}
}

func TestExportWritesTheWholeHistory(t *testing.T) {
	mux := historyMux(false, -1)
	rec := getHistory(mux, "/export")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/x-ndjson") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("export = %d %v", rec.Code, rec.Header())
	}
	var ids []string
	for line := range strings.Lines(rec.Body.String()) {
		var row assistantwire.Capture
		if err := json.Unmarshal([]byte(line), &row); err != nil || row.Text != "note "+string(row.ID) || !row.Tagged {
			t.Fatalf("line %q: %+v %v", line, row, err)
		}
		ids = append(ids, string(row.ID))
	}
	if want := newestFirst(func(int) bool { return true }); !slices.Equal(ids, want) {
		t.Fatalf("exported %d captures, want all %d once", len(ids), len(want))
	}
	if filed := getHistory(mux, "/export?status=filed"); strings.Count(filed.Body.String(), "\n") != historyRows*2/3 {
		t.Fatalf("status=filed exported %d lines", strings.Count(filed.Body.String(), "\n"))
	}
}

func TestAnExportThatFailsNeverLooksComplete(t *testing.T) {
	if rec := getHistory(historyMux(false, 0), "/export"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("a store that is down from the start = %d", rec.Code)
	}
	defer func() {
		if got := recover(); got != http.ErrAbortHandler {
			t.Fatalf("a store that goes down midway ended with %v, want an aborted response", got)
		}
	}()
	getHistory(historyMux(false, 1), "/export")
	t.Fatal("a partial export ended normally")
}

func TestHistoryIsForFullAccessClients(t *testing.T) {
	mux := historyMux(true, -1)
	for _, target := range []string{"", "?limit=5", "/export"} {
		if rec := getHistory(mux, target); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "cap_") {
			t.Fatalf("%q = %d %s", target, rec.Code, rec.Body.String())
		}
	}
}
