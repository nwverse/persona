package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type auditTransport func(*http.Request) *http.Response

func (f auditTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func auditResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func auditResponsePage(body string, page, total int) *http.Response {
	response := auditResponse(http.StatusOK, body)
	h := response.Header
	h.Set("X-Page", strconv.Itoa(page))
	h.Set("X-Total-Count", strconv.Itoa(total))
	h.Set("X-Per-Page", strconv.Itoa(auditPageSize))
	h.Set("X-Total-Pages", strconv.Itoa((total+auditPageSize-1)/auditPageSize))
	return response
}

const (
	auditAccount = `{"id":7,"timezone":"UTC","username":"Private name"}`
	timerJSON    = `[{"id":80,"user":7,"begin":"2028-02-28T18:30:00Z","end":null,"duration":0}]`
	stoppedJSON  = `[{"id":81,"user":7,"begin":"2028-03-01T00:30:00Z","end":"2028-03-01T01:30:00Z","duration":3000,"description":"Private message","rate":87716,"project":9},
        {"id":82,"user":7,"begin":"2028-02-29T23:00:00+0000","end":"2028-03-01T03:00:00+0200","duration":7200,"description":"Private note"}]`
	reviewArgs = `{"from":"2028-03-01","through":"2028-03-01"}`
)

func auditFixture(t *testing.T, respond auditTransport) (*app, *client) {
	t.Helper()
	c := newClient("https://kimai.example.com", testToken)
	c.http.Transport = auditTransport(func(r *http.Request) *http.Response {
		if r.Method != "GET" || r.URL.Host != "kimai.example.com" || r.Header.Get("Authorization") != "Bearer "+testToken ||
			r.URL.Query().Has("user") || r.URL.Query().Has("users") || strings.Contains(r.URL.String(), testToken) {
			t.Fatal("unexpected API call")
		}
		if r.URL.Path != "/api/users/me" && r.URL.Path != "/api/timesheets" {
			t.Fatal("unexpected path", r.URL.Path)
		}
		return respond(r)
	})
	a := newApp()
	a.install(c, nil, nil)
	return a, c
}

func TestTimeReviewUsesCurrentAccountAndRechecksClippedEntries(t *testing.T) {
	var calls []string
	a, c := auditFixture(t, func(r *http.Request) *http.Response {
		if r.URL.Path == "/api/users/me" {
			if r.URL.RawQuery != "" {
				t.Fatal(r.URL)
			}
			calls = append(calls, "me")
			return auditResponse(200, auditAccount)
		}
		q := r.URL.Query()
		want := url.Values{"end": {"2028-03-02T00:00:00"}, "full": {"false"}, "active": {"0"}, "size": {"50"}, "page": {"1"}, "orderBy": {"end"}, "order": {"DESC"}}
		if q.Get("active") == "1" {
			want.Set("orderBy", "begin")
			want.Set("active", "1")
		}
		if !reflect.DeepEqual(q, want) {
			t.Fatal(q, want)
		}
		calls = append(calls, q.Get("active"))
		if q.Get("active") == "1" {
			return auditResponsePage(timerJSON, 1, 1)
		}
		return auditResponsePage(stoppedJSON, 1, 2)
	})
	now := auditAt(t, "2028-03-01T12:00:00Z")
	text, err := a.reviewTime(t.Context(), c, []byte(reviewArgs), now)
	var got auditPage
	if err != nil || json.Unmarshal([]byte(text), &got) != nil || got.Section != "days" || len(got.Revision) != 64 ||
		!slices.Equal(calls, []string{"me", "1", "0", "1", "0", "me"}) || got.CarryIn != 2 || got.Totals.Entries != 3 ||
		got.Totals.Covered != 43200 || got.Totals.Elapsed != 50400 || got.Totals.Concurrent != 5400 || got.Totals.Peak != 3 ||
		got.Saved.Compared != 1 || got.Saved.Delta != -600 || len(got.Entries) != 0 || len(got.Overlaps) != 0 {
		t.Fatal(err, text, calls)
	}
	for _, secret := range []string{"Private", testToken, c.base, `"id"`, `"entry_ids"`, "description", "rate", "project"} {
		if strings.Contains(text, secret) {
			t.Fatal("day report contains sensitive content", secret)
		}
	}
	pinned := auditArgs{From: got.From, Through: got.Through, Section: "overlaps", AsOf: got.AsOf.Format(time.RFC3339), Revision: got.Revision}
	args, _ := json.Marshal(pinned)
	details, err := a.reviewTime(t.Context(), c, args, now.Add(10*time.Minute))
	var overlaps auditPage
	if err != nil || json.Unmarshal([]byte(details), &overlaps) != nil || overlaps.Revision != got.Revision || overlaps.Totals != got.Totals ||
		len(overlaps.Overlaps) != 3 || len(overlaps.Days) != 0 || !slices.Equal(overlaps.Overlaps[1].IDs, []int64{80, 81, 82}) {
		t.Fatal(details, err)
	}
	if a.status()["state"] != "ok" || a.status()["last_sync"] == nil {
		t.Fatal(a.status())
	}
}

func TestReviewDoesNotSkipAStoppedRecordThatStartedEarlier(t *testing.T) {
	for _, mode := range []string{"carry", "boundary", "stale_count", "wrong_page", "reordered", "duplicate", "too_many"} {
		t.Run(mode, func(t *testing.T) {
			requested := 0
			origin := auditAt(t, "2028-03-01T04:00:00Z")
			a, c := auditFixture(t, func(r *http.Request) *http.Response {
				requested++
				if r.URL.Query().Get("page") != strconv.Itoa(requested) {
					t.Fatal(r.URL, requested)
				}
				count := 51
				start, stop := (requested-1)*50, requested*50
				if mode == "too_many" {
					count = 301
				}
				if requested == 2 && mode == "stale_count" {
					count = 52
				}
				var items []map[string]any
				for j := start; j < min(stop, count); j++ {
					end := origin.Add(-time.Duration(j) * time.Second)
					id := j + 1
					if j == 50 && mode == "duplicate" {
						id = 5
					}
					if j == 49 && mode == "boundary" {
						end = origin.Add(-4 * time.Hour)
					}
					if j == 50 && mode == "reordered" {
						end = origin.Add(time.Minute)
					}
					items = append(items, map[string]any{"id": id, "user": 7, "begin": "2028-02-28T23:00:00Z", "end": end.Format(time.RFC3339)})
				}
				raw, _ := json.Marshal(items)
				page := requested
				if mode == "wrong_page" {
					page = 2
				}
				return auditResponsePage(string(raw), page, count)
			})
			span, err := newAuditSpan("UTC", "2028-03-01", "2028-03-01", origin.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			reader := auditReader{client: c, owner: a}
			entries, err := reader.auditScan(t.Context(), span, 7, false)
			switch mode {
			case "carry":
				if err != nil || requested != 2 || len(entries) != 51 || entries[50].id != 51 {
					t.Fatal(entries, requested, err)
				}
			case "boundary":
				if err != nil || requested != 1 || len(entries) != 49 {
					t.Fatal(entries, requested, err)
				}
			case "too_many":
				if !errors.Is(err, errAuditLimit) || requested != 6 || len(entries) != 0 {
					t.Fatal(requested, err)
				}
			default:
				if err == nil || len(entries) != 0 {
					t.Fatal(entries, err)
				}
			}
		})
	}
}

func TestTimeReviewRejectsMissingHeadersAndMixedRecords(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing_owner", strings.Replace(stoppedJSON, `"user":7,`, "", 1)},
		{"wrong_owner", strings.Replace(stoppedJSON, `"user":7`, `"user":4`, 1)},
		{"repeated_owner", strings.Replace(stoppedJSON, `"user":7`, `"user":5,"user":7`, 1)},
		{"case_alias", strings.Replace(stoppedJSON, `"user":7`, `"User":7`, 1)},
		{"end_before_start", strings.Replace(stoppedJSON, "01:30:00", "00:20:00", 1)},
		{"unusable_duration", strings.Replace(stoppedJSON, "3000", "-10", 1)},
		{"positive_without_elapsed", strings.Replace(stoppedJSON, "01:30:00", "00:30:00", 1)},
		{"offset", strings.Replace(stoppedJSON, "00:30:00Z", "00:30:00+00:60", 1)},
		{"missing_end", strings.Replace(stoppedJSON, `"end":"2028-03-01T01:30:00Z"`, `"end":null`, 1)},
		{"no_id", strings.Replace(stoppedJSON, `"id":81,`, "", 1)},
		{"missing_headers", stoppedJSON}, {"duplicate_header", stoppedJSON}, {"truncated", stoppedJSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, c := auditFixture(t, func(r *http.Request) *http.Response {
				if r.URL.Path == "/api/users/me" {
					return auditResponse(200, auditAccount)
				}
				if r.URL.Query().Get("active") == "1" {
					return auditResponsePage("[]", 1, 0)
				}
				resp := auditResponsePage(tc.body, 1, 2)
				switch tc.name {
				case "missing_headers":
					resp.Header.Del("X-Page")
				case "duplicate_header":
					resp.Header.Add("X-Page", "1")
				case "truncated":
					resp.Header.Set("X-Total-Count", "3")
				}
				return resp
			})
			text, err := a.reviewTime(t.Context(), c, []byte(reviewArgs), auditAt(t, "2028-03-01T12:00:00Z"))
			if err == nil || text != "" || strings.Contains(err.Error(), "Private") || a.status()["state"] != "error" {
				t.Fatal(text, err, a.status())
			}
		})
	}
}

