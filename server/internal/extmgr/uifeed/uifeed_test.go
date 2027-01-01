package uifeed_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/extmgr/uifeed"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestAnswer(t *testing.T) {
	export := uifeed.Export[string](func(_ context.Context, places []string, overview bool) ([]string, *extwire.OverviewLayout) {
		if !overview {
			return places[:1], nil
		}
		return places[:1], &extwire.OverviewLayout{Items: []extwire.OverviewItem{{Section: "tokens", Hidden: true}}}
	})
	shape := func(_ *http.Request, places []string) any { return places }
	const layout = `{"overview":{"phone":false,"items":[{"section":"tokens","hidden":true}]},"ui":["a"]}`
	for _, c := range []struct {
		name, query string
		export      uifeed.Export[string]
		owner       bool
		want        string
	}{
		{"not asked", "", export, true, `{"ui":["a"]}`},
		{"asked", "?overview=1", export, true, layout},
		{"an extension's token", "?overview=1", export, false, `{"ui":["a"]}`},
		{"nothing set", "?overview=1", nil, true, `{"ui":["a","b"]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/-/ui"+c.query, nil)
			got, err := json.Marshal(c.export.Answer(r, []string{"a", "b"}, c.owner, shape))
			if err != nil || string(got) != c.want {
				t.Fatalf("got %s (%v), want %s", got, err, c.want)
			}
		})
	}
}
