package larksync

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// searchPlatform is a documents-tier platform whose own Drive and wiki are empty: everything the owner can read
// is shared with them and found by document search. The first pass's DOCX slice has two pages (doxS and doxL, then
// a wiki node wikX wrapping doxW); the FOLDER slice finds folder fldS holding doxF. Every later pass (no doc_types)
// gives doxS and then a document edited a month ago, so it stops after one page. Each request's body is kept.
type searchPlatform struct {
	*fakeOpen
	mu     sync.Mutex
	bodies []map[string]any
	// onPage, when set, runs before a page is answered (the budget tests move the clock there).
	onPage func(slice, page string)
	// fail, when set, answers instead of the platform.
	fail func(w http.ResponseWriter, slice, page string) bool
}

var searchEdited = testNow.Add(-10 * time.Minute)

func searchUnitOf(entity, token, docTypes, url string, edited time.Time) map[string]any {
	return map[string]any{"entity_type": entity, "title_highlighted": "<h>" + token + "</h>", "result_meta": map[string]any{
		"token": token, "doc_types": docTypes, "url": url, "update_time": secs(edited),
	}}
}

func docxDoc(f *fakeOpen, tok string, rev int, text string) {
	f.data("/open-apis/docx/v1/documents/"+tok, map[string]any{"document": map[string]any{"revision_id": rev, "title": "T " + tok}})
	f.data("/open-apis/docx/v1/documents/"+tok+"/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": tok, "block_type": 1, "children": []string{"x"}},
		map[string]any{"block_id": "x", "parent_id": tok, "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": text}}}}},
	}})
}

func newSearchPlatform(t *testing.T, clk *fakeClock) *searchPlatform {
	p := &searchPlatform{fakeOpen: newFakeOpen(t, clk)}
	emptyDocs(p.fakeOpen)
	p.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("folder_token") {
		case "":
			writeData(w, map[string]any{"files": []any{}})
		case "fldNo":
			writeCode(w, http.StatusBadRequest, 1061004, "forbidden folder")
		case "fldS":
			writeData(w, map[string]any{"files": []any{
				map[string]any{"token": "doxF", "name": "In a shared folder", "type": "docx", "url": "https://tenant.feishu.cn/docx/doxF", "modified_time": secs(testNow.Add(-400 * 24 * time.Hour))},
			}})
		default:
			t.Errorf("folder %q", r.URL.Query().Get("folder_token"))
		}
	})
	p.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("search body: %v", err)
		}
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		p.mu.Unlock()
		slice := ""
		if df, ok := body["doc_filter"].(map[string]any); ok {
			if dt, ok := df["doc_types"].([]any); ok && len(dt) == 1 {
				slice = "doc:" + fmt.Sprint(dt[0])
			}
		} else if _, ok := body["wiki_filter"]; ok {
			slice = "wiki"
		}
		page, _ := body["page_token"].(string)
		if p.onPage != nil {
			p.onPage(slice, page)
		}
		if p.fail != nil && p.fail(w, slice, page) {
			return
		}
		switch {
		case slice == "doc:DOCX" && page == "":
			writeData(w, map[string]any{"has_more": true, "page_token": "p2", "res_units": []any{
				searchUnitOf("DOC", "doxS", "DOCX", "https://tenant.feishu.cn/docx/doxS", searchEdited),
				searchUnitOf("DOC", "doxL", "DOCX", "https://tenant.feishu.cn/docx/doxL", testNow.Add(-200*24*time.Hour)),
			}})
		case slice == "doc:DOCX" && page == "p2":
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("WIKI", "wikX", "", "https://tenant.feishu.cn/wiki/wikX", testNow.Add(-300*24*time.Hour)),
			}})
		case slice == "doc:FOLDER":
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("DOC", "fldS", "FOLDER", "", testNow.Add(-24*time.Hour)),
				searchUnitOf("DOC", "fldNo", "FOLDER", "", testNow.Add(-24*time.Hour)), // visible, not listable
			}})
		case slice == "" && page == "":
			writeData(w, map[string]any{"has_more": true, "page_token": "inc2", "res_units": []any{
				searchUnitOf("DOC", "doxS", "DOCX", "https://tenant.feishu.cn/docx/doxS", searchEdited),
				searchUnitOf("DOC", "doxL", "DOCX", "https://tenant.feishu.cn/docx/doxL", testNow.Add(-30*24*time.Hour)),
			}})
		case slice == "" && page == "inc2":
			t.Error("the later pass went past what the last pass saw")
			writeData(w, map[string]any{"res_units": []any{}})
		default:
			writeData(w, map[string]any{"res_units": []any{}})
		}
	})
	p.data("/open-apis/wiki/v2/spaces/get_node", map[string]any{"node": map[string]any{"node_token": "wikX", "obj_token": "doxW", "obj_type": "docx", "title": "Shared wiki page", "obj_edit_time": secs(testNow.Add(-300 * 24 * time.Hour))}})
	docxDoc(p.fakeOpen, "doxS", 2, "shared body")
	docxDoc(p.fakeOpen, "doxL", 3, "linked body")
	docxDoc(p.fakeOpen, "doxW", 5, "wiki body")
	docxDoc(p.fakeOpen, "doxF", 1, "folder body")
	return p
}

