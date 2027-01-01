package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/organize"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func inboxCall(t *testing.T, h http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(feedwindow.Header, feedwindow.Feature)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// historyIDs walks GET /api/v1/inbox/done page by page (query: limit, sources…) and returns the ids in the order
// listed, and how many pages it took.
func historyIDs(t *testing.T, h http.Handler, query string) ([]string, int) {
	t.Helper()
	var ids []string
	cursor := ""
	for pages := 1; pages <= 50; pages++ {
		code, out := inboxCall(t, h, "GET", "/api/v1/inbox/done?"+query+cursor, "")
		if code != http.StatusOK {
			t.Fatalf("page %d: %d %v", pages, code, out)
		}
		items, _ := out["items"].([]any)
		for _, it := range items {
			m := it.(map[string]any)
			if _, has := m["context"]; has {
				t.Fatalf("a history item carries its context: %v", m)
			}
			ids = append(ids, m["id"].(string))
		}
		next, _ := out["next"].(map[string]any)
		if next == nil {
			return ids, pages
		}
		cursor = "&before=" + url.QueryEscape(next["before"].(string)) + "&before_id=" + url.QueryEscape(next["before_id"].(string))
	}
	t.Fatalf("no end to the history: %v", ids)
	return nil, 0
}

// Without a database there is no history to read or bring back: a done item memory forgot is gone.
func TestInboxHistoryItemWithoutADatabase(t *testing.T) {
	s := assistant.New(assistant.Options{Hub: testHub{}})
	if code, out := inboxCall(t, s, "GET", "/api/v1/inbox", ""); code != http.StatusOK {
		t.Fatalf("inbox not ready: %d %v", code, out)
	}
	if code, _ := inboxCall(t, s, "GET", "/api/v1/inbox/mail:gone", ""); code != http.StatusNotFound {
		t.Fatalf("detail: %d", code)
	}
	if code, _ := inboxCall(t, s, "POST", "/api/v1/inbox/mail:gone/done", `{"done":false}`); code != http.StatusNotFound {
		t.Fatalf("reopen: %d", code)
	}
}

// doneDaysOf reads GET /api/v1/inbox/done/days?query as "day:count" newest first, checking the zone it names.
func doneDaysOf(t *testing.T, h http.Handler, query string) string {
	t.Helper()
	code, out := inboxCall(t, h, "GET", "/api/v1/inbox/done/days?"+query, "")
	if code != http.StatusOK {
		t.Fatalf("%s: %d %v", query, code, out)
	}
	if tz, _ := url.ParseQuery(query); out["tz"] != tz.Get("tz") {
		t.Fatalf("%s: tz %v", query, out["tz"])
	}
	days, ok := out["days"].([]any)
	if !ok {
		t.Fatalf("%s: no days array: %v", query, out)
	}
	var got []string
	for _, d := range days {
		m := d.(map[string]any)
		got = append(got, fmt.Sprintf("%s:%v", m["day"], m["count"]))
	}
	return strings.Join(got, ",")
}

// doneDaysItems are done items around one UTC midnight (base, ten days back) and the days they fall on: in UTC and in
// a zone 8 hours ahead an item done at 17:00 UTC is on different days, and the connector's only counts with sources=all.
func doneDaysItems(base time.Time) []*record.InboxItem {
	at := func(h float64) *time.Time { t := base.Add(time.Duration(h * float64(time.Hour))); return &t }
	return []*record.InboxItem{
		{ID: "mail:a", Source: "mail", Kind: record.KindMail, UpdatedAt: *at(15), DoneAt: at(15)},
		{ID: "mail:b", Source: "mail", Kind: record.KindMail, UpdatedAt: *at(17), DoneAt: at(17)},
		{ID: "mail:c", Source: "mail", Kind: record.KindMail, UpdatedAt: *at(-14), DoneAt: at(-14)},
		{ID: "github:1", Source: "github", UpdatedAt: *at(16.5), DoneAt: at(16.5), Connector: &assistant.InboxConnector{Thread: "t"}},
		{ID: "mail:open", Source: "mail", Kind: record.KindMail, UpdatedAt: *at(18)},
	}
}

