package entitylinks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// readerKey marks the context the fake's ExtensionReader hands back, so a test sees which context HidesSession got.
type readerKey struct{}

// fakeHost is the component's Host in its tests: the platform's fake (the store, the sessions each computer lists and
// the routes the component serves), the models' lock, the sessions the reading extension is not shown, and whether a
// request may write.
type fakeHost struct {
	*platformtest.FakeBase
	models   *models.Component
	hidden   map[string]bool // session ids HidesSession hides
	readOnly bool            // TodoWriter refuses every request
	asked    []string        // the session ids HidesSession was asked about, "!" before one asked outside the reader's context
}

func (h *fakeHost) ExtensionReader(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), readerKey{}, true))
}

func (h *fakeHost) HidesSession(ctx context.Context, c proto.Session) bool {
	id := c.SessionID
	if ctx.Value(readerKey{}) == nil {
		id = "!" + id
	}
	h.asked = append(h.asked, id)
	return h.hidden[c.SessionID]
}

func (h *fakeHost) Models() *models.Component { return h.models }

func (h *fakeHost) TodoWriter(*http.Request) bool { return !h.readOnly }

// newFake is the component on a fake Host, with its routes served there.
func newFake(t *testing.T) (*Component, *fakeHost) {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t), models: models.New(nil), hidden: map[string]bool{}}
	c := New(h)
	c.Routes()
	return c, h
}

// serve is r answered by the routes the component served on h, as the hub relays it.
func (h *fakeHost) serve(r *http.Request) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, p := range h.Patterns() {
		mux.HandleFunc(p, h.Route(p))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// request is a request with no role header, a test's own: a full device's.
func request(h *fakeHost, method, path, body string) *httptest.ResponseRecorder {
	return h.serve(httptest.NewRequest(method, path, strings.NewReader(body)))
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"). It serves the
// graph's six routes.
func TestNewTakesNoService(t *testing.T) {
	c, h := newFake(t)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	want := []string{
		"GET /api/v1/entities/resources", "PUT /api/v1/entities/resources/{id}", "DELETE /api/v1/entities/resources/{id}",
		"GET /api/v1/entities/links", "PUT /api/v1/entities/links/{id}", "DELETE /api/v1/entities/links/{id}",
	}
	if got := h.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes = %q, want %q", got, want)
	}
}