func TestTimeReviewHandlesChangesAtEveryRequestBoundary(t *testing.T) {
	for _, mode := range []string{"account", "timezone", "timer", "entry", "both", "replaced", "canceled", "rate_limit", "denied"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var a *app
			calls := 0
			appUnderTest, c := auditFixture(t, func(r *http.Request) *http.Response {
				calls++
				if calls == 2 && mode == "replaced" {
					a.install(newClient("", ""), nil, nil)
				}
				if calls == 3 && mode == "canceled" {
					cancel()
				}
				if calls == 5 && mode == "rate_limit" {
					return auditResponse(429, "private response")
				}
				if calls == 5 && mode == "denied" {
					return auditResponse(403, "private response")
				}
				if r.URL.Path == "/api/users/me" {
					if calls > 1 && mode == "account" {
						return auditResponse(200, `{"id":10,"timezone":"UTC"}`)
					}
					if calls > 1 && mode == "timezone" {
						return auditResponse(200, `{"id":7,"timezone":"Europe/Paris"}`)
					}
					return auditResponse(200, auditAccount)
				}
				if r.URL.Query().Get("active") == "1" {
					if mode == "timer" && calls > 2 {
						return auditResponsePage("[]", 1, 0)
					}
					return auditResponsePage(timerJSON, 1, 1)
				}
				body := stoppedJSON
				if mode == "entry" && calls > 3 {
					body = strings.Replace(body, "23:00:00", "23:10:00", 1)
				}
				if mode == "both" {
					body = strings.Replace(body, `"id":82`, `"id":80`, 1)
				}
				return auditResponsePage(body, 1, 2)
			})
			a = appUnderTest
			text, err := a.reviewTime(ctx, c, []byte(reviewArgs), auditAt(t, "2028-03-01T12:00:00Z"))
			if text != "" || err == nil || strings.Contains(err.Error(), "private response") || a.status()["last_sync"] != nil {
				t.Fatal(mode, err, text, a.status())
			}
			switch mode {
			case "replaced":
				if calls != 2 || a.status()["state"] != "not_configured" {
					t.Fatal(calls, a.status())
				}
			case "canceled":
				if calls != 3 || !errors.Is(err, context.Canceled) {
					t.Fatal(calls, err)
				}
			case "rate_limit":
				if a.status()["state"] != "rate_limited" {
					t.Fatal(a.status())
				}
			case "denied":
				if a.status()["state"] != "not_signed_in" {
					t.Fatal(a.status())
				}
			}
		})
	}
}