func (p *searchPlatform) seen() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.bodies)
}

func searchCursor(t *testing.T, raw string) docSearchProgress {
	t.Helper()
	var prog docSearchProgress
	if err := json.Unmarshal([]byte(raw), &prog); err != nil {
		t.Fatalf("docs_search cursor %q: %v", raw, err)
	}
	return prog
}

// Documents shared with the owner (outside their own Drive, which is empty here) are found by document search and
// read however old: a docx, a wiki node (resolved to its obj_token) and a shared folder's documents. A document a
// message link already put in the knowledge base at the same revision is not read again or handed over: it only gains
// the doc_search source (obj_token + revision, sources[]). The second pass reads only the newest edits.
func TestDocSearchFindsSharedDocumentsAndDedupsLinkedOnes(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()
	linkRef := larksyncwire.SourceRef{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryMessage, SeenAt: testNow.Add(-time.Hour)}
	idx.recs[larksyncwire.KeyDoc+"doxL"] = larksyncwire.IndexRecord{Key: larksyncwire.KeyDoc + "doxL", Kind: recDoc, Revision: 3, BodyHash: hashOf("linked body"), Sources: []larksyncwire.SourceRef{linkRef}}

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || res.Partial {
		t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
	}
	for tok, body := range map[string]string{"doxS": "shared body", "doxW": "wiki body", "doxF": "folder body"} {
		d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+tok)
		if !ok || d.Body != body {
			t.Errorf("%s = %+v (docs %d)", tok, d, len(res.Docs))
			continue
		}
		if got := entries(d.Sources); !slices.Equal(got, []string{b.Key + "/doc_search"}) {
			t.Errorf("%s sources = %v", tok, got)
		}
	}
	if w, _ := docByKey(res.Docs, larksyncwire.KeyDoc+"doxW"); !slices.Equal(w.Aliases, []string{"wikX"}) || w.URL != "https://tenant.feishu.cn/wiki/wikX" {
		t.Errorf("wiki hit = %+v, want known by its node token", w)
	}
	if _, again := docByKey(res.Docs, larksyncwire.KeyDoc+"doxL"); again {
		t.Error("a document the knowledge base holds at this revision was handed over again")
	}
	if n := p.count("/open-apis/docx/v1/documents/doxL/blocks"); n != 0 {
		t.Errorf("doxL's body read %d times, want 0", n)
	}
	rec, _ := idx.get(larksyncwire.KeyDoc + "doxL")
	if got := entries(rec.Sources); rec.Revision != 3 || !slices.Equal(got, []string{b.Key + "/doc_search", b.Key + "/message_link"}) {
		t.Errorf("doxL record = rev %d sources %v", rec.Revision, got)
	}
	prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch])
	if !prog.Done || prog.Newest != searchEdited.Unix() {
		t.Errorf("cursor = %+v", prog)
	}
	var slicesAsked []string
	for _, body := range p.seen() {
		if body["query"] != "" || body["page_size"] != float64(docSearchPageSize) {
			t.Errorf("body = %v", body)
		}
		if df, ok := body["doc_filter"].(map[string]any); ok {
			if df["sort_type"] != "EDIT_TIME" {
				t.Errorf("doc filter = %v", df)
			}
			slicesAsked = append(slicesAsked, fmt.Sprint(df["doc_types"]))
		} else {
			slicesAsked = append(slicesAsked, "wiki")
		}
	}
	if want := []string{"[DOCX]", "[DOCX]", "[DOC]", "[SHEET]", "[BITABLE]", "[MINDNOTE]", "[SLIDES]", "[FILE]", "[FOLDER]", "wiki"}; !slices.Equal(slicesAsked, want) {
		t.Errorf("first pass asked %v, want %v", slicesAsked, want)
	}

	// The later pass: every kind at once, newest edits first, stopping at what the first pass saw.
	n := len(p.seen())
	blocks := p.count("/open-apis/docx/v1/documents/doxS/blocks")
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if len(res.Docs) != 0 {
		t.Errorf("second run handed over %d documents, want none (nothing changed)", len(res.Docs))
	}
	if p.count("/open-apis/docx/v1/documents/doxS/blocks") != blocks {
		t.Error("an unchanged shared document was read again")
	}
	later := p.seen()[n:]
	if len(later) != 1 {
		t.Fatalf("second pass made %d searches, want 1", len(later))
	}
	if df, _ := later[0]["doc_filter"].(map[string]any); df == nil || df["doc_types"] != nil || later[0]["wiki_filter"] == nil {
		t.Errorf("second pass body = %v", later[0])
	}
}

