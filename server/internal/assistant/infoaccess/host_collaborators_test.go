package infoaccess

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// TestNilCollaboratorsFailClosed verifies that nil Component, zero Component, nil Host, typed-nil Host,
// omitted Options, explicit nil Options, and explicit nil callbacks never panic and fail closed for every
// space, category, and access-gate collaborator as well as public methods and HTTP route handlers.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	var typedNilHost *fakeHost

	variants := []struct {
		name string
		c    *Component
	}{
		{name: "nil_component", c: nil},
		{name: "zero_component", c: &Component{}},
		{name: "nil_host_omitted_options", c: New(nil, nil)},
		{name: "typed_nil_host_omitted_options", c: New(typedNilHost, nil)},
		{name: "typed_nil_host_with_owners", c: New(typedNilHost, &OwnerCache{})},
		{name: "live_host_omitted_options", c: New(platformtest.NewBase(t), &OwnerCache{})},
		{name: "live_host_explicit_nil_option", c: New(platformtest.NewBase(t), &OwnerCache{}, nil)},
		{
			name: "live_host_all_nil_callbacks",
			c: New(
				platformtest.NewBase(t),
				&OwnerCache{},
				WithSpaceLookup(nil, nil),
				WithCategories(nil),
				WithAccessGates(nil, nil),
			),
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.c

			// Direct collaborator helpers must fail closed without panicking.
			if space, ok := c.conversationSpace(ctx, "conv-1"); space != "" || ok {
				t.Fatalf("conversationSpace = (%q, %v), want (\"\", false)", space, ok)
			}
			if floor, ok := c.trackFloor(ctx, "health"); floor != nil || ok {
				t.Fatalf("trackFloor = (%v, %v), want (nil, false)", floor, ok)
			}
			if cats, ok := c.normalCategories([]string{"health"}); cats != nil || ok {
				t.Fatalf("normalCategories = (%v, %v), want (nil, false)", cats, ok)
			}
			if !c.extensionHides(ctx, "health") {
				t.Fatal("extensionHides must fail closed (true) when unwired")
			}
			if !c.extensionHides(ctx, "") {
				t.Fatal("extensionHides(\"\") must fail closed (true) when unwired")
			}

			// spacesWriter with nil ResponseWriter must return false without panicking.
			req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/conv-1/categories", nil)
			if c.spacesWriter(nil, req) {
				t.Fatal("spacesWriter(nil, req) must fail closed (false)")
			}

			// spacesWriter with non-nil ResponseWriter must write 403 Forbidden and return false.
			rec := httptest.NewRecorder()
			if c.spacesWriter(rec, req) {
				t.Fatal("spacesWriter(rec, req) must fail closed (false)")
			}
			if rec.Code != http.StatusForbidden {
				t.Fatalf("spacesWriter status = %d, want %d", rec.Code, http.StatusForbidden)
			}

			// Public Component methods must never panic and must fail closed on nil/typed-nil Host or nil OwnerCache.
			if c.ExtensionIsOwner(ctx, "qa-ext") {
				t.Fatal("ExtensionIsOwner must fail closed (false)")
			}
			if owners := c.ExtensionOwners(ctx); len(owners) != 0 {
				t.Fatalf("ExtensionOwners = %v, want empty", owners)
			}
			if err := c.ForgetExtensionTrust(ctx, "qa-ext"); err != nil {
				t.Fatalf("ForgetExtensionTrust = %v, want nil", err)
			}
			c.Routes()

			// HTTP route handlers must fail closed without panicking even when invoked directly.
			wList := httptest.NewRecorder()
			c.extensionTrustList(wList, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/extension-trust", nil))
			if wList.Code != http.StatusServiceUnavailable {
				t.Fatalf("extensionTrustList status = %d, want %d", wList.Code, http.StatusServiceUnavailable)
			}

			wPut := httptest.NewRecorder()
			rPut := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/extension-trust/qa", strings.NewReader(`{"trust":"owner","categories":[]}`))
			rPut.SetPathValue("id", "qa")
			c.extensionTrustSet(wPut, rPut)
			if wPut.Code != http.StatusServiceUnavailable && wPut.Code != http.StatusBadRequest {
				t.Fatalf("extensionTrustSet(PUT) status = %d, want 503 or 400", wPut.Code)
			}

			wPatch := httptest.NewRecorder()
			rPatch := httptest.NewRequest(http.MethodPatch, "/api/v1/assistant/extension-trust/qa", strings.NewReader(`{"category":"health","action":"grant"}`))
			rPatch.SetPathValue("id", "qa")
			c.extensionTrustSet(wPatch, rPatch)
			if wPatch.Code != http.StatusServiceUnavailable && wPatch.Code != http.StatusBadRequest {
				t.Fatalf("extensionTrustSet(PATCH) status = %d, want 503 or 400", wPatch.Code)
			}

			wGetCat := httptest.NewRecorder()
			rGetCat := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/conv-1/categories", nil)
			rGetCat.SetPathValue("id", "conv-1")
			c.conversationCategoriesGet(wGetCat, rGetCat)
			if wGetCat.Code != http.StatusForbidden {
				t.Fatalf("conversationCategoriesGet status = %d, want %d", wGetCat.Code, http.StatusForbidden)
			}

			wPutCat := httptest.NewRecorder()
			rPutCat := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/conversations/conv-1/categories", strings.NewReader(`{"add":["health"]}`))
			rPutCat.SetPathValue("id", "conv-1")
			c.conversationCategoriesSet(wPutCat, rPutCat)
			if wPutCat.Code != http.StatusForbidden {
				t.Fatalf("conversationCategoriesSet status = %d, want %d", wPutCat.Code, http.StatusForbidden)
			}
		})
	}
}

