package reviewtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewstore"
)

// CheckReviewStoreAdaptsRawDB verifies that a Hub wired with a raw *db.DB adapts
// reviewStore() through reviewstore.Resolve rather than silently returning nil,
// while preserving custom in-memory fakes directly and returning nil on nil store.
func CheckReviewStoreAdaptsRawDB(t *testing.T, resolve func(any) any) {
	t.Helper()
	if got := resolve(nil); got != nil {
		t.Fatalf("resolve(nil) = %v, want nil", got)
	}
	if got := resolve((*db.DB)(nil)); got != nil {
		t.Fatalf("resolve((*db.DB)(nil)) = %v, want nil", got)
	}
	mem := NewMemory()
	if got := resolve(mem); got != mem {
		t.Fatalf("resolve(custom Memory) = %v, want direct %p", got, mem)
	}
	adapted := resolve(&db.DB{})
	if adapted == nil {
		t.Fatal("resolve(&db.DB{}) = nil, want adapted *reviewstore.Store")
	}
	type lister interface {
		ListReviewSnapshots(context.Context, string, string) ([]reviewstore.ReviewSnapshot, error)
	}
	l, ok := adapted.(lister)
	if !ok {
		t.Fatalf("resolve(&db.DB{}) returned %T without ListReviewSnapshots", adapted)
	}
	if _, err := l.ListReviewSnapshots(context.Background(), "", ""); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB ListReviewSnapshots err = %v, want db.ErrNilExecutor", err)
	}
}

// CheckOwnerCredentialDenial verifies paired and extension callers are rejected before hitting the store.
func CheckOwnerCredentialDenial(t *testing.T, handlers ...http.Handler) {
	t.Helper()
	for _, h := range handlers {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/review-shares", nil))
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "permission_denied") {
			t.Fatalf("expected denial before store access, got %d %s", response.Code, response.Body)
		}
	}
}

// CheckRedactionInLogsAndRoutes verifies public review paths never expose raw tokens or asset IDs.
func CheckRedactionInLogsAndRoutes(t *testing.T, tok string, loggedPath func(string) string, routeOf func(*http.Request) string) {
	t.Helper()
	for _, p := range []string{
		"/r/" + tok,
		"/api/public/reviews/" + tok,
		"/api/public/reviews/" + tok + "/comments",
		"/api/public/reviews/" + tok + "/assets/asset12345",
	} {
		if got := loggedPath(p); strings.Contains(got, tok) || strings.Contains(got, "asset12345") {
			t.Fatalf("loggedPath(%q) leaked secret/id: %q", p, got)
		}
		if got := routeOf(httptest.NewRequest(http.MethodGet, p, nil)); strings.Contains(got, tok) {
			t.Fatalf("routeOf(%q) leaked secret: %q", p, got)
		}
	}
}

// CheckDefaultByteBudget exercises CheckByteBudget with the standard multibyte review fixture.
func CheckDefaultByteBudget(t *testing.T, fixture Fixture) {
	// Every character takes three bytes, as in Chinese or Japanese text, so a clip by characters leaves too many bytes.
	wide := func(characters int) string { return strings.Repeat("€", characters) }
	CheckByteBudget(t, fixture, reviewstore.ReviewSnapshot{
		Title:    wide(180),
		Markdown: "# " + wide(160),
	}, reviewstore.ReviewComment{
		SectionKey:   "sec-1",
		SectionLabel: wide(48),
		AuthorName:   wide(3),
		AuthorRole:   "reviewer",
		Visibility:   "public",
		QuoteText:    strings.Repeat(wide(4)+"<&>", 10),
		Body:         strings.Repeat(wide(7)+"<>\"", 40),
		IPHash:       strings.Repeat("a", 64),
	})
}

