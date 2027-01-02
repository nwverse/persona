package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

const (
	cursorTestCLI    = "11111111-1111-4111-8111-111111111111"
	cursorTestEditor = "22222222-2222-4222-8222-222222222222"
	cursorTestNoConv = "33333333-3333-4333-8333-333333333333"
	cursorTestOld    = "44444444-4444-4444-8444-444444444444"
)

func cursorLine(role, text string) string {
	b, _ := json.Marshal(map[string]any{"role": role, "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
	return string(b)
}

func writeCursorChat(t *testing.T, root, native string, meta map[string]any, lines ...string) string {
	t.Helper()
	chat := filepath.Join(root, "chats", "0123abcd", native)
	if err := os.MkdirAll(chat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chat, "store.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(chat, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "projects", "src-app", "agent-transcripts", native)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func cursorFixture(t *testing.T, home string) (root, cli string) {
	t.Helper()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root = filepath.Join(home, ".cursor")
	wrapped := "<timestamp>Wednesday, Dec 2, 2026, 5:47 PM (UTC+8)</timestamp>\n<user_query>\nCLI prompt\n</user_query>"
	cli = writeCursorChat(t, root, cursorTestCLI, map[string]any{"cwd": "/src/app", "hasConversation": true, "createdAtMs": 1000, "title": "Project Review"},
		cursorLine("user", wrapped), cursorLine("assistant", "first answer"))
	_ = os.Chtimes(cli, time.Now().Add(-time.Second), time.Now().Add(-time.Second))
	editor := filepath.Join(root, "projects", "src-app", "agent-transcripts", cursorTestEditor+".jsonl")
	if err := os.WriteFile(editor, []byte(cursorLine("user", "editor only")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCursorChat(t, root, cursorTestNoConv, map[string]any{"cwd": "/src/app", "hasConversation": false}, cursorLine("user", "nothing"))
	old := writeCursorChat(t, root, cursorTestOld, map[string]any{"cwd": "/src/old", "hasConversation": true},
		cursorLine("user", "<user_query>\nan old question\n</user_query>"))
	at := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, at, at); err != nil {
		t.Fatal(err)
	}
	return root, cli
}

func rowsByID(rows []proto.Session) map[string]proto.Session {
	out := map[string]proto.Session{}
	for _, r := range rows {
		out[r.SessionID] = r
	}
	return out
}

func localHistoryItems(local *Local, home string, q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	chats := local.HistoryChats(home, q.In, ownedOnly, runtimeIDs, nil,
		func(string) bool { return true },
		func(string, string, map[string]bool) bool { return false })
	var out []sessionhistory.Item[historywire.Row]
	for _, ch := range chats {
		var r historywire.Row
		r.Session = Row(ch)
		r.Source = sessionexec.HistorySourceCursor
		r.ActiveAt = ch.Modified
		out = append(out, sessionhistory.NewItem(sessionhistory.NewKey(r.At().UnixMilli(), r.NodeKey()), r))
	}
	return sessionhistory.Sorted(out)
}

// Off (no node.configure cursor_history, the default), nothing under ~/.cursor is read: no rows, no history source,
// and calls about the ids are not this reader's.
func TestCursorHistoryOffListsNothing(t *testing.T) {
	home := t.TempDir()
	cursorFixture(t, home)
	local := &Local{}
	if rows := local.OfflineRows(home, map[string]bool{}); len(rows) != 0 {
		t.Fatalf("off: no rows, got %+v", rows)
	}
	if local.Stored(home, "session.items", IDPrefix+cursorTestCLI, func() bool { return false }) {
		t.Fatal("off: the reader answers no call")
	}
	q, err := historywire.Parse(time.Now().Add(-90*24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if items := localHistoryItems(local, home, q, false, nil); len(items) != 0 {
		t.Fatalf("off: no history, got %d", len(items))
	}
}

// On, the CLI's conversations are listed through the node's offline rows and history source;
// runtime-answered ids and owned-only queries are filtered out, and switching it off clears the list.
func TestCursorHistoryListsCLIConversations(t *testing.T) {
	home := t.TempDir()
	cursorFixture(t, home)
	local := &Local{}
	local.SetHistoryEnabled(true)

	rows := rowsByID(local.OfflineRows(home, map[string]bool{}))
	id := IDPrefix + cursorTestCLI
	if len(rows) != 1 || rows[id].SessionID != id {
		t.Fatalf("one recent CLI conversation, got %+v", rows)
	}
	if local.OfflineRows(home, map[string]bool{id: true}) != nil {
		t.Fatal("a row the live list has already (a running companion's) is not listed again")
	}

	q, err := historywire.Parse(time.Now().Add(-90*24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range localHistoryItems(local, home, q, false, nil) {
		ids = append(ids, it.V.Session.SessionID)
		if it.V.Source != sessionexec.HistorySourceCursor {
			t.Fatalf("source %q", it.V.Source)
		}
	}
	if strings.Join(ids, ",") != id+","+IDPrefix+cursorTestOld {
		t.Fatalf("history lists every CLI conversation in the window, newest first: %v", ids)
	}
	if got := localHistoryItems(local, home, q, false, map[string]bool{id: true}); len(got) != 1 {
		t.Fatalf("an id a runtime answered for is left to it: %d rows", len(got))
	}
	if got := localHistoryItems(local, home, q, true, nil); len(got) != 0 {
		t.Fatal("Persona started none of them: a node listing only Persona's own lists none")
	}

	local.SetHistoryEnabled(false)
	if rows := local.OfflineRows(home, nil); len(rows) != 0 {
		t.Fatal("turned off again: nothing listed")
	}
}