func TestReviewIsListedReadOnlyAndUsesLocalizedValidation(t *testing.T) {
	a, c := auditFixture(t, func(r *http.Request) *http.Response {
		if r.URL.Path == "/api/users/me" {
			return auditResponse(200, auditAccount)
		}
		return auditResponsePage("[]", 1, 0)
	})
	for _, name := range []string{"tools.list", "actions.list"} {
		result, err := a.connector(t.Context(), name, []byte("{}"))
		if err != nil {
			t.Fatal(err)
		}
		options := result.(map[string]any)["tools"].([]tool)
		if slices.ContainsFunc(options, func(x tool) bool { return x.Name == auditTool }) != (name == "tools.list") {
			t.Fatal(name)
		}
	}
	if _, err := describeAction(auditTool, []byte(reviewArgs)); err == nil {
		t.Fatal("read became a write")
	}
	raw := fmt.Sprintf(`{"name":%q,"args":{"from":"2020-01-01","through":"2020-01-01"}}`, auditTool)
	result, err := a.connector(t.Context(), "tools.call", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	var page auditPage
	if json.Unmarshal([]byte(result.(map[string]any)["text"].(string)), &page) != nil || page.Section != "days" || len(page.Days) != 1 ||
		page.Totals.Entries != 0 || page.Days[0].Window != 86400 {
		t.Fatal(result)
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		c.locale = locale
		if text, err := a.callTool(t.Context(), auditTool, []byte(`{"user":"all"}`)); err == nil || err.Error() != textsFor(locale).reviewRange || text != "" {
			t.Fatal(locale, text, err)
		}
	}
}