// CheckOptInGate verifies that disabling external-review closes owner routes, public review pages/API,
// AppReviews bus RPCs, and background digest delivery without deleting stored snapshots or comments,
// and that re-enabling restores all surfaces with history intact.
func CheckOptInGate(
	t *testing.T,
	fixture Fixture,
	messages <-chan []byte,
	setFeatures func([]string),
	appCall func(context.Context, string, assistantwire.AppCall) (json.RawMessage, bool, error),
) {
	t.Helper()
	snapID, rawTok := fixture.Create(t, map[string]any{
		"title":          "Design Spec",
		"markdown":       "# Overview\nBody text",
		"source_machine": "m-1",
		"source_session": "s-1",
		"confirmed":      true,
	})
	commentBody, _ := json.Marshal(map[string]any{
		"display_name": "Reviewer",
		"section_key":  "sec-1",
		"body":         "Looks good",
	})
	cReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawTok+"/comments", bytes.NewReader(commentBody))
	cReq.RemoteAddr = "198.51.100.41:1234"
	cReq.Header.Set("Content-Type", "application/json")
	cw := httptest.NewRecorder()
	fixture.Handler.ServeHTTP(cw, cReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("guest comment with external-review on: %d %s", cw.Code, cw.Body.String())
	}

	assertClosed := func(label string, features []string) {
		t.Helper()
		setFeatures(features)
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/review-shares"},
			{http.MethodPost, "/api/v1/review-shares"},
			{http.MethodGet, "/api/v1/review-shares/" + snapID},
			{http.MethodPost, "/api/v1/review-shares/" + snapID + "/digest"},
		} {
			r := httptest.NewRequest(tc.method, "https://hub.example.test"+tc.path, nil)
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Authorization", "Bearer "+fixture.Token)
			rec := httptest.NewRecorder()
			fixture.Handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: %s %s = %d, want 404", label, tc.method, tc.path, rec.Code)
			}
		}
		for _, p := range []string{"/r/" + rawTok, "/review-assets/app.js", "/api/public/reviews/" + rawTok} {
			r := httptest.NewRequest(http.MethodGet, "https://hub.example.test"+p, nil)
			rec := httptest.NewRecorder()
			fixture.Handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: GET %s = %d, want 404", label, p, rec.Code)
			}
		}
		if _, _, err := appCall(t.Context(), assistantwire.AssistantID, assistantwire.AppCall{
			AppID: assistantwire.AppReviews, Method: assistantwire.ReviewsList, Params: json.RawMessage(`{}`),
		}); err == nil {
			t.Fatalf("%s: expected AppReviews list refusal", label)
		}
		if _, _, err := appCall(t.Context(), assistantwire.AssistantID, assistantwire.AppCall{
			AppID: assistantwire.AppReviews, Method: assistantwire.ReviewsGet,
			Params: json.RawMessage(`{"id":"` + snapID + `"}`),
		}); err == nil {
			t.Fatalf("%s: expected AppReviews get refusal", label)
		}
		if digested, err := fixture.Flush(0); err != nil || digested != 0 {
			t.Fatalf("%s: Flush = %d, %v; want 0, nil", label, digested, err)
		}
		select {
		case msg := <-messages:
			t.Fatalf("%s: unexpected digest notification while off: %s", label, string(msg))
		default:
		}
		snap, _, comments, err := fixture.Store.ReviewSnapshotByID(t.Context(), snapID)
		if err != nil || snap.ID != snapID || len(comments) != 1 || comments[0].Body != "Looks good" {
			t.Fatalf("%s: historical snapshot/comments altered while off: err=%v snap=%+v comments=%+v", label, err, snap, comments)
		}
	}

	assertClosed("module off", []string{"modules", "module.weekly-review", "module.web-publishing", "module.second-opinion"})
	assertClosed("older manager without modules marker", []string{"extensions"})
	assertClosed("older manager announcing feature without marker", []string{"module.external-review"})
	assertClosed("disconnected manager", nil)

	setFeatures([]string{"modules", "module.external-review"})
	listReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares", nil)
	listReq.RemoteAddr = "127.0.0.1:1234"
	listReq.Header.Set("Authorization", "Bearer "+fixture.Token)
	lw := httptest.NewRecorder()
	fixture.Handler.ServeHTTP(lw, listReq)
	if lw.Code != http.StatusOK {
		t.Fatalf("re-enabled list: %d %s", lw.Code, lw.Body.String())
	}
	if _, _, err := appCall(t.Context(), assistantwire.AssistantID, assistantwire.AppCall{
		AppID: assistantwire.AppReviews, Method: assistantwire.ReviewsList, Params: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("re-enabled AppReviews list failed: %v", err)
	}
	if digested, err := fixture.Flush(0); err != nil || digested != 1 {
		t.Fatalf("re-enabled digest flush = %d, %v; want 1, nil", digested, err)
	}
	select {
	case <-messages:
	case <-time.After(2 * time.Second):
		t.Fatal("re-enabled digest did not deliver notification")
	}
}
