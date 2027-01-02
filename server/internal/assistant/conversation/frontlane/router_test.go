package frontlane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

var leads = []modapi.OwnerMessageLead{{ID: "lead-site", Title: "Website"}, {ID: "lead-trip", Title: "旅行"}, {ID: "lead-a", Title: "Twin"}, {ID: "lead-b", Title: "twin"}}

// says is a model that answers reply, and keeps what it read.
func says(reply string, read *string) func(context.Context, string, string, any) error {
	return func(_ context.Context, _, input string, out any) error {
		if read != nil {
			*read = input
		}
		return json.Unmarshal([]byte(reply), out)
	}
}

func TestRoute(t *testing.T) {
	failing := func(context.Context, string, string, any) error { return errors.New("no provider") }
	for name, tc := range map[string]struct {
		text string
		ask  func(context.Context, string, string, any) error
		want modapi.OwnerMessageRoute
	}{
		"an answer":                      {"How far is the site?", says(`{"outcome":"answer"}`, nil), modapi.OwnerMessageRoute{Outcome: "answer", By: "model"}},
		"a lead":                         {"Move the button", says(`{"outcome":"route","lead":" lead-site "}`, nil), modapi.OwnerMessageRoute{Outcome: "route", Lead: "lead-site", By: "model"}},
		"steering names no lead":         {"Stop that", says(`{"outcome":"steer","lead":"lead-site"}`, nil), modapi.OwnerMessageRoute{Outcome: "steer", By: "model"}},
		"the model is not sure":          {"Hm", says(`{"outcome":"main"}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "model"}},
		"a lead that does not exist":     {"Move the button", says(`{"outcome":"route","lead":"lead-x"}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "invalid"}},
		"a route without a lead":         {"Move the button", says(`{"outcome":"route"}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "invalid"}},
		"an outcome that does not exist": {"Move the button", says(`{"outcome":"delete"}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "invalid"}},
		"two requests": {"Move the button, and book the dentist", says(`{"outcome":"route","lead":"lead-site","then":{"from":" and book the","outcome":"main"}}`, nil),
			modapi.OwnerMessageRoute{Outcome: "route", Lead: "lead-site", By: "model", Then: modapi.OwnerMessageThen{At: 17, Outcome: "main"}}},
		"two requests, in other words":               {"Move the button, and book the dentist", says(`{"outcome":"route","lead":"lead-site","then":{"from":"Book a dentist","outcome":"main"}}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "invalid"}},
		"two requests, cut where it starts":          {" Move the button", says(`{"outcome":"route","lead":"lead-site","then":{"from":"Move","outcome":"main"}}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "invalid"}},
		"two requests, cut at words that come twice": {"Move it and then move it and go", says(`{"outcome":"route","lead":"lead-site","then":{"from":"it and","outcome":"main"}}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "invalid"}},
		"two requests, the second for nobody":        {"Move the button, book it", says(`{"outcome":"route","lead":"lead-site","then":{"from":"book","outcome":"route","lead":"lead-x"}}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "invalid"}},
		"no answer":                                  {"Move the button", failing, modapi.OwnerMessageRoute{Outcome: "main", By: "error"}},
		"no words":                                   {" \n", failing, modapi.OwnerMessageRoute{Outcome: "main", By: "no_text"}},
		"a lead by name asks no model":               {"website: move the button", failing, modapi.OwnerMessageRoute{Outcome: "route", Lead: "lead-site", By: "named"}},
		"a full-width colon":                         {"旅行：改到周五", failing, modapi.OwnerMessageRoute{Outcome: "route", Lead: "lead-trip", By: "named"}},
		"two leads of one name":                      {"Twin: go on", says(`{"outcome":"main"}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "model"}},
		"a name with nothing after it":               {"Website:", says(`{"outcome":"main"}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "model"}},
		"a name inside a sentence":                   {"Is the Website: page done?", says(`{"outcome":"answer"}`, nil), modapi.OwnerMessageRoute{Outcome: "answer", By: "model"}},
		"a colon after the first line end":           {"Website\nnote: x", says(`{"outcome":"main"}`, nil), modapi.OwnerMessageRoute{Outcome: "main", By: "model"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Route(t.Context(), modapi.OwnerMessage{Text: tc.text, Leads: leads, Ask: tc.ask}); got != tc.want {
				t.Errorf("%+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRouteLateModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		ask := func(ctx context.Context, _, _ string, _ any) error {
			<-ctx.Done()
			return errors.New("the connection was closed")
		}
		if got, want := Route(ctx, modapi.OwnerMessage{Text: "Hi", Ask: ask}), (modapi.OwnerMessageRoute{Outcome: "main", By: "timeout"}); got != want {
			t.Errorf("%+v, want %+v", got, want)
		}
	})
}

func TestRouteReadsALimitedMessage(t *testing.T) {
	var read string
	Route(t.Context(), modapi.OwnerMessage{Text: strings.Repeat("字", 5000), Doing: strings.Repeat("作", 5000), Ask: says(`{"outcome":"main"}`, &read)})
	if words, doing := strings.Count(read, "字"), strings.Count(read, "作"); words != messageMost || doing != doingMost {
		t.Errorf("the model read %d and %d characters", words, doing)
	}
}