// A search the platform refuses (a missing scope) fails only its own resource: nothing it found counts and its cursor
// stays, so the next run searches from the same place. A rate limit is waited out and the pass goes on.
func TestDocSearchFailureKeepsTheCursorAndRateLimitIsWaitedOut(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	p.fail = func(w http.ResponseWriter, slice, page string) bool {
		if slice == "doc:DOCX" && page == "p2" {
			writeCode(w, http.StatusBadRequest, 99991679, "no search:docs:read")
			return true
		}
		return false
	}
	prev := map[string]string{larksyncwire.ResDocSearch: `{"slice":0}`}
	res, err := s.Run(t.Context(), b, staticToken("tok"), prev, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || res.Errors[0].Resource != larksyncwire.ResDocSearch || res.Errors[0].Kind != larksyncwire.ErrKindScope {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, moved := res.Cursors[larksyncwire.ResDocSearch]; moved {
		t.Errorf("a failed search moved its cursor: %v", res.Cursors)
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxS"); ok {
		t.Error("what a failed search found was handed over")
	}

	limited := 0
	p.fail = func(w http.ResponseWriter, slice, page string) bool {
		if slice == "doc:DOCX" && page == "" && limited == 0 {
			limited++
			w.Header().Set("Retry-After", "3")
			writeCode(w, http.StatusTooManyRequests, 99991400, "too many requests")
			return true
		}
		return false
	}
	res, err = s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("rate limited run: %v %+v", err, res.Errors)
	}
	if !slices.Contains(s.slept(), 3*time.Second) {
		t.Errorf("slept %v, want the 3 s Retry-After", s.slept())
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxS"); !ok || !searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]).Done {
		t.Errorf("after the wait: docs %d, cursor %q", len(res.Docs), res.Cursors[larksyncwire.ResDocSearch])
	}
}

// The first pass goes on across runs: a run whose budget ends keeps what it read and saves the page it stopped at;
// the next run asks for that page and does not read again what is held.
func TestDocSearchResumesWhereTheBudgetStopped(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	b.Budget = time.Minute
	p.onPage = func(slice, page string) {
		if slice == "doc:DOCX" && page == "p2" {
			clk.advance(2 * time.Minute)
		}
	}
	idx := newMemIndex()
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial {
		t.Error("a run that ran out of budget is not partial")
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxS"); !ok {
		t.Fatal("what the first page read was dropped")
	}
	prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch])
	if prog.Done || prog.Slice != 0 || prog.Page != "p2" {
		t.Fatalf("cursor = %+v, want the DOCX slice's page p2", prog)
	}
	p.onPage = nil
	n := len(p.seen())
	b.Budget = 0
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if first := p.seen()[n]; first["page_token"] != "p2" {
		t.Errorf("second run began with %v, want page p2", first)
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxW"); !ok {
		t.Error("the rest of the pass was not read")
	}
	if c := p.count("/open-apis/docx/v1/documents/doxS/blocks"); c != 1 {
		t.Errorf("doxS read %d times, want once", c)
	}
	if !searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]).Done {
		t.Error("the pass did not finish")
	}
}

