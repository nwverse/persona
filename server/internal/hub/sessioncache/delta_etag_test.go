package sessioncache

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/sessionlist"
)

func deltaRead(t *testing.T, opts sessionlist.Options, page sessionlist.Page, counts *sessionlist.Counts, inm string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/sessions?since=x", nil)
	if inm != "" {
		r.Header.Set("If-None-Match", inm)
	}
	w := httptest.NewRecorder()
	WritePage(w, r, opts, page, counts, false, func() []SpaceRef { t.Fatal("no space order asked"); return nil })
	return w
}

func emptyDelta(revision string) (sessionlist.Page, *sessionlist.Counts) {
	page := sessionlist.Page{Sessions: []any{}, Remove: []string{}, Added: []string{}, Revision: revision, Total: 3}
	counts := &sessionlist.Counts{Total: 3, Machine: map[string]int{"m": 3}, Project: map[string]int{}, Group: map[string]int{},
		State: map[string]int{"working": 2, "needs_you": 1}, Todo: map[string]int{}, Revision: revision}
	return page, counts
}

// The same delta at a newer revision has the same validator: its 304 names the new revision, and a delta that
// changed anything the view shows (a count here) is a 200 with another tag (#53191).
func TestWritePageDeltaValidator(t *testing.T) {
	since := sessionlist.Options{Since: "r1"}
	page, counts := emptyDelta("r2")
	first := deltaRead(t, since, page, counts, "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag == "" || first.Header().Get(ListRevisionHeader) != "r2" || first.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("first delta: %d %v", first.Code, first.Header())
	}
	var got sessionlist.PageWithCounts
	if err := json.Unmarshal(first.Body.Bytes(), &got); err != nil || got.Revision != "r2" || got.Counts.Revision != "r2" || got.Counts.State["needs_you"] != 1 {
		t.Fatalf("first body: %s %v", first.Body, err)
	}

	page, counts = emptyDelta("r3")
	again := deltaRead(t, sessionlist.Options{Since: "r2"}, page, counts, tag)
	if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get(ListRevisionHeader) != "r3" || again.Header().Get("ETag") != tag {
		t.Fatalf("unchanged delta: %d %q %v", again.Code, again.Body, again.Header())
	}

	page, counts = emptyDelta("r4")
	counts.State = map[string]int{"working": 3}
	changed := deltaRead(t, sessionlist.Options{Since: "r3"}, page, counts, tag)
	if changed.Code != http.StatusOK || changed.Header().Get("ETag") == tag || changed.Body.Len() == 0 {
		t.Fatalf("a changed count must be read: %d %v", changed.Code, changed.Header())
	}

	page, counts = emptyDelta("r5")
	page.Sessions = []any{map[string]any{"machine_id": "m", "session_id": "s"}}
	if rows := deltaRead(t, sessionlist.Options{Since: "r4"}, page, counts, tag); rows.Code != http.StatusOK {
		t.Fatalf("a changed row must be read: %d", rows.Code)
	}
}

// First pages and later pages of a delta are written as before: no validator, no 304.
func TestWritePageWithoutValidator(t *testing.T) {
	page, counts := emptyDelta("r2")
	for name, opts := range map[string]sessionlist.Options{"first page": {}, "cursor": {Since: "r1", Cursor: "c"}} {
		w := deltaRead(t, opts, page, counts, `W/"anything"`)
		if w.Code != http.StatusOK || w.Header().Get("ETag") != "" || w.Header().Get(ListRevisionHeader) != "" {
			t.Fatalf("%s: %d %v", name, w.Code, w.Header())
		}
	}
	w := deltaRead(t, sessionlist.Options{}, page, nil, "")
	var plain map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &plain); err != nil || plain["counts"] != nil || string(plain["revision"]) != `"r2"` {
		t.Fatalf("a page without counts: %s %v", w.Body, err)
	}
}

// A delta whose counts are the ones the client names goes without them; counts that changed come with the page.
func TestWritePageCountsMatch(t *testing.T) {
	page, counts := emptyDelta("r2")
	page.Sessions = []any{map[string]any{"machine_id": "m", "session_id": "s"}}
	first := deltaRead(t, sessionlist.Options{}, page, counts, "")
	ctag := first.Header().Get(CountsTagHeader)
	if ctag == "" {
		t.Fatalf("a with_counts page names its counts: %v", first.Header())
	}
	read := func(counts *sessionlist.Counts, match string) (*httptest.ResponseRecorder, map[string]json.RawMessage) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/sessions?since=r2", nil)
		r.Header.Set(CountsMatchHeader, match)
		w := httptest.NewRecorder()
		WritePage(w, r, sessionlist.Options{Since: "r2"}, page, counts, false, nil)
		var body map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return w, body
	}
	_, same := emptyDelta("r3") // the same counts at a newer revision
	w, body := read(same, ctag)
	if w.Code != http.StatusOK || body["counts"] != nil || body["sessions"] == nil || w.Header().Get(CountsTagHeader) != ctag {
		t.Fatalf("held counts: %d %s", w.Code, w.Body)
	}
	_, other := emptyDelta("r3")
	other.State = map[string]int{"working": 3}
	if w, body = read(other, ctag); body["counts"] == nil || w.Header().Get(CountsTagHeader) == ctag {
		t.Fatalf("changed counts must come with the page: %s", w.Body)
	}
	if _, body = read(same, `W/"other"`); body["counts"] == nil {
		t.Fatalf("other held counts: counts come with the page")
	}
}