// checkDoneDays checks the counts of doneDaysItems in UTC and in Asia/Shanghai, with and without the connectors.
func checkDoneDays(t *testing.T, h http.Handler, base time.Time) {
	t.Helper()
	day := func(n int) string { return base.AddDate(0, 0, n).Format(time.DateOnly) }
	for query, want := range map[string]string{
		"tz=UTC":                         day(0) + ":2," + day(-1) + ":1",
		"tz=UTC&sources=all":             day(0) + ":3," + day(-1) + ":1",
		"tz=Asia%2FShanghai":             day(1) + ":1," + day(0) + ":1," + day(-1) + ":1",
		"tz=Asia%2FShanghai&sources=all": day(1) + ":2," + day(0) + ":1," + day(-1) + ":1",
	} {
		if got := doneDaysOf(t, h, query); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}

// The history's days count the stored done items per calendar day in the zone asked for (#2967), past what memory
// holds; a jump to a day is GET /api/v1/inbox/done?before=<its end>, which lists the items done before that moment.
func TestInboxDoneDays(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -10)
	for _, it := range doneDaysItems(base) {
		raw, _ := json.Marshal(it)
		if err := st.PutInboxItem(ctx, it.ID, raw, it.UpdatedAt, it.DoneAt); err != nil {
			t.Fatal(err)
		}
	}
	mux := newService(st)
	if code, out := inboxCall(t, mux, "GET", "/api/v1/inbox", ""); code != http.StatusOK {
		t.Fatalf("inbox not ready: %d %v", code, out)
	}
	checkDoneDays(t, mux, base)

	// No before_id: the items done before the moment, not at it (mail:b is done at 17:00).
	end := url.QueryEscape(base.Add(17 * time.Hour).Format(time.RFC3339))
	if got, _ := historyIDs(t, mux, "before="+end); strings.Join(got, ",") != "mail:a,mail:c" {
		t.Errorf("before 17:00: %v", got)
	}
	if got, _ := historyIDs(t, mux, "sources=all&before="+end); strings.Join(got, ",") != "github:1,mail:a,mail:c" {
		t.Errorf("before 17:00 with the connectors: %v", got)
	}
}

// The zone is required and must be a name the hub knows: not the machine's ("Local"), not empty (UTC by LoadLocation's
// rule), not an offset.
func TestInboxDoneDaysZone(t *testing.T) {
	s := assistant.New(assistant.Options{Hub: testHub{}})
	if code, out := inboxCall(t, s, "GET", "/api/v1/inbox", ""); code != http.StatusOK {
		t.Fatalf("inbox not ready: %d %v", code, out)
	}
	for _, query := range []string{"", "tz=", "tz=Local", "tz=Mars%2FOlympus_Mons", "tz=%2B08:00", "tz=" + strings.Repeat("A", 65)} {
		if code, out := inboxCall(t, s, "GET", "/api/v1/inbox/done/days?"+query, ""); code != http.StatusBadRequest || out["error"] == nil {
			t.Fatalf("%q: %d %v, want 400", query, code, out)
		}
	}
	if got := doneDaysOf(t, s, "tz=Europe%2FBerlin"); got != "" {
		t.Fatalf("no done items: %q", got)
	}
}

// memoryHistory exercises the real ledger and the history handlers without a row store.
// The only other reads these unlinked items need are empty task associations.
type memoryHistory struct {
	organize.Host
	ledger.Flows
	ledger.After
	book *ledger.Book
	*http.ServeMux
}

func (*memoryHistory) Store() platform.Store           { return nil }
func (*memoryHistory) Logf(string, ...any)             {}
func (*memoryHistory) Lang() i18n.Lang                 { return i18n.ZhHans }
func (*memoryHistory) Now() time.Time                  { return time.Now() }
func (*memoryHistory) Handoffs(context.Context)        {}
func (*memoryHistory) LoadBeside(context.Context) bool { return true }
func (*memoryHistory) ItemsLoaded(context.Context)     {}
func (m *memoryHistory) Counter() ledger.Counter       { return m }
func (*memoryHistory) Resume(context.Context)          {}
func (*memoryHistory) Tell()                           {}
func (*memoryHistory) LinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error) {
	return nil
}
func (*memoryHistory) TaskSummaries(context.Context, map[string]bool, map[string]bool) (inboxview.TaskBatch, error) {
	return inboxview.TaskBatch{}, nil
}

func historyInMemory(t *testing.T) *memoryHistory {
	t.Helper()
	m := &memoryHistory{ServeMux: http.NewServeMux()}
	m.book = ledger.New(m, m, m, nil, nil, nil, nil)
	gate := inboxcontext.NewVisGate(func(w http.ResponseWriter, r *http.Request) bool {
		if err := m.book.Ready(r.Context()); err != nil {
			t.Fatal(err)
		}
		return true
	}, nil, nil, nil, nil, ledger.ErrNoItem)
	organize.New(m.book, m, gate, nil).RegisterHistory(func(pattern string, handler http.HandlerFunc) { m.HandleFunc(pattern, handler) })
	return m
}