// When the budget runs out partway through an incremental doc_search page, what was already read is kept, the run is
// marked partial, and the docs_search cursor stays put so the next run picks up the skipped hits on that page.
func TestDocSearchIncrementalMidPageBudgetKeepsCursorAndMarksPartial(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	prevNewest := testNow.Add(-10 * time.Hour)
	new1Edited := testNow.Add(-5 * time.Minute)
	new2Edited := testNow.Add(-5 * time.Hour)
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		writeData(w, map[string]any{"res_units": []any{
			searchUnitOf("DOC", "doxNew1", "DOCX", "https://tenant.feishu.cn/docx/doxNew1", new1Edited),
			searchUnitOf("DOC", "doxNew2", "DOCX", "https://tenant.feishu.cn/docx/doxNew2", new2Edited),
			searchUnitOf("DOC", "doxOld", "DOCX", "https://tenant.feishu.cn/docx/doxOld", testNow.Add(-30*24*time.Hour)),
		}})
	})
	docxDoc(f, "doxNew1", 1, "first body")
	docxDoc(f, "doxNew2", 1, "second body")
	docxDoc(f, "doxOld", 1, "old body")
	f.handle("/open-apis/docx/v1/documents/doxNew1/blocks", func(w http.ResponseWriter, _ *http.Request) {
		clk.advance(2 * time.Minute) // exhaust budget after reading the first hit on the page
		writeData(w, map[string]any{"items": []any{
			map[string]any{"block_id": "doxNew1", "block_type": 1, "children": []string{"x"}},
			map[string]any{"block_id": "x", "parent_id": "doxNew1", "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": "first body"}}}}},
		}})
	})

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	b.Budget = time.Minute
	idx := newMemIndex()
	cursors := map[string]string{
		larksyncwire.ResDrive:              secs(testNow),
		larksyncwire.ResDrive + fullSuffix: "1",
		larksyncwire.ResDocSearch:          fmt.Sprintf(`{"done":true,"newest":%d}`, prevNewest.Unix()),
		larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"done":true,"since":%d}`, testNow.Unix()),
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("first run: %v %+v", err, res.Errors)
	}
	if !res.Partial {
		t.Fatal("incremental run that ran out of budget mid-page was not marked partial")
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxNew1"); !ok {
		t.Fatal("doxNew1 read before budget ran out was dropped")
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxNew2"); ok {
		t.Fatal("doxNew2 should not have been read after budget expired")
	}
	if raw, moved := res.Cursors[larksyncwire.ResDocSearch]; moved {
		t.Fatalf("docs_search cursor advanced past unread hits on mid-page budget exhaustion: %s", raw)
	}

	// Next run with fresh budget re-reads the page without re-fetching doxNew1, delivers doxNew2, and advances cursor.
	b.Budget = 0
	res, err = s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 || res.Partial {
		t.Fatalf("second run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxNew2"); !ok || d.Body != "second body" {
		t.Fatalf("doxNew2 = %+v (ok=%v), want delivered on next run", d, ok)
	}
	if c := f.count("/open-apis/docx/v1/documents/doxNew1/blocks"); c != 1 {
		t.Errorf("doxNew1 blocks read %d times, want 1", c)
	}
	if prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]); !prog.Done || prog.Newest != new1Edited.Unix() {
		t.Errorf("cursor = %+v, want done with newest=%d", prog, new1Edited.Unix())
	}
}

// An incremental doc_search page whose units omit update_time/edit_time (oldestOf == 0) must not terminate pagination
// before reading subsequent pages that still contain recent edits.
func TestDocSearchIncrementalContinuesPastTimestampLessPage(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	prevNewest := testNow.Add(-10 * time.Hour)
	page2Edited := testNow.Add(-5 * time.Minute)
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		page, _ := body["page_token"].(string)
		switch page {
		case "":
			writeData(w, map[string]any{
				"has_more":   true,
				"page_token": "inc2",
				"res_units": []any{
					map[string]any{
						"entity_type":       "DOC",
						"title_highlighted": "No Timestamp",
						"result_meta": map[string]any{
							"token":     "doxNoTime",
							"doc_types": "DOCX",
							"url":       "https://tenant.feishu.cn/docx/doxNoTime",
						},
					},
				},
			})
		case "inc2":
			writeData(w, map[string]any{
				"res_units": []any{
					searchUnitOf("DOC", "doxPage2", "DOCX", "https://tenant.feishu.cn/docx/doxPage2", page2Edited),
				},
			})
		default:
			t.Errorf("unexpected page_token %q", page)
			writeData(w, map[string]any{"res_units": []any{}})
		}
	})
	docxDoc(f, "doxNoTime", 1, "no time body")
	docxDoc(f, "doxPage2", 1, "page two body")

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	cursors := map[string]string{
		larksyncwire.ResDrive:              secs(testNow),
		larksyncwire.ResDrive + fullSuffix: "1",
		larksyncwire.ResDocSearch:          fmt.Sprintf(`{"done":true,"newest":%d}`, prevNewest.Unix()),
		larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"done":true,"since":%d}`, testNow.Unix()),
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
	if err != nil || len(res.Errors) != 0 || res.Partial {
		t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxPage2"); !ok || d.Body != "page two body" {
		t.Fatalf("doxPage2 = %+v (ok=%v), want delivered from page 2", d, ok)
	}
	if prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]); !prog.Done || prog.Newest != page2Edited.Unix() {
		t.Errorf("cursor = %+v, want done with newest=%d", prog, page2Edited.Unix())
	}
}

