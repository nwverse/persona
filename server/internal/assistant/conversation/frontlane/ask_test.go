package frontlane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestAsk(t *testing.T) {
	lead := func() *module { return &module{outcome: modapi.OwnerMessageLeadTo} }
	for name, tc := range map[string]struct {
		module *module
		text   string
		change func(*world)
		hides  bool
		want   string
		asked  int
	}{
		"a lead's":              {module: lead(), want: "route lead-1", asked: 1},
		"the conversation's":    {module: &module{outcome: modapi.OwnerMessageMain}, want: "main ", asked: 1},
		"a question":            {module: &module{outcome: modapi.OwnerMessageAnswer}, want: "answer ", asked: 1},
		"a correction":          {module: &module{outcome: modapi.OwnerMessageSteer}, want: "steer ", asked: 1},
		"two requests":          {module: &module{outcome: modapi.OwnerMessageLeadTo, then: modapi.OwnerMessageThen{At: 5, Outcome: modapi.OwnerMessageMain}}, want: "main ", asked: 1},
		"a late decision":       {module: &module{outcome: modapi.OwnerMessageLeadTo, routing: time.Minute}, want: "main ", asked: 1},
		"a lead it may not see": {module: lead(), hides: true, want: "main "},
		"too long for a lead":   {module: lead(), text: strings.Repeat("word ", 500), want: "main "},
		"nothing":               {module: lead(), text: " \n", want: "main "},
		"an idle conversation":  {module: lead(), want: "main ", change: func(w *world) { w.works = false }},
		"no module":             {module: lead(), want: "main ", change: func(w *world) { w.lane.router = nil }},
		"a full lane": {module: lead(), want: "main ", change: func(w *world) {
			for range parallel {
				w.lane.line.enter("ask\x00main")
			}
		}},
		"typed messages being decided about": {module: lead(), want: "route lead-1", asked: 1, change: func(w *world) {
			for range parallel {
				w.lane.line.enter("main")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st := newStore()
				w := newWorld(st, tc.module, map[string]assistantwire.FrontLaneAnswer{})
				if tc.change != nil {
					tc.change(w)
				}
				if tc.text == "" {
					tc.text = "Move the button up"
				}
				start := time.Now()
				outcome, to := w.lane.Ask(t.Context(), "main", tc.text, func(wireids.ConversationID) bool { return !tc.hides })
				if got := outcome + " " + string(to); got != tc.want || tc.module.asked != tc.asked || time.Since(start) > decideWithin {
					t.Errorf("says %q after %s, asking %d times; want %q and %d", got, time.Since(start), tc.module.asked, tc.want, tc.asked)
				}
				if len(st.rows) > 0 || len(w.shown) > 0 || len(w.desk.got) > 0 {
					t.Errorf("a question did something: %v %v %v", st.rows, w.shown, w.desk.got)
				}
			})
		})
	}
}

// What was handed over a moment ago tells where "make it bigger" belongs, in a call as in the chat.
func TestAskReadsWhatWentBefore(t *testing.T) {
	m, st := &module{outcome: modapi.OwnerMessageLeadTo}, newStore()
	st.rows = append(st.rows, db.FrontLaneClaim{Conversation: "main", ClientMsgID: "m1", Claim: db.FrontLaneLead, Lead: "lead-1", Said: "Move the button up", At: time.Now()})
	newWorld(st, m, nil).lane.Ask(t.Context(), "main", "Make it bigger", func(wireids.ConversationID) bool { return true })
	if e := m.routed[0].Earlier; len(e) != 1 || e[0].Said != "Move the button up" || e[0].Lead != "lead-1" {
		t.Errorf("the router is told %+v", e)
	}
}

func TestRouteFrontLane(t *testing.T) {
	for name, tc := range map[string]struct {
		of, role, body string
		hidden         string
		want           string
		code           int
	}{
		"the owner's app":                      {of: "main", body: `{"text":"Move the button up"}`, want: `{"outcome":"route","lead":"lead-1","machine_id":"at-lead-1"}`, code: http.StatusOK},
		"an extension":                         {of: "main", role: "extension", body: `{"text":"Move the button up"}`, want: `{"outcome":"route","lead":"lead-1","machine_id":"at-lead-1"}`, code: http.StatusOK},
		"a lead hidden from extensions":        {of: "main", role: "extension", hidden: "lead-1", body: `{"text":"Move the button up"}`, want: `{"outcome":"main"}`, code: http.StatusOK},
		"a conversation hidden from them":      {of: "main", role: "extension", hidden: "main", body: `{"text":"Move the button up"}`, want: `{"outcome":"main"}`, code: http.StatusOK},
		"a conversation without a front lane":  {of: "other", body: `{"text":"Move the button up"}`, want: `{"outcome":"main"}`, code: http.StatusOK},
		"a body that is no question":           {of: "main", body: `[`, code: http.StatusBadRequest},
		"more words than anybody says at once": {of: "main", body: `{"text":"` + strings.Repeat("a", questionMost) + `"}`, code: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(newStore(), &module{outcome: modapi.OwnerMessageLeadTo}, nil)
			mux := http.NewServeMux()
			RegisterRoutes(func(pattern string, h http.HandlerFunc) { mux.HandleFunc(pattern, h) },
				func(_ context.Context, c string) bool { return c == tc.hidden },
				func(_ context.Context, c string) string { return "at-" + c },
				func(_ context.Context, machine, c string, always bool) (Lane, bool) {
					if always || machine != "at-"+c {
						t.Errorf("asked for the lane of %s on %s, always: %v", c, machine, always)
					}
					return w.lane, c == "main"
				})
			rec, req := httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+tc.of+"/front-lane", strings.NewReader(tc.body))
			req.Header.Set(assistantwire.RoleHeader, tc.role)
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.code || tc.want != "" && strings.TrimSpace(rec.Body.String()) != tc.want {
				t.Errorf("%d %s, want %d %s", rec.Code, rec.Body, tc.code, tc.want)
			}
		})
	}
}
