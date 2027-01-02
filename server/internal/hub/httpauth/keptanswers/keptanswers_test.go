package keptanswers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	uiPath   = "/api/v1/extensions/-/ui?placement=nav_page"
	listPath = "/api/v1/extensions"

	places = `{"ui":[` +
		`{"extension":"calendar","id":"agenda","title":"Agenda <b>","placement":"nav_page","badge":{"text":"12"}},` +
		`{"extension":"calendar","id":"card","title":"Agenda","placement":"overview_card"},` +
		`{"extension":"notes","id":"home","title":"Notes","placement":"nav_page","badge":{"text":"New"},"badge_off":true},` +
		`{"extension":"tracker","id":"open","title":"Open items","placement":"nav_page","badge":{"text":"1"}}]}`
	extensions = `{"extensions":[{"id":"calendar","nav_badge":true},{"id":"notes","nav_badge":false},{"id":"tracker","nav_badge":true},{"id":"no-page"}],"more":1}`
)

func ask(a *Answers, manager, path string) *Ask {
	return a.Of(httptest.NewRequest(http.MethodGet, path, nil), manager, "", "")
}

func keep(k *Ask, body string) {
	k.Keep(http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(body))}}, []byte(body))
}

// replay is the answer kept for path: its raw body and what it says; "" without one.
func replay(t *testing.T, a *Answers, manager, path string) (string, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	if !ask(a, manager, path).Replay(w) {
		return "", nil
	}
	if length := w.Header().Get("Content-Length"); w.Code != http.StatusOK || length != "" && length != strconv.Itoa(w.Body.Len()) {
		t.Errorf("%s: %d, Content-Length %s for %d bytes", path, w.Code, length, w.Body.Len())
	}
	return w.Body.String(), decoded(t, w.Body.String())
}

func decoded(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func entry(answer map[string]any, list string, i int) map[string]any {
	return answer[list].([]any)[i].(map[string]any)
}

// A badge turned off after a list was read stays off in it, and one turned on counts again, in the fields the manager
// answers them in. Everything else the list says is as it was.
func TestReplayHasTheLastChoice(t *testing.T) {
	var a Answers
	keep(ask(&a, assistantwire.AssistantID, uiPath), places)
	keep(ask(&a, assistantwire.AssistantID, listPath), extensions)
	a.Heard(assistantwire.AssistantID, []byte(`{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":false}`))
	a.Heard(assistantwire.AssistantID, []byte(`{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"15"},"badge_off":true}`))
	a.Heard(assistantwire.AssistantID, []byte(`{"type":"extension_ui","extension":"notes","id":"home","badge":{"text":"New"},"badge_off":false}`))
	// Said by another manager about its own extension of that name, and by a manager from before the choice.
	a.Heard("m-other", []byte(`{"type":"extension_ui","extension":"tracker","id":"open","badge":{"text":"1"},"badge_off":true}`))
	a.Heard(assistantwire.AssistantID, []byte(`{"type":"extension_ui","extension":"tracker","id":"open","badge":{"text":"1"}}`))

	want := decoded(t, places)
	entry(want, "ui", 0)["badge_off"] = true
	delete(entry(want, "ui", 2), "badge_off")
	if _, got := replay(t, &a, assistantwire.AssistantID, uiPath); !reflect.DeepEqual(got, want) {
		t.Errorf("places:\n got %v\nwant %v", got, want)
	}
	want = decoded(t, extensions)
	entry(want, "extensions", 0)["nav_badge"] = false
	entry(want, "extensions", 1)["nav_badge"] = true
	if _, got := replay(t, &a, assistantwire.AssistantID, listPath); !reflect.DeepEqual(got, want) {
		t.Errorf("extensions:\n got %v\nwant %v", got, want)
	}
}

// Only what a manager said after a list was asked for is newer than that list.
func TestOnlyLaterChoicesChangeAList(t *testing.T) {
	off := []byte(`{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":true}`)
	t.Run("said before it was asked for", func(t *testing.T) {
		var a Answers
		a.Heard("m-one", off)
		keep(ask(&a, "m-one", uiPath), places)
		if got, _ := replay(t, &a, "m-one", uiPath); got != places {
			t.Errorf("an older choice changed it: %s", got)
		}
	})
	t.Run("said while it was read", func(t *testing.T) {
		var a Answers
		read := ask(&a, "m-one", uiPath)
		a.Heard("m-one", off)
		keep(read, places)
		if _, got := replay(t, &a, "m-one", uiPath); entry(got, "ui", 0)["badge_off"] != true {
			t.Errorf("a list overtaken by the choice brings the badge back: %v", got)
		}
	})
}

// An answer is one manager's to one question for one renderer, and only the routes of extwire.KeptRoutes are kept. What
// has nothing to do with badges comes back byte for byte.
func TestKeptByManagerQuestionAndRenderer(t *testing.T) {
	var a Answers
	get := httptest.NewRequest(http.MethodGet, uiPath, nil)
	a.Of(get, "m-one", "web", "").Keep(nil, []byte("not a list"))
	a.Heard("m-one", []byte(`{"type":"extension_ui","extension":"calendar","id":"agenda","badge":null,"badge_off":true}`))
	for _, tc := range []struct {
		name    string
		k       *Ask
		replays bool
	}{
		{"the same question", a.Of(get, "m-one", "web", ""), true},
		{"another manager", a.Of(get, "m-two", "web", ""), false},
		{"another platform", a.Of(get, "m-one", "ios", ""), false},
		{"other capabilities", a.Of(get, "m-one", "web", extwire.UIWebBundle), false},
		{"another query", a.Of(httptest.NewRequest(http.MethodGet, "/api/v1/extensions/-/ui", nil), "m-one", "web", ""), false},
		{"a change", a.Of(httptest.NewRequest(http.MethodPost, uiPath, nil), "m-one", "web", ""), false},
		{"a route that is not kept", a.Of(httptest.NewRequest(http.MethodGet, "/api/v1/extensions/calendar/-/", nil), "m-one", "web", ""), false},
	} {
		w := httptest.NewRecorder()
		if got := tc.k.Replay(w); got != tc.replays || got && w.Body.String() != "not a list" {
			t.Errorf("%s: replayed %t %q", tc.name, got, w.Body)
		}
	}
}
