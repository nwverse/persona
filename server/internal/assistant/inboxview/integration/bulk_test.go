package integration_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestInboxBulkDoneBadRequests(t *testing.T) {
	mux := assistant.New(assistant.Options{Hub: testHub{}})
	if code, _ := inboxCall(t, mux, "POST", "/api/v1/inbox/done", `{"items":[{"id":"a"}]}`); code != 400 {
		t.Fatalf("no done: %d", code)
	}
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/done", `{"done":true,"items":[]}`); code != 200 || len(out["changed"].([]any)) != 0 {
		t.Fatalf("nothing to do: %d %v", code, out)
	}
}

func TestInboxBulkBadRequests(t *testing.T) {
	mux := assistant.New(assistant.Options{Hub: testHub{}})
	for _, body := range []string{
		`{"ids":["a"]}`, // no action
		`{"action":"archive","ids":["a"]}`,
		`{"action":"done"}`, // neither ids nor a filter
		`{"action":"done","ids":["a"],"filter":{}}`,
		`{"action":"done","filter":{}}`,                                  // no as_of
		`{"action":"reopen","filter":{},"as_of":"2026-11-05T10:00:00Z"}`, // reopen takes ids
		`{"action":"done","filter":{"tier":"urgent"},"as_of":"2026-11-05T10:00:00Z"}`,
		`not json`,
	} {
		if code, _ := inboxCall(t, mux, "POST", "/api/v1/inbox/bulk", body); code != 400 {
			t.Errorf("%s: %d, want 400", body, code)
		}
	}
}

func bulkMail(id string) record.InboxItem {
	return record.InboxItem{ID: id, Source: "mail", Kind: "mail", Title: "示例订单", UpdatedAt: time.Now(),
		Mail: &record.InboxMail{AccountID: "acc1", From: assistantwire.MailAddress{Name: "示例商城", Email: "shop@example.com"}}}
}

func bulkDetail(t *testing.T, mux *assistant.Service, id string) *record.InboxItem {
	t.Helper()
	item := request[record.InboxItem](t, mux, "GET", "/api/v1/inbox/"+id, "", "", 200)
	return &item
}

func bulkIDs(list []any) []string {
	var out []string
	for _, v := range list {
		switch x := v.(type) {
		case string:
			out = append(out, x)
		case map[string]any:
			out = append(out, fmt.Sprint(x["id"], ":", x["reason"]))
		}
	}
	return out
}

// Concurrent bulk requests over the same items: each item is filed once, by exactly one of them.
func TestInboxBulkDoneConcurrent(t *testing.T) {
	st := newReleaseMemStore()
	mux := newReleaseService(st)
	var targets []map[string]string
	for i := 0; i < 50; i++ {
		id := fmt.Sprint("m", i)
		seedItems(t, st, bulkMail(id))
	}
	list := request[struct {
		Items []record.InboxItem `json:"items"`
	}](t, mux, "GET", "/api/v1/inbox", "", "", 200)
	for _, it := range list.Items {
		if it.Version == "" {
			t.Fatalf("missing listed version for %s", it.ID)
		}
		targets = append(targets, map[string]string{"id": it.ID, "version": it.Version})
	}
	raw, err := json.Marshal(map[string]any{"done": true, "items": targets})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	filed := map[string]int{}
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/done", string(raw))
			if code != 200 {
				t.Errorf("filing returned %d %v", code, out)
				return
			}
			changed, _ := out["changed"].([]any)
			mu.Lock()
			defer mu.Unlock()
			for _, it := range changed {
				filed[it.(map[string]any)["id"].(string)]++
			}
		}()
	}
	wg.Wait()
	if len(filed) != 50 {
		t.Fatalf("filed %d of 50", len(filed))
	}
	for id, n := range filed {
		if n != 1 {
			t.Fatalf("%s filed %d times", id, n)
		}
	}
}

// ids file what they name (no version check), dismissed items list as such, and the single item's "Ignore" matches.
func TestInboxBulkIDsAndSingleDismiss(t *testing.T) {
	st := newReleaseMemStore()
	mux := newReleaseService(st)
	for _, id := range []string{"a", "b"} {
		seedItems(t, st, bulkMail(id))
	}
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/bulk", `{"action":"dismiss","ids":["a","x"]}`); code != 200 ||
		fmt.Sprint(out["ids"]) != "[a]" || fmt.Sprint(bulkIDs(out["skipped"].([]any))) != "[x:missing]" {
		t.Fatalf("ids: %d %v", code, out)
	}
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/b/done", `{"done":true,"dismiss":true}`); code != 200 || out["done_by"] != "dismissed" {
		t.Fatalf("one item dismissed: %d %v", code, out)
	}
	if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/bulk", `{"action":"done","ids":["a","b"]}`); code != 200 ||
		fmt.Sprint(out["unchanged"]) != "[a b]" || bulkDetail(t, mux, "a").DoneBy != "dismissed" {
		t.Fatalf("filing dismissed items again: %v", out)
	}
}

// Clients released before #5114 still send Mark all as done (action=done) and Dismiss all (action=dismiss) with the listed
// items and versions; newer ones send only Clean up all (dismiss). Both keep working, each filed as it says, and each
// undo brings back what it filed.
func TestInboxBulkOldClientsDoneAndDismiss(t *testing.T) {
	st := newReleaseMemStore()
	mux := newReleaseService(st)
	for _, id := range []string{"a", "b", "c", "d"} {
		it := bulkMail(id)
		it.Last = "1"
		seedItems(t, st, it)
	}
	items := func(ids ...string) string {
		var parts []string
		for _, id := range ids {
			parts = append(parts, fmt.Sprintf(`{"id":%q,"version":%q}`, id, bulkDetail(t, mux, id).Version))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	for _, c := range []struct {
		action, by string
		ids        []string
	}{{"done", "user", []string{"a", "b"}}, {"dismiss", "dismissed", []string{"c", "d"}}} {
		code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/bulk", fmt.Sprintf(`{"action":%q,"items":%s}`, c.action, items(c.ids...)))
		if code != 200 || out["action"] != c.action || fmt.Sprint(out["ids"]) != fmt.Sprint(c.ids) {
			t.Fatalf("%s: %d %v", c.action, code, out)
		}
		for _, id := range c.ids {
			if it := bulkDetail(t, mux, id); it.Open() || it.DoneBy != c.by {
				t.Fatalf("%s: %s is %v %q, want done_by=%s", c.action, id, it.DoneAt, it.DoneBy, c.by)
			}
		}
		raw, _ := json.Marshal(out["undo"])
		if code, out := inboxCall(t, mux, "POST", "/api/v1/inbox/bulk", string(raw)); code != 200 || fmt.Sprint(out["ids"]) != fmt.Sprint(c.ids) {
			t.Fatalf("%s undo %s: %d %v", c.action, raw, code, out)
		}
		for _, id := range c.ids {
			if !bulkDetail(t, mux, id).Open() {
				t.Fatalf("%s: %s stayed filed after the undo", c.action, id)
			}
		}
	}
}
