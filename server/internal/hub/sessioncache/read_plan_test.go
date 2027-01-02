package sessioncache

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadPlanPreservesLegacyCursorAndHistoryPrecedence(t *testing.T) {
	for _, query := range []string{"", "before_seq=", "user_inputs=1&before_seq=7"} {
		q, _ := url.ParseQuery(query)
		if _, ok := PlanItems("s", q).Params["before_seq"]; ok {
			t.Errorf("unexpected cursor for %q", query)
		}
	}
	q := url.Values{"before_seq": {"0"}, "session_id": {"s"}, "include_inactive": {"true"}}
	if PlanItems("s", q).Params["before_seq"] != 0 {
		t.Error("lost explicit zero cursor")
	}
	if mode, err := PlanList(q); err != nil || !mode.History() || mode.Paged() {
		t.Errorf("history: %+v %v", mode, err)
	}
	q.Add("include_inactive", "false")
	if _, err := PlanList(q); err == nil {
		t.Error("accepted multiple history values")
	}
	q.Del("include_inactive")
	if mode, err := PlanList(q); err != nil || !mode.Paged() || mode.History() {
		t.Errorf("lookup: %+v %v", mode, err)
	}
}

func TestReadPlanIncludeEventsKeyIsolation(t *testing.T) {
	plainQ := url.Values{"user_inputs": {"1"}, "meta_only": {"1"}, "highlights": {"1"}}
	eventsQ := url.Values{"user_inputs": {"1"}, "meta_only": {"1"}, "highlights": {"1"}, "include_events": {"1"}}
	noHighlightsQ := url.Values{"user_inputs": {"1"}, "include_events": {"1"}}

	plain := PlanItems("s", plainQ)
	events := PlanItems("s", eventsQ)
	noHl := PlanItems("s", noHighlightsQ)

	if _, ok := plain.Params["include_events"]; ok {
		t.Fatalf("plain highlights plan unexpectedly forwarded include_events: %#v", plain.Params)
	}
	if events.Params["include_events"] != true {
		t.Fatalf("include_events=1 missing from plan params: %#v", events.Params)
	}
	if _, ok := noHl.Params["include_events"]; ok {
		t.Fatalf("include_events without highlights must not be forwarded: %#v", noHl.Params)
	}
	if plain.Query == events.Query {
		t.Fatalf("Query key collided between plain highlights and include_events: %+v", plain.Query)
	}
}

func TestHistoryReadDoesNotGrantControlOrResume(t *testing.T) {
	m := new(int)
	book := DeletionBook{loaded: true}
	restricted := func(*http.Request) bool { return true }
	s := PrivateSessions[int]{
		Restricted: restricted, HideSpaces: restricted,
		Machine: func(string) *int { return m }, ID: func(*int) string { return "m" },
		Session:     func(*int, string) (proto.Session, bool) { return proto.Session{}, false },
		History:     func(string, string, time.Time) bool { return true },
		Deletions:   func() Deletions { return book.Bind(nil, nil, nil) },
		ResumeCheck: func(*int) bool { return false }, HadList: func(*int) bool { return true }, Reported: func(*int) bool { return true },
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.SetPathValue("mid", "m")
	r.SetPathValue("sid", "s")
	next := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	read, control, resume := httptest.NewRecorder(), httptest.NewRecorder(), httptest.NewRecorder()
	s.Readable(next)(read, r)
	s.Controllable(next)(control, r)
	if checked, ok := s.Resume(resume, m, "s"); checked || ok || read.Code != 204 || control.Code != 404 || resume.Code != 404 {
		t.Fatalf("read %d control %d resume %d (%v %v)", read.Code, control.Code, resume.Code, checked, ok)
	}
	s.Reported = func(*int) bool { return false }
	w := httptest.NewRecorder()
	if _, ok := s.Resume(w, m, "s"); ok || w.Code != 503 || w.Header().Get("Retry-After") != "5" {
		t.Fatalf("unreported: %d", w.Code)
	}
	s.ResumeCheck = func(*int) bool { return true }
	if checked, ok := s.Resume(httptest.NewRecorder(), m, "s"); !checked || !ok {
		t.Fatal("resume missing node recheck")
	}
}
