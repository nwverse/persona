package integration_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

func parentRows(ids ...string) []record.InboxItem {
	base := time.Now().Add(-time.Hour)
	rows := make([]record.InboxItem, len(ids))
	for i, id := range ids {
		rows[i] = record.InboxItem{ID: id, Source: "mail", Kind: "mail", Title: id, StartedAt: base.Add(time.Duration(i) * time.Minute), UpdatedAt: base}
	}
	return rows
}

// The user hangs an item under another item, a todo, a session or a personal Agent; one that would make a cycle, sit too
// deep, name an unknown kind or a missing item is refused, and null or {} takes it off.
func TestInboxParentPutAndDelete(t *testing.T) {
	st := newReleaseMemStore()
	seedItems(t, st, parentRows("a", "b", "c")...)
	mux := newReleaseService(st)
	put := func(id, body string) (int, map[string]any) {
		return inboxCall(t, mux, "PUT", "/api/v1/inbox/"+id+"/parent", body)
	}
	if code, out := put("b", `{"kind":"inbox","id":"a"}`); code != 200 {
		t.Fatalf("b under a: %d %v", code, out)
	} else if p, _ := out["parent"].(map[string]any); p["by"] != "user" || p["id"] != "a" {
		t.Fatalf("answer %v", out)
	}
	if code, _ := put("c", `{"kind":"inbox","id":"b"}`); code != 200 {
		t.Fatalf("c under b: %d", code)
	}
	// Read through a fresh service so a memory-only write cannot pass.
	restarted := newReleaseService(st)
	for child, parent := range map[string]string{"b": "a", "c": "b"} {
		it := request[record.InboxItem](t, restarted, "GET", "/api/v1/inbox/"+child, "", "", 200)
		if it.Parent == nil || it.Parent.ID != parent {
			t.Fatalf("not saved: %s parent %+v", child, it.Parent)
		}
	}
	for name, c := range map[string]struct {
		id, body string
		code     int
	}{
		"cycle":       {"a", `{"kind":"inbox","id":"c"}`, 409},
		"itself":      {"a", `{"kind":"inbox","id":"a"}`, 409},
		"kind":        {"a", `{"kind":"chat","id":"x"}`, 400},
		"empty id":    {"a", `{"kind":"todo","id":""}`, 400},
		"agent id":    {"a", `{"kind":"agent","id":"nosource"}`, 400},
		"agent key":   {"a", `{"kind":"agent","id":"source:"}`, 400},
		"no parent":   {"a", `{"kind":"inbox","id":"nope"}`, 404},
		"no item":     {"nope", `{"kind":"todo","id":"t1"}`, 404},
		"not json":    {"a", `{`, 400},
		"control chr": {"a", `{"kind":"todo","id":"t\n1"}`, 400},
	} {
		if code, out := put(c.id, c.body); code != c.code {
			t.Errorf("%s: %d %v, want %d", name, code, out, c.code)
		}
	}
	if code, _ := put("a", `{"kind":"session","id":"m1/s1"}`); code != 200 {
		t.Fatalf("a under a session: %d", code)
	}
	if code, out := put("a", `{"kind":"agent","id":"gateway:agent/key"}`); code != 200 {
		t.Fatalf("a under a personal Agent: %d %v", code, out)
	}
	if code, out := put("c", `null`); code != 200 || out["parent"] != nil {
		t.Fatalf("clear with null: %d %v", code, out)
	}
	if code, _ := put("b", `{}`); code != 200 || request[record.InboxItem](t, mux, "GET", "/api/v1/inbox/b", "", "", 200).Parent != nil {
		t.Fatalf("clear with {}: %d", code)
	}
	if request[record.InboxItem](t, mux, "GET", "/api/v1/inbox/c", "", "", 200).Parent != nil {
		t.Fatal("c still has a parent")
	}
}

// The tree of an item lists its ancestors up to the todo on top and its children oldest first; a todo's lists the
// items right under it, and a personal Agent can end the chain.
func TestInboxTree(t *testing.T) {
	st := newReleaseMemStore()
	rows := parentRows("a", "b", "c", "d")
	rows[0].Parent = &record.InboxParent{Kind: record.ParentTodo, ID: "t1", By: ledger.ParentByUser}
	rows[1].Parent = &record.InboxParent{Kind: ledger.ParentInbox, ID: "a", By: ledger.ParentByContinues}
	rows[3].Parent = &record.InboxParent{Kind: ledger.ParentInbox, ID: "b", By: ledger.ParentByUser}
	rows[2].Parent = &record.InboxParent{Kind: ledger.ParentInbox, ID: "b", By: ledger.ParentByUser}
	seedItems(t, st, rows...)
	mux := newReleaseService(st)
	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/tree/inbox/b", "")
	if code != 200 {
		t.Fatalf("tree: %d %v", code, out)
	}
	ups, _ := out["ancestors"].([]any)
	kids, _ := out["children"].([]any)
	if len(ups) != 2 || ups[0].(map[string]any)["id"] != "a" || ups[0].(map[string]any)["item"] == nil ||
		ups[1].(map[string]any)["kind"] != "todo" || ups[1].(map[string]any)["item"] != nil {
		t.Fatalf("ancestors %v", ups)
	}
	if len(kids) != 2 || kids[0].(map[string]any)["id"] != "c" || kids[1].(map[string]any)["id"] != "d" {
		t.Fatalf("children %v", kids)
	}
	if code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/tree/todo/t1", ""); code != 200 || len(out["children"].([]any)) != 1 || out["item"] != nil {
		t.Fatalf("todo tree: %d %v", code, out)
	}
	if code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/tree/session/m1/s1", ""); code != 200 || len(out["children"].([]any)) != 0 {
		t.Fatalf("session tree: %d %v", code, out)
	}
	request[record.InboxItem](t, mux, "PUT", "/api/v1/inbox/d/parent", `{"kind":"agent","id":"gateway:agent/key"}`, "", 200)
	if code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/tree/inbox/d", ""); code != 200 {
		t.Fatalf("personal Agent parent tree: %d %v", code, out)
	} else if ups := out["ancestors"].([]any); len(ups) != 1 || ups[0].(map[string]any)["kind"] != "agent" || ups[0].(map[string]any)["item"] != nil {
		t.Fatalf("personal Agent ancestors %v", ups)
	}
	if code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/tree/agent/gateway:agent%2Fkey", ""); code != 200 || len(out["children"].([]any)) != 1 {
		t.Fatalf("personal Agent tree: %d %v", code, out)
	}
	if code, _ := inboxCall(t, mux, "GET", "/api/v1/inbox/tree/inbox/nope", ""); code != 404 {
		t.Fatalf("missing item: %d", code)
	}
	if code, _ := inboxCall(t, mux, "GET", "/api/v1/inbox/tree/chat/x", ""); code != 400 {
		t.Fatalf("bad kind: %d", code)
	}
}