// TestUnwiredRouteHandlersFailClosedWithTrustStore verifies that even when a live Store is present,
// omitting Options still refuses category writes (unknown category / forbidden) and hides extension access.
func TestUnwiredRouteHandlersFailClosedWithTrustStore(t *testing.T) {
	h := &fakeHost{mux: http.NewServeMux()}
	st := &trustStore{
		h:      h,
		trusts: map[string]db.ExtensionTrust{"qa": {Extension: "qa", Trust: assistantwire.ExtensionTrustOwner, Categories: []string{"health"}}},
	}
	h.store = onlyTrust{trustStore: st}

	// Wire only host + nil owners cache, with no options: ExtensionOwners still works without panicking on nil cache.
	c := New(h, nil)
	if got := c.ExtensionOwners(callerCtx(t)); !slices.Equal(got, []string{"qa"}) {
		t.Fatalf("ExtensionOwners with nil cache = %v, want [qa]", got)
	}
	// PUT/PATCH with unwired NormalCategories must fail closed with 400 rather than writing to the store.
	c.Routes()
	h.take()
	wPut := h.serve(context.Background(), "", http.MethodPut, "/api/v1/assistant/extension-trust/qa", `{"trust":"owner","categories":[]}`)
	if wPut.Code != http.StatusBadRequest {
		t.Fatalf("PUT with unwired categories: status = %d %s, want 400", wPut.Code, wPut.Body)
	}
	wPatch := h.serve(context.Background(), "", http.MethodPatch, "/api/v1/assistant/extension-trust/qa", `{"category":"health","action":"grant"}`)
	if wPatch.Code != http.StatusBadRequest {
		t.Fatalf("PATCH with unwired categories: status = %d %s, want 400", wPatch.Code, wPatch.Body)
	}
	// Conversation category routes with unwired SpacesWriter must fail closed with 403.
	wCat := h.serve(context.Background(), "", http.MethodGet, "/api/v1/assistant/conversations/conv-1/categories", "")
	if wCat.Code != http.StatusForbidden {
		t.Fatalf("GET categories with unwired SpacesWriter: status = %d %s, want 403", wCat.Code, wCat.Body)
	}
	// Wiring SpacesWriter + ConversationSpace (without ExtensionHides) must still hide a tracked conversation from extensions (404).
	h2 := &fakeHost{mux: http.NewServeMux()}
	c2 := New(
		h2,
		&OwnerCache{},
		WithSpaceLookup(func(context.Context, string) (string, bool) { return "health", true }, nil),
		WithAccessGates(nil, func(http.ResponseWriter, *http.Request) bool { return true }),
	)
	c2.Routes()
	wHidden := h2.serve(context.Background(), "extension", http.MethodGet, "/api/v1/assistant/conversations/conv-1/categories", "")
	if wHidden.Code != http.StatusNotFound {
		t.Fatalf("GET categories with unwired ExtensionHides: status = %d %s, want 404", wHidden.Code, wHidden.Body)
	}

	// Wiring SpacesWriter + Categories without WithSpaceLookup must fail closed for extension readers (404)
	// on both GET and PUT, and must refuse category removals (409) when trackFloor/conversationSpace is unwired.
	h3 := &fakeHost{mux: http.NewServeMux()}
	cats := &catStore{h: h3, rows: map[string][]db.InfoCategory{"conv-1": {{Category: "health"}}}}
	h3.store = onlyCats{catStore: cats}
	c3 := New(
		h3,
		&OwnerCache{},
		WithCategories(h3.normalCategories),
		WithAccessGates(func(context.Context, string) bool { return false }, func(http.ResponseWriter, *http.Request) bool { return true }),
	)
	c3.Routes()
	h3.take()
	wExtGet := h3.serve(context.Background(), "extension", http.MethodGet, "/api/v1/assistant/conversations/conv-1/categories", "")
	if wExtGet.Code != http.StatusNotFound {
		t.Fatalf("GET categories as extension with unwired WithSpaceLookup: status = %d %s, want 404", wExtGet.Code, wExtGet.Body)
	}
	wExtPut := h3.serve(context.Background(), "extension", http.MethodPut, "/api/v1/assistant/conversations/conv-1/categories", `{"add":["finance"]}`)
	if wExtPut.Code != http.StatusNotFound {
		t.Fatalf("PUT categories as extension with unwired WithSpaceLookup: status = %d %s, want 404", wExtPut.Code, wExtPut.Body)
	}
	wUserRemove := h3.serve(context.Background(), "", http.MethodPut, "/api/v1/assistant/conversations/conv-1/categories", `{"remove":["health"]}`)
	if wUserRemove.Code != http.StatusConflict {
		t.Fatalf("PUT remove category with unwired WithSpaceLookup: status = %d %s, want 409", wUserRemove.Code, wUserRemove.Body)
	}

	// Wiring ConversationSpace without TrackFloor must still refuse category removals (409).
	h4 := &fakeHost{mux: http.NewServeMux()}
	h4.store = onlyCats{catStore: &catStore{h: h4, rows: map[string][]db.InfoCategory{}}}
	c4 := New(
		h4,
		&OwnerCache{},
		WithSpaceLookup(func(context.Context, string) (string, bool) { return "health", true }, nil),
		WithCategories(h4.normalCategories),
		WithAccessGates(func(context.Context, string) bool { return false }, func(http.ResponseWriter, *http.Request) bool { return true }),
	)
	c4.Routes()
	h4.take()
	wPartialRemove := h4.serve(context.Background(), "", http.MethodPut, "/api/v1/assistant/conversations/conv-1/categories", `{"remove":["health"]}`)
	if wPartialRemove.Code != http.StatusConflict {
		t.Fatalf("PUT remove category with nil trackFloor: status = %d %s, want 409", wPartialRemove.Code, wPartialRemove.Body)
	}
}

