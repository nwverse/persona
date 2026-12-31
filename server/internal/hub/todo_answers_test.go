package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

const (
	todoAnswersTestPath = "/api/v1/todos"
	todoAnswersFirst    = `{"todos":[{"id":"todo_first"}],"counts":{"open":1}}`
	todoAnswersSecond   = `{"todos":[{"id":"todo_second"}],"counts":{"open":2}}`
	todoAnswersOther    = "m-other"
)

func todoAnswersTestTag(body string) string {
	sum := sha256.Sum256([]byte(body))
	return `W/"tm1-` + hex.EncodeToString(sum[:16]) + `"`
}

func writeTodoAnswerFixture(w http.ResponseWriter, status int, body, tag, revision string) {
	w.Header().Set("Content-Type", "application/json")
	if tag != "" {
		w.Header().Set("ETag", tag)
	}
	if revision != "" {
		w.Header().Set(assistantwire.TodoRevisionHeader, revision)
	}
	w.WriteHeader(status)
	if body != "" {
		_, _ = w.Write([]byte(body))
	}
}

func readTodoAnswerFixture(h *Hub, target, tag string, ask func(http.ResponseWriter, *http.Request, string)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if tag != "" {
		r.Header.Set("If-None-Match", tag)
	}
	w := httptest.NewRecorder()
	h.lists().Merge(w, r, "todos", ask)
	return w
}

func addTodoAnswerFixtureManager(h *Hub) {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	h.bus.current = map[string]*busConn{todoAnswersOther: {presence: busPresence{ID: todoAnswersOther, Role: bus.RoleManager}}}
}

func requireTodoAnswerCondition(t *testing.T, r *http.Request, tag string) {
	t.Helper()
	var want []string
	if tag != "" {
		want = []string{tag}
	}
	if got := r.Header.Values("If-None-Match"); !slices.Equal(got, want) {
		t.Fatalf("manager received If-None-Match %q, want %q", got, want)
	}
}

func TestTodoAnswersIsolatesRequestShapes(t *testing.T) {
	const query = "?fields=list&closed_limit=50"
	const reordered = "?closed_limit=50&fields=list"
	full := principal{Role: roleFull}
	extA := principal{Role: roleExtension, Extension: "extension-a", Manager: assistantwire.AssistantID}
	extB := principal{Role: roleExtension, Extension: "extension-b", Manager: assistantwire.AssistantID}
	tag := todoAnswersTestTag(todoAnswersFirst)
	for _, tc := range []struct {
		name, suffix, lang string
		warmAs, readAs     principal
		want               string
	}{
		{"query", "?fields=list&closed_limit=1", "en", full, full, ""},
		{"reordered query", reordered, "en", full, full, tag},
		{"query credential", reordered + "&token=example", "en", full, full, tag},
		{"role", query, "en", full, principal{Role: roleReadOnly}, ""},
		{"language", query, "ja", full, full, ""},
		{"extension", query, "en", extA, extB, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			read := func(suffix, lang string, p principal, want string) {
				t.Helper()
				r := httptest.NewRequest(http.MethodGet, todoAnswersTestPath+suffix, nil)
				r.Header.Set("Accept-Language", lang)
				r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
				w := httptest.NewRecorder()
				h.lists().Merge(w, r, "todos", func(w http.ResponseWriter, r *http.Request, _ string) {
					requireTodoAnswerCondition(t, r, want)
					writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, tag, "")
				})
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"todo_first"`) {
					t.Fatalf("shape %q: %d %s", suffix, w.Code, w.Body)
				}
			}
			read(query, "en", tc.warmAs, "")
			read(tc.suffix, tc.lang, tc.readAs, tc.want)
		})
	}
}

func TestTodoAnswersPagedReadStripsCondition(t *testing.T) {
	h := newTestHub(t)
	for _, selector := range []string{"", "&manager=" + assistantwire.AssistantID} {
		for range 2 {
			got := readTodoAnswerFixture(h, todoAnswersTestPath+"?limit=1"+selector, `W/"t1-example"`, func(w http.ResponseWriter, r *http.Request, _ string) {
				requireTodoAnswerCondition(t, r, "")
				const page = `{"todos":[{"id":"todo_first"}],"has_more":false}`
				writeTodoAnswerFixture(w, http.StatusOK, page, todoAnswersTestTag(page), "")
			})
			if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"todo_first"`) {
				t.Fatalf("page: %d %s", got.Code, got.Body)
			}
		}
	}
}

func TestTodoAnswersManagerRemovalFreesEntries(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = &memIdents{}
	if _, err := h.createBusToken(t.Context(), todoAnswersOther, "Example manager"); err != nil {
		t.Fatal(err)
	}
	addTodoAnswerFixtureManager(h)
	const named = todoAnswersTestPath + "?manager=" + todoAnswersOther

	tag := todoAnswersTestTag(todoAnswersSecond)
	ask := func(w http.ResponseWriter, _ *http.Request, _ string) {
		writeTodoAnswerFixture(w, http.StatusOK, todoAnswersSecond, tag, "")
	}
	readTodoAnswerFixture(h, named, "", ask)
	if h.listReads.TodoBytes() == 0 {
		t.Fatal("warm-up did not keep the tagged answer")
	}
	readTodoAnswerFixture(h, named, "", func(w http.ResponseWriter, r *http.Request, id string) {
		requireTodoAnswerCondition(t, r, tag)
		if ok, err := h.revokeBusToken(t.Context(), todoAnswersOther); !ok || err != nil {
			t.Fatalf("remove manager: %v %v", ok, err)
		}
		ask(w, r, id)
	})
	// The fake connection is still in the live roster while its token is revoked.
	readTodoAnswerFixture(h, named, "", func(w http.ResponseWriter, r *http.Request, id string) {
		requireTodoAnswerCondition(t, r, "")
		ask(w, r, id)
	})
	if h.listReads.TodoBytes() != 0 {
		t.Fatal("replies from the removed manager repopulated the cache")
	}
}