// A binding whose first run read only the last 30 days (an older hub) has a Drive cursor but no complete walk: its
// next run walks the whole Drive and the wiki again, reading what is older and not held yet, and only then moves the
// cursors. After that a walk reads only recent edits.
func TestDriveAndWikiCatchUpBeforeTheirFirstCompleteWalk(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()
	// What the older hub's 30-day first run left: cursors at the newest edit, doxA and doxM held.
	cursors := map[string]string{"drive": secs(testNow.Add(-10 * time.Minute)), "wiki:sp1": secs(testNow.Add(-10 * time.Minute))}
	for tok, rev := range map[string]int64{"doxA": 1, "doxM": 4} {
		idx.recs[larksyncwire.KeyDoc+tok] = larksyncwire.IndexRecord{Key: larksyncwire.KeyDoc + tok, Kind: recDoc, Revision: rev, BodyHash: "held"}
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("catch-up run: %v %+v", err, res.Errors)
	}
	if od, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"old"); !ok || od.Body != "old body" {
		t.Fatalf("catch-up: old = %+v, want read", od)
	}
	for _, held := range []string{"doxA", "doxM"} {
		if _, again := docByKey(res.Docs, larksyncwire.KeyDoc+held); again {
			t.Errorf("%s, held at its revision, was handed over again", held)
		}
	}
	if res.Cursors["drive:full"] != "1" || res.Cursors["wiki:sp1:full"] != "1" {
		t.Fatalf("cursors after the catch-up = %v", res.Cursors)
	}
	for k, v := range res.Cursors {
		cursors[k] = v
	}

	oldMeta := p.count("/open-apis/docx/v1/documents/old")
	res, err = s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("later run: %v %+v", err, res.Errors)
	}
	if p.count("/open-apis/docx/v1/documents/old") != oldMeta {
		t.Error("a walk after the complete one went back past its cursor")
	}
	if _, moved := res.Cursors["drive:full"]; moved {
		t.Errorf("the complete-walk mark was written again: %v", res.Cursors)
	}
}