// TestWiredCollaboratorsDelegateDirectly verifies that all five Option-wired callbacks delegate directly
// with exact arguments and return values.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	var (
		gotSpaceID    string
		gotFloorSpace string
		gotNormCats   []string
		gotHideSpace  string
		gotWriterReq  *http.Request
	)

	c := New(
		platformtest.NewBase(t),
		&OwnerCache{},
		WithSpaceLookup(
			func(_ context.Context, id string) (string, bool) {
				gotSpaceID = id
				return "health", true
			},
			func(_ context.Context, space string) ([]string, bool) {
				gotFloorSpace = space
				return []string{"health"}, true
			},
		),
		WithCategories(func(cats []string) ([]string, bool) {
			gotNormCats = slices.Clone(cats)
			return []string{"finance", "health"}, true
		}),
		WithAccessGates(
			func(_ context.Context, space string) bool {
				gotHideSpace = space
				return false
			},
			func(_ http.ResponseWriter, r *http.Request) bool {
				gotWriterReq = r
				return true
			},
		),
	)

	if space, ok := c.conversationSpace(ctx, "conv-42"); space != "health" || !ok || gotSpaceID != "conv-42" {
		t.Fatalf("conversationSpace = (%q, %v), id=%q", space, ok, gotSpaceID)
	}
	if floor, ok := c.trackFloor(ctx, "health"); !slices.Equal(floor, []string{"health"}) || !ok || gotFloorSpace != "health" {
		t.Fatalf("trackFloor = (%v, %v), space=%q", floor, ok, gotFloorSpace)
	}
	if cats, ok := c.normalCategories([]string{"Health", "Finance"}); !slices.Equal(cats, []string{"finance", "health"}) || !ok || !slices.Equal(gotNormCats, []string{"Health", "Finance"}) {
		t.Fatalf("normalCategories = (%v, %v), got=%v", cats, ok, gotNormCats)
	}
	if c.extensionHides(ctx, "health") || gotHideSpace != "health" {
		t.Fatalf("extensionHides did not delegate cleanly, space=%q", gotHideSpace)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/conversations/conv-42/categories", nil)
	rec := httptest.NewRecorder()
	if !c.spacesWriter(rec, req) || gotWriterReq != req {
		t.Fatalf("spacesWriter did not delegate cleanly, req=%v", gotWriterReq)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("allowed spacesWriter wrote unexpected body: %s", rec.Body.String())
	}
}