// Without a database the history is the done items memory holds, in the same order and pages.
func TestInboxHistoryFromMemory(t *testing.T) {
	s := historyInMemory(t)
	look := ledgertest.Look(s.book)
	if s.Store() != nil {
		t.Fatal("the test service has an inbox store")
	}
	ctx := context.Background()
	if err := s.book.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tie, newer := now.Add(-time.Hour), now.Add(-time.Minute)
	look.Hold()
	for _, id := range []string{"mail:a", "mail:c", "mail:b", "mail:d"} {
		look.Items()[id] = &record.InboxItem{ID: id, Source: "mail", Kind: record.KindMail, UpdatedAt: tie, DoneAt: &tie}
	}
	look.Items()["mail:new"] = &record.InboxItem{ID: "mail:new", Source: "mail", Kind: record.KindMail, UpdatedAt: newer, DoneAt: &newer}
	look.Items()["mail:open"] = &record.InboxItem{ID: "mail:open", Source: "mail", Kind: record.KindMail, UpdatedAt: now}
	look.Items()["github:1"] = &record.InboxItem{ID: "github:1", Source: "github", UpdatedAt: now, DoneAt: &now, Connector: &assistant.InboxConnector{Thread: "t"}}
	look.Release()
	got, pages := historyIDs(t, s, "limit=2")
	if want := "mail:new,mail:d,mail:c,mail:b,mail:a"; strings.Join(got, ",") != want || pages != 3 {
		t.Fatalf("history in %d pages: %v, want %s in 3", pages, got, want)
	}
	if got, _ := historyIDs(t, s, "sources=all"); strings.Join(got, ",") != "github:1,mail:new,mail:d,mail:c,mail:b,mail:a" {
		t.Fatalf("history with the connectors: %v", got)
	}
}

// A page holds 50 items unless the request says (1 to 200); a bad limit or cursor is 400.
func TestInboxHistoryLimits(t *testing.T) {
	s := historyInMemory(t)
	look := ledgertest.Look(s.book)
	ctx := context.Background()
	if err := s.book.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	look.Hold()
	for i := range 200 + 10 {
		id := fmt.Sprintf("mail:%03d", i)
		look.Items()[id] = &record.InboxItem{ID: id, Source: "mail", Kind: record.KindMail, UpdatedAt: now, DoneAt: &now}
	}
	look.Release()
	for query, want := range map[string]int{"": 50, "limit=1": 1, "limit=200": 200} {
		code, out := inboxCall(t, s, "GET", "/api/v1/inbox/done?"+query, "")
		if items, _ := out["items"].([]any); code != http.StatusOK || len(items) != want || out["next"] == nil {
			t.Fatalf("%q: %d, %d items, next %v; want %d and a next", query, code, len(items), out["next"], want)
		}
	}
	for _, query := range []string{"limit=0", "limit=-1", "limit=201", "limit=x", "before=yesterday", "before_id=mail:001",
		"before=2026-11-09"} {
		if code, out := inboxCall(t, s, "GET", "/api/v1/inbox/done?"+query, ""); code != http.StatusBadRequest || out["error"] == nil {
			t.Fatalf("%q: %d %v, want 400", query, code, out)
		}
	}
	// A cursor with an offset reads as the same instant.
	at := now.In(time.FixedZone("UTC+8", 8*3600)).Format(time.RFC3339Nano)
	code, out := inboxCall(t, s, "GET", "/api/v1/inbox/done?limit=200&before="+url.QueryEscape(at)+"&before_id=mail:100", "")
	if items, _ := out["items"].([]any); code != http.StatusOK || len(items) != 100 || out["next"] != nil {
		t.Fatalf("before mail:100: %d, %d items, next %v", code, len(items), out["next"])
	}
}

// Without a database the days count the done items memory holds, the same way.
func TestInboxDoneDaysFromMemory(t *testing.T) {
	s := historyInMemory(t)
	look := ledgertest.Look(s.book)
	if err := s.book.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -3)
	look.Hold()
	for _, it := range doneDaysItems(base) {
		look.Items()[it.ID] = it
	}
	look.Release()
	checkDoneDays(t, s, base)
	look.Hold()
	clear(look.Items())
	look.Release()
	if got := doneDaysOf(t, s, "tz=UTC"); got != "" {
		t.Fatalf("no done items: %q", got)
	}
}