// A Drive walk that fails part way moves neither its cursor nor the complete-walk mark: the next run walks it all
// again.
func TestDriveWalkFailureKeepsTheCatchUpPending(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	p.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("folder_token") == "fldF" {
			writeCode(w, http.StatusBadRequest, 1061004, "forbidden folder")
			return
		}
		writeData(w, map[string]any{"files": []any{
			map[string]any{"token": "fldF", "name": "Folder", "type": "folder", "modified_time": secs(testNow)},
		}})
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Errors, func(e larksyncwire.ResourceError) bool { return e.Resource == larksyncwire.ResDrive }) {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, ok := res.Cursors["drive"]; ok {
		t.Errorf("a failed walk moved its cursor: %v", res.Cursors)
	}
	if _, ok := res.Cursors["drive:full"]; ok {
		t.Errorf("a failed walk marked itself complete: %v", res.Cursors)
	}
}

// minutesPlatform lists, as the owner's own minutes, obcnM1 (readable) and obcnM2 (no permission on it); as minutes
// they took part in, obcnM1 again and obcnM3, whose transcript cannot be exported. Each search body is kept.
type minutesPlatform struct {
	*fakeOpen
	mu     sync.Mutex
	bodies []map[string]any
	pages  []string
}

func newMinutesPlatform(t *testing.T, clk *fakeClock) *minutesPlatform {
	p := &minutesPlatform{fakeOpen: newFakeOpen(t, clk)}
	emptyDocs(p.fakeOpen)
	item := func(tok string) map[string]any {
		return map[string]any{"token": tok, "display_info": "<h>" + tok + "</h>", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/" + tok}}
	}
	p.handle(minuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("minutes body: %v", err)
		}
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		p.pages = append(p.pages, r.URL.Query().Get("page_token"))
		p.mu.Unlock()
		if body["sorter"] != "create_time_desc" {
			t.Errorf("sorter = %v", body["sorter"])
		}
		filter, _ := body["filter"].(map[string]any)
		switch {
		case filter["owner_ids"] != nil && r.URL.Query().Get("page_token") == "":
			writeData(w, map[string]any{"has_more": true, "page_token": "o2", "items": []any{item("obcnM1")}})
		case filter["owner_ids"] != nil:
			writeData(w, map[string]any{"items": []any{item("obcnM2")}})
		case filter["participant_ids"] != nil:
			writeData(w, map[string]any{"items": []any{item("obcnM1"), item("obcnM3")}})
		default:
			t.Errorf("filter = %v", filter)
			writeData(w, map[string]any{"items": []any{}})
		}
	})
	created := testNow.Add(-500 * 24 * time.Hour)
	for _, tok := range []string{"obcnM1", "obcnM3"} {
		p.data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": msgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
	}
	p.handle("/open-apis/minutes/v1/minutes/obcnM1/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker 1: hello\n"))
	})
	p.handle("/open-apis/minutes/v1/minutes/obcnM3/transcript", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 2091005, "export not allowed")
	})
	p.handle("/open-apis/minutes/v1/minutes/obcnM2", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 2091005, "permission denied")
	})
	return p
}

// The owner's minutes are listed (the ones they own and the ones they took part in), not only followed from links,
// and read with their transcript however old. A minute that cannot be read is never skipped silently: it is kept as
// its link and the reason at revision 0 (and tried again later); one whose transcript cannot be exported keeps its
// title and the reason. The next pass lists only what was made since the last one began, less a day.
func TestMinuteSearchListsTheOwnersMinutesAndRecordsWhyOneIsUnreadable(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newMinutesPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	m1, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM1")
	if !ok || m1.Body != "Speaker 1: hello" || m1.Kind != "meetings" || m1.Revision <= 0 {
		t.Fatalf("obcnM1 = %+v", m1)
	}
	if got := entries(m1.Sources); !slices.Equal(got, []string{b.Key + "/minute_search"}) {
		t.Errorf("obcnM1 sources = %v", got)
	}
	if n := p.count("/open-apis/minutes/v1/minutes/obcnM1"); n != 1 {
		t.Errorf("obcnM1 read %d times, want once though listed twice", n)
	}
	m2, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM2")
	if !ok || m2.Revision != 0 || !strings.HasPrefix(m2.Note, "unreadable: get minute") || m2.Title != "https://tenant.feishu.cn/minutes/obcnM2" {
		t.Errorf("unreadable minute = %+v, want its link and the reason at revision 0", m2)
	}
	m3, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM3")
	if !ok || m3.Revision != 0 || m3.Title != "Meeting obcnM3" || !strings.HasPrefix(m3.Note, "unreadable: minute transcript") {
		t.Errorf("minute without its transcript = %+v", m3)
	}
	var prog minuteSearchProgress
	if err := json.Unmarshal([]byte(res.Cursors[larksyncwire.ResMinuteSearch]), &prog); err != nil || !prog.Done || prog.Since != testNow.Unix() {
		t.Fatalf("cursor %q: %v", res.Cursors[larksyncwire.ResMinuteSearch], err)
	}
	for _, body := range p.bodies {
		filter := body["filter"].(map[string]any)
		ids := fmt.Sprint(filter["owner_ids"]) + fmt.Sprint(filter["participant_ids"])
		if !strings.Contains(ids, testOwner) || filter["create_time"] != nil {
			t.Errorf("first pass filter = %v", filter)
		}
	}

	n := len(p.bodies)
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	for _, body := range p.bodies[n:] {
		ct, _ := body["filter"].(map[string]any)["create_time"].(map[string]any)
		if want := testNow.Add(-minuteSearchOverlap).UTC().Format(time.RFC3339); ct == nil || ct["start_time"] != want {
			t.Errorf("later pass create_time = %v, want from %s", ct, want)
		}
	}
	if n := p.count("/open-apis/minutes/v1/minutes/obcnM1"); n != 1 {
		t.Errorf("a held minute was read again (%d)", n)
	}
	if n := p.count("/open-apis/minutes/v1/minutes/obcnM2"); n != 2 {
		t.Errorf("the unreadable minute was tried %d times, want again on the second run", n)
	}
	if len(res.Docs) != 0 {
		t.Errorf("second run handed over %+v, want nothing new", res.Docs)
	}
}

// A minutes listing that fails (a missing scope) keeps its cursor and fails only itself.
func TestMinuteSearchFailureKeepsTheCursor(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	f.handle(minuteSearchPath, func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusBadRequest, 99991679, "no minutes:minutes.search:read")
	})
	s := newTestSyncer(t, clk)
	res, err := s.Run(t.Context(), binding(f, "primary~a1", larksyncwire.TierDocs), staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || res.Errors[0].Resource != larksyncwire.ResMinuteSearch || res.Errors[0].Kind != larksyncwire.ErrKindScope {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, moved := res.Cursors[larksyncwire.ResMinuteSearch]; moved {
		t.Errorf("cursors = %v", res.Cursors)
	}
}

// A minute linked in a message that cannot be read is no longer skipped silently either.
func TestLinkedMinuteUnreadableIsKeptWithItsReason(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)
	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_a"}}})
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_a", "ou_peer", "notes: https://tenant.feishu.cn/minutes/obcnX", testNow.Add(-time.Hour)),
	}})
	emptySearch(f)
	emptyDocs(f)
	f.handle("/open-apis/minutes/v1/minutes/obcnX", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 2091005, "permission denied")
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	m, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnX")
	if !ok || m.Revision != 0 || !strings.Contains(m.Note, "permission denied") || !slices.Equal(entries(m.Sources), []string{b.Key + "/message_link"}) {
		t.Fatalf("linked unreadable minute = %+v", m)
	}
}

// The hub's log says which minutes were kept without their transcript, and how many other documents were kept
// without their content.
func TestLogUnreadableNamesMinutesAndCountsDocuments(t *testing.T) {
	w := newServiceWorld(t)
	w.svc.logUnreadable("primary~a1", larksyncwire.Result{Docs: []larksyncwire.Doc{
		{ObjType: "minutes", ObjToken: "obcnM2", Note: "unreadable: get minute (permission denied, code 2091005)"},
		{ObjType: "docx", ObjToken: "doxN", Note: "unreadable: docx blocks (forbidden, code 1770032)"},
		{ObjType: "docx", ObjToken: "doxOK", Body: "fine"},
	}})
	logs := w.host.logged()
	if len(logs) != 2 || !strings.Contains(logs[0], "minute obcnM2") || !strings.Contains(logs[0], "permission denied") || !strings.Contains(logs[1], "1 documents") {
		t.Fatalf("logs = %q", logs)
	}
}
