package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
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

// writeCursorChat lays out one Cursor CLI conversation the way cursor-agent does: chat metadata (with its store.db)
// and the project's transcript in its own directory. It returns the transcript's path.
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

// cursorFixture is a Cursor data directory with one CLI conversation, an editor-only transcript (no CLI metadata), a
// chat Cursor never started a conversation in, and a CLI conversation last written 30 days ago.
func cursorFixture(t *testing.T, home string) (root, cli string) {
	t.Helper()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	t.Setenv("PERSONA_GROK_HOME", "")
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

// Off (no node.configure cursor_history, the default), nothing under ~/.cursor is read: no rows, no history source,
// and calls about the ids are not this reader's.
func TestCursorHistoryOffListsNothing(t *testing.T) {
	n, home := testNode(t)
	cursorFixture(t, home)
	if rows := n.cursorOfflineRows(map[string]bool{}); len(rows) != 0 {
		t.Fatalf("off: no rows, got %+v", rows)
	}
	if n.cursorStored("session.items", cursor.ECursorIDPrefix+cursorTestCLI) {
		t.Fatal("off: the reader answers no call")
	}
	q, err := historywire.Parse(time.Now().Add(-90*24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if items := n.cursorHistory(q, false, nil); len(items) != 0 {
		t.Fatalf("off: no history, got %d", len(items))
	}
}

// On, the CLI's conversations are listed read-only under the companion's ids: the metadata's title, its working
// directory, the transcript's time. Editor-only transcripts, chats without a conversation and (in the live list)
// conversations older than a week are not; history lists the old one too.
func TestCursorHistoryListsCLIConversations(t *testing.T) {
	n, home := testNode(t)
	_, cli := cursorFixture(t, home)
	n.setCursorHistory(true)

	rows := rowsByID(n.cursorOfflineRows(map[string]bool{}))
	id := cursor.ECursorIDPrefix + cursorTestCLI
	if len(rows) != 1 {
		t.Fatalf("one recent CLI conversation, got %+v", rows)
	}
	r, ok := rows[id]
	if !ok {
		t.Fatalf("row id is the companion's: %+v", rows)
	}
	st, _ := os.Stat(cli)
	if r.Agent != cursorAgent || r.Title != "Project Review" || r.Cwd != "/src/app" || r.Status != proto.StatusIdle ||
		!r.UpdatedAt.Equal(st.ModTime()) || r.Capabilities == nil || !r.Capabilities.Read || r.Capabilities.Send {
		t.Fatalf("row: %+v caps %+v", r, r.Capabilities)
	}
	if n.cursorOfflineRows(map[string]bool{id: true}) != nil {
		t.Fatal("a row the live list has already (a running companion's) is not listed again")
	}

	q, err := historywire.Parse(time.Now().Add(-90*24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range n.cursorHistory(q, false, nil) {
		ids = append(ids, it.V.Session.SessionID)
		if it.V.Source != historySourceCursor {
			t.Fatalf("source %q", it.V.Source)
		}
	}
	if strings.Join(ids, ",") != id+","+cursor.ECursorIDPrefix+cursorTestOld {
		t.Fatalf("history lists every CLI conversation in the window, newest first: %v", ids)
	}
	if got := n.cursorHistory(q, false, map[string]bool{id: true}); len(got) != 1 {
		t.Fatalf("an id a runtime answered for is left to it: %d rows", len(got))
	}
	if got := n.cursorHistory(q, true, nil); len(got) != 0 {
		t.Fatal("Persona started none of them: a node listing only Persona's own lists none")
	}

	// Without a title in the metadata, the first prompt is the title, without Cursor's envelope.
	if err := os.WriteFile(filepath.Join(home, ".cursor", "chats", "0123abcd", cursorTestCLI, "meta.json"),
		[]byte(`{"cwd":"/src/app","hasConversation":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	n.cursor.mu.Lock()
	n.cursor.at = time.Time{}
	n.cursor.mu.Unlock()
	if r := rowsByID(n.cursorOfflineRows(nil))[id]; r.Title != "CLI prompt" {
		t.Fatalf("title from the first prompt: %q", r.Title)
	}

	n.setCursorHistory(false)
	if rows := n.cursorOfflineRows(nil); len(rows) != 0 {
		t.Fatal("turned off again: nothing listed")
	}
}

// Items are the committed text records: the prompt without its envelope and with the envelope's time, a partial line
// not shown until its newline, appended records continuing the same history, a rewrite replacing it.
func TestCursorHistoryItems(t *testing.T) {
	n, home := testNode(t)
	_, cli := cursorFixture(t, home)
	n.setCursorHistory(true)
	id := cursor.ECursorIDPrefix + cursorTestCLI

	first, err := n.cursorItems(id, json.RawMessage(`{"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	items := first["items"].([]proto.Item)
	if len(items) != 2 || items[0].Text != "CLI prompt" || items[0].Role != "user" || items[1].Text != "first answer" || items[1].Role != "assistant" {
		t.Fatalf("items: %+v", items)
	}
	if want := time.Date(2026, 12, 2, 9, 47, 0, 0, time.UTC); !items[0].TS.Equal(want) {
		t.Fatalf("the envelope's time: %v, want %v", items[0].TS, want)
	}
	if items[1].TS.IsZero() {
		t.Fatal("a record without a time keeps the file's time")
	}
	history := first["history"].(string)
	if first["to_seq"] != 2 || !strings.HasPrefix(history, "cursor-") {
		t.Fatalf("page: %+v", first)
	}

	f, err := os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(cursorLine("assistant", "partial"))
	_ = f.Close()
	if page, _ := n.cursorItems(id, json.RawMessage(`{"after_seq":2}`)); len(page["items"].([]proto.Item)) != 0 || page["to_seq"] != 2 {
		t.Fatalf("a record without its newline is not shown: %+v", page)
	}
	f, _ = os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("\n" + `{"type":"turn_ended","status":"success"}` + "\n")
	_ = f.Close()
	delta, _ := n.cursorItems(id, json.RawMessage(`{"after_seq":2}`))
	if got := delta["items"].([]proto.Item); len(got) != 1 || got[0].Text != "partial" || got[0].Seq != 3 ||
		delta["history"] != history || delta["from_seq"] != 2 || delta["to_seq"] != 3 {
		t.Fatalf("appended: %+v", delta)
	}
	if rng, _ := n.cursorItems(id, json.RawMessage(`{"from_seq":2,"through_seq":4}`)); len(rng["items"].([]proto.Item)) != 2 || rng["more"] != false || rng["to_seq"] != 4 {
		t.Fatalf("a seq range for chat navigation: %+v", rng)
	}

	if err := os.WriteFile(cli, []byte(cursorLine("user", "replacement")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	replaced, _ := n.cursorItems(id, json.RawMessage(`{}`))
	if replaced["history"] == history || replaced["to_seq"] != 1 || replaced["items"].([]proto.Item)[0].Text != "replacement" {
		t.Fatalf("a rewrite is a new history: %+v", replaced)
	}

	if err := os.Remove(cli); err != nil {
		t.Fatal(err)
	}
	if _, err := n.cursorItems(id, nil); rpcCode(err) != codeNotFound {
		t.Fatalf("a deleted transcript: %v", err)
	}
}

func TestCursorPrompt(t *testing.T) {
	for _, c := range []struct {
		in, text string
		ts       time.Time
	}{
		{"plain", "plain", time.Time{}},
		{"<user_query>\nhello\n</user_query>", "hello", time.Time{}},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC-5)</timestamp>\n<user_query>\nhi\nthere\n</user_query>", "hi\nthere",
			time.Date(2026, 12, 7, 11, 37, 0, 0, time.UTC)},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC+5:30)</timestamp>\n<user_query>x</user_query>", "x",
			time.Date(2026, 12, 7, 1, 7, 0, 0, time.UTC)},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC)</timestamp><user_query>x</user_query>", "x",
			time.Date(2026, 12, 7, 6, 37, 0, 0, time.UTC)},
		{"<user_info>\nOS: linux\n</user_info>\n<timestamp>Wednesday, Dec 16, 2026, 11:48 PM (UTC-5)</timestamp>\n<user_query>\nactual question\n</user_query>\n<system_reminder>note</system_reminder>",
			"actual question", time.Date(2026, 12, 17, 4, 48, 0, 0, time.UTC)},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC)</timestamp>\nplain body without tags", "plain body without tags",
			time.Date(2026, 12, 7, 6, 37, 0, 0, time.UTC)},
	} {
		text, ts := cursor.ECursorPrompt(c.in)
		if text != c.text || !ts.Equal(c.ts) {
			t.Errorf("cursorPrompt(%q) = %q, %v; want %q, %v", c.in, text, ts, c.text, c.ts)
		}
	}
}

// node.configure cursor_history turns the reader on and off; a partial update that says nothing of it leaves it, and a
// new connection's full configuration without it (an older manager) turns it off.
func TestCursorHistoryNodeConfigure(t *testing.T) {
	n, home := runtimeNode(t)
	cursorFixture(t, n.home)
	_ = home
	id := cursor.ECursorIDPrefix + cursorTestCLI
	if _, ok := listed(t, n)[id]; ok {
		t.Fatal("off by default")
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_history": true}); err != nil {
		t.Fatal(err)
	}
	if r, ok := listed(t, n)[id]; !ok || r.Agent != "cursor" || r.Capabilities == nil || r.Capabilities.Send {
		t.Fatalf("on: listed read-only, got %+v", r)
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"usage_windows": true}); err != nil {
		t.Fatal(err)
	}
	if !n.cursor.on.Load() {
		t.Fatal("a partial update without the field leaves it on")
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"machine_id": "m1"}); err != nil {
		t.Fatal(err)
	}
	if n.cursor.on.Load() {
		t.Fatal("a full configuration without the field turns it off")
	}
	if _, ok := listed(t, n)[id]; ok {
		t.Fatal("off again: not listed")
	}
}

// Through the node's calls: history and items answer, a send is refused (read-only), and a watch pushes the records
// Cursor commits afterwards.
func TestCursorHistoryCalls(t *testing.T) {
	n, hub := runtimeNode(t)
	_, cli := cursorFixture(t, n.home)
	n.setCursorHistory(true)
	id := cursor.ECursorIDPrefix + cursorTestCLI

	ans := historyCall(t, n, map[string]any{"since": time.Now().Add(-90 * 24 * time.Hour).UTC().Format(time.RFC3339Nano), "source": "cursor"})
	if len(ans.Rows) != 2 || ans.Rows[0].Session.SessionID != id || ans.Rows[0].Session.Agent != "cursor" {
		t.Fatalf("history: %+v", ans.Rows)
	}
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": id, "limit": 10})
	if err != nil || !strings.Contains(string(raw), "CLI prompt") {
		t.Fatalf("items: %s %v", raw, err)
	}
	raw, err = nodeCall(t, n, "session.item", map[string]any{"session_id": id, "item_id": "2#0"})
	if err != nil || !strings.Contains(string(raw), "first answer") {
		t.Fatalf("item: %s %v", raw, err)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": id, "text": "hello"}); err == nil || rpcCode(err) != "unsupported" {
		t.Fatalf("a send is refused: %v", err)
	}

	t.Cleanup(setCursorWatchEveryForTest(20 * time.Millisecond))
	// Over the hub connection: the watch lasts as long as it does (rpc.ConnContext), not as long as the request.
	if err := hub.nodePeer.Call(t.Context(), "session.watch", map[string]any{"session_id": id}, nil); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(cursorLine("assistant", "streamed later") + "\n")
	_ = f.Close()
	waitFor(t, "pushed", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, p := range hub.items {
			if strings.Contains(string(p), "streamed later") && strings.Contains(string(p), `"from_seq":2`) {
				return true
			}
		}
		return false
	})
	if _, err := nodeCall(t, n, "session.unwatch", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	n.cursor.wmu.Lock()
	left := len(n.cursor.watches)
	n.cursor.wmu.Unlock()
	if left != 0 {
		t.Fatalf("unwatch stops the watch: %d left", left)
	}
}

// With the companion (the cursor-cli runtime) running, its rows win: the live list and history have each
// conversation once, and calls about it go to the runtime.
func TestCursorHistoryDefersToTheCompanion(t *testing.T) {
	n, _ := runtimeNode(t)
	cursorFixture(t, n.home)
	n.setCursorHistory(true)
	id := cursor.ECursorIDPrefix + cursorTestCLI
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	row := map[string]any{"session_id": id, "agent": "cursor", "cwd": "/src/app", "title": "from the companion", "status": "unknown", "updated_at": at}
	hello := map[string]any{"runtime": "cursor-cli", "name": "Cursor CLI", "agent": "cursor", "version": "test",
		"caps": map[string]any{"history": true}}
	companion := dialRuntime(t, n, hello)
	list := historyRuntime([]map[string]any{row})
	companion.mu.Lock()
	companion.answer = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "sessions.history":
			return list(method, params)
		case "session.items":
			return map[string]any{"items": []any{map[string]any{"id": "1#0", "seq": 1, "kind": "text", "role": "user", "text": "companion page"}}, "to_seq": 1, "history": "h"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	companion.mu.Unlock()
	_ = companion.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{row}})
	waitFor(t, "companion row", func() bool { return listed(t, n)[id].Title == "from the companion" })

	count := 0
	for _, s := range listedSessions(t, n) {
		if s.SessionID == id {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("live list has the conversation %d times", count)
	}
	ans := historyCall(t, n, map[string]any{"since": time.Now().Add(-90 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)})
	count = 0
	for _, r := range ans.Rows {
		if r.Session.SessionID == id {
			count++
			if r.Source != historywire.SourceRuntime {
				t.Fatalf("the companion's row is kept: %+v", r)
			}
		}
	}
	if count != 1 {
		t.Fatalf("history has the conversation %d times", count)
	}
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": id, "limit": 10})
	if err != nil || !strings.Contains(string(raw), "companion page") {
		t.Fatalf("items go to the companion: %s %v", raw, err)
	}
}

func writeGrokSession(t *testing.T, gRoot, slug, native string, meta map[string]any, lines ...string) string {
	t.Helper()
	if meta != nil {
		sdir := filepath.Join(gRoot, "sessions", native)
		if err := os.MkdirAll(sdir, 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(sdir, "meta.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(gRoot, "projects", slug, "agent-transcripts", native)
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

func TestGrokHistoryScanMappingFallbackAndSubagents(t *testing.T) {
	n, home := testNode(t)
	gRoot := filepath.Join(t.TempDir(), "grok-daemon")
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(home, ".cursor"))
	t.Setenv("PERSONA_GROK_HOME", gRoot)

	// Real directory on disk for project slug -> cwd fallback verification.
	realProj := filepath.Join(t.TempDir(), "my_project")
	if err := os.MkdirAll(realProj, 0o700); err != nil {
		t.Fatal(err)
	}
	realSlug := strings.TrimLeft(cursor.ECursorSlugReplacer.Replace(realProj), "-")

	const (
		idFull     = "aaaaaaaa-1111-4111-8111-111111111111"
		idFallback = "bbbbbbbb-2222-4222-8222-222222222222"
		idNoCwd    = "cccccccc-3333-4333-8333-333333333333"
		idArchived = "dddddddd-4444-4444-8444-444444444444"
		idSub      = "eeeeeeee-5555-4555-8555-555555555555"
	)

	now := time.Now().Truncate(time.Millisecond)
	tsFull := now.Add(-10 * time.Minute)
	tsFallback := now.Add(-20 * time.Minute)
	tsNoCwd := now.Add(-30 * time.Minute)

	// 1. Complete meta.json: title, workspacePaths[0], updatedAtMs.
	writeGrokSession(t, gRoot, "unused-slug", idFull, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idFull,
		"title":          "Grok Desktop Title",
		"workspacePaths": []string{"/work/grok-app", "/work/other"},
		"createdAtMs":    tsFull.Add(-time.Hour).UnixMilli(),
		"updatedAtMs":    tsFull.UnixMilli(),
		"isArchived":     false,
		"origin":         "desktop",
	}, cursorLine("user", "<timestamp>Wednesday, Dec 16, 2026, 11:48 PM (UTC-5)</timestamp>\n<user_query>\nfirst grok prompt\n</user_query>"),
		cursorLine("assistant", "grok reply"))

	// Place a subagent transcript under <uuid>/subagents/<subuuid>/<subuuid>.jsonl and <subuuid>.jsonl: must not be counted.
	subDir := filepath.Join(gRoot, "projects", "unused-slug", "agent-transcripts", idFull, "subagents", idSub)
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, idSub+".jsonl"), []byte(cursorLine("user", "subagent prompt")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(subDir), idSub+".jsonl"), []byte(cursorLine("user", "subagent flat")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Missing title & empty workspacePaths: title falls back to first user text (ignoring tool_result),
	// cwd falls back to slug resolution.
	toolResultUser, _ := json.Marshal(map[string]any{
		"role": "user",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "tool output should not be title"},
			},
		},
	})
	mixedUser, _ := json.Marshal(map[string]any{
		"role": "user",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": "another tool result"},
				map[string]any{"type": "text", "text": "<user_info>OS: linux</user_info>\n<timestamp>Wednesday, Dec 16, 2026, 11:48 PM (UTC-5)</timestamp>\n<user_query>\nReal user question\n</user_query>"},
			},
		},
	})
	writeGrokSession(t, gRoot, realSlug, idFallback, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idFallback,
		"workspacePaths": []string{},
		"updatedAtMs":    tsFallback.UnixMilli(),
		"isArchived":     false,
	}, string(toolResultUser), string(mixedUser), cursorLine("assistant", "done"))

	// 3. Empty workspacePaths and unresolvable slug: cwd stays "".
	writeGrokSession(t, gRoot, "definitely-nonexistent-slug-xyz", idNoCwd, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idNoCwd,
		"title":          "No Cwd Session",
		"workspacePaths": []string{},
		"updatedAtMs":    tsNoCwd.UnixMilli(),
		"isArchived":     false,
	}, cursorLine("user", "hello"))

	// 4. Archived Grok session: excluded by default.
	writeGrokSession(t, gRoot, "unused-slug", idArchived, map[string]any{
		"schemaVersion":  1,
		"sessionId":      idArchived,
		"title":          "Archived Session",
		"workspacePaths": []string{"/work/archived"},
		"updatedAtMs":    now.Add(-5 * time.Minute).UnixMilli(),
		"isArchived":     true,
	}, cursorLine("user", "archived"))

	n.setCursorHistory(true)
	rows := rowsByID(n.cursorOfflineRows(map[string]bool{}))
	if len(rows) != 3 {
		t.Fatalf("expected 3 unarchived main grok sessions (no subagents, no archived), got %d: %+v", len(rows), rows)
	}

	rFull, ok := rows[cursor.EGrokIDPrefix+idFull]
	if !ok {
		t.Fatalf("missing grok-%s: %+v", idFull, rows)
	}
	if rFull.Title != "Grok Desktop Title" || rFull.Cwd != "/work/grok-app" || !rFull.UpdatedAt.Equal(tsFull) ||
		rFull.Agent != cursorAgent || rFull.Capabilities == nil || !rFull.Capabilities.Read || rFull.Capabilities.Send {
		t.Fatalf("full grok row mismatch: %+v caps=%+v", rFull, rFull.Capabilities)
	}

	rFB, ok := rows[cursor.EGrokIDPrefix+idFallback]
	if !ok {
		t.Fatalf("missing grok-%s: %+v", idFallback, rows)
	}
	if rFB.Title != "Real user question" {
		t.Fatalf("fallback title = %q, want %q", rFB.Title, "Real user question")
	}
	if rFB.Cwd != realProj {
		t.Fatalf("fallback cwd from slug = %q, want %q", rFB.Cwd, realProj)
	}

	rNoCwd, ok := rows[cursor.EGrokIDPrefix+idNoCwd]
	if !ok {
		t.Fatalf("missing grok-%s: %+v", idNoCwd, rows)
	}
	if rNoCwd.Cwd != "" {
		t.Fatalf("unresolvable slug cwd = %q, want empty", rNoCwd.Cwd)
	}

	if _, hasSub := rows[cursor.EGrokIDPrefix+idSub]; hasSub {
		t.Fatal("subagent transcript must not be listed as a main session")
	}
	if _, hasArch := rows[cursor.EGrokIDPrefix+idArchived]; hasArch {
		t.Fatal("archived grok session must be excluded")
	}

	// Verify read-only item reading works for grok-<uuid> ids and strips envelope / ignores tool_result.
	if !n.cursorStored("session.items", cursor.EGrokIDPrefix+idFallback) {
		t.Fatal("cursorStored should answer true for grok-<uuid>")
	}
	page, err := n.cursorItems(cursor.EGrokIDPrefix+idFallback, json.RawMessage(`{"limit":10}`))
	if err != nil {
		t.Fatalf("cursorItems(grok): %v", err)
	}
	items := page["items"].([]proto.Item)
	if len(items) != 2 || items[0].Role != "user" || items[0].Text != "Real user question" || items[1].Role != "assistant" || items[1].Text != "done" {
		t.Fatalf("grok items = %+v", items)
	}
}

func TestGrokHistoryDedupAcrossRoots(t *testing.T) {
	n, home := testNode(t)
	cRoot := filepath.Join(home, ".cursor")
	gRoot := filepath.Join(t.TempDir(), "grok-daemon")
	t.Setenv("PERSONA_CURSOR_HOME", cRoot)
	t.Setenv("PERSONA_GROK_HOME", gRoot)

	const (
		sharedUUID = "7925825c-1111-4111-8111-111111111111"
		legacyOnly = "7925825c-2222-4222-8222-222222222222"
		grokOnly   = "7925825c-3333-4333-8333-333333333333"
	)

	now := time.Now().Truncate(time.Millisecond)
	// Same native UUID exists in both legacy ~/.cursor and Grok mirror.
	writeCursorChat(t, cRoot, sharedUUID, map[string]any{"cwd": "/legacy/shared", "hasConversation": true, "title": "Legacy Shared"},
		cursorLine("user", "old prompt"))
	writeGrokSession(t, gRoot, "shared-slug", sharedUUID, map[string]any{
		"schemaVersion":  1,
		"sessionId":      sharedUUID,
		"title":          "Grok Shared",
		"workspacePaths": []string{"/grok/shared"},
		"updatedAtMs":    now.Add(-2 * time.Minute).UnixMilli(),
		"isArchived":     false,
	}, cursorLine("user", "new prompt"))

	// Legacy-only and Grok-only sessions remain intact.
	writeCursorChat(t, cRoot, legacyOnly, map[string]any{"cwd": "/legacy/only", "hasConversation": true, "title": "Legacy Only"},
		cursorLine("user", "legacy prompt"))
	writeGrokSession(t, gRoot, "grok-only", grokOnly, map[string]any{
		"schemaVersion":  1,
		"sessionId":      grokOnly,
		"title":          "Grok Only",
		"workspacePaths": []string{"/grok/only"},
		"updatedAtMs":    now.Add(-time.Minute).UnixMilli(),
		"isArchived":     false,
	}, cursorLine("user", "grok prompt"))

	n.setCursorHistory(true)
	rows := rowsByID(n.cursorOfflineRows(map[string]bool{}))
	if len(rows) != 3 {
		t.Fatalf("expected 3 deduplicated rows, got %d: %+v", len(rows), rows)
	}
	if _, hasOld := rows[cursor.ECursorIDPrefix+sharedUUID]; hasOld {
		t.Fatal("legacy cursor-cli row must be dropped when Grok has the same native UUID")
	}
	shared, ok := rows[cursor.EGrokIDPrefix+sharedUUID]
	if !ok || shared.Title != "Grok Shared" || shared.Cwd != "/grok/shared" {
		t.Fatalf("grok row must win for shared UUID: %+v", shared)
	}
	if _, ok := rows[cursor.ECursorIDPrefix+legacyOnly]; !ok {
		t.Fatal("legacy-only session should remain with cursor-cli- prefix")
	}
	if _, ok := rows[cursor.EGrokIDPrefix+grokOnly]; !ok {
		t.Fatal("grok-only session should appear with grok- prefix")
	}
}

func TestGrokHistoryWindowAndMaxTruncation(t *testing.T) {
	n, home := testNode(t)
	cRoot := filepath.Join(home, ".cursor")
	gRoot := filepath.Join(t.TempDir(), "grok-daemon")
	t.Setenv("PERSONA_CURSOR_HOME", cRoot)
	t.Setenv("PERSONA_GROK_HOME", gRoot)

	now := time.Now().Truncate(time.Millisecond)
	// Create 50 recent Grok sessions and 45 recent legacy sessions (95 total > cursor.ECursorRecentMax=80),
	// plus 1 Grok session older than cursor.ECursorRecentDays (7 days).
	for i := 0; i < 50; i++ {
		uid := fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
		ts := now.Add(-time.Duration(i*2) * time.Minute)
		writeGrokSession(t, gRoot, "bulk-grok", uid, map[string]any{
			"schemaVersion":  1,
			"sessionId":      uid,
			"title":          fmt.Sprintf("grok-%02d", i),
			"workspacePaths": []string{"/work/bulk"},
			"updatedAtMs":    ts.UnixMilli(),
			"isArchived":     false,
		}, cursorLine("user", "hi"))
	}
	for i := 0; i < 45; i++ {
		uid := fmt.Sprintf("20000000-0000-4000-8000-%012d", i)
		p := writeCursorChat(t, cRoot, uid, map[string]any{
			"cwd": "/work/legacy", "hasConversation": true, "title": fmt.Sprintf("legacy-%02d", i),
		}, cursorLine("user", "hi"))
		ts := now.Add(-time.Duration(i*2+1) * time.Minute)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	const oldGrok = "30000000-0000-4000-8000-000000000001"
	writeGrokSession(t, gRoot, "old-grok", oldGrok, map[string]any{
		"schemaVersion":  1,
		"sessionId":      oldGrok,
		"title":          "Too Old Grok",
		"workspacePaths": []string{"/work/old"},
		"updatedAtMs":    now.Add(-(cursor.ECursorRecentDays + 2) * 24 * time.Hour).UnixMilli(),
		"isArchived":     false,
	}, cursorLine("user", "ancient"))

	n.setCursorHistory(true)
	list := n.cursorOfflineRows(map[string]bool{})
	if len(list) != cursor.ECursorRecentMax {
		t.Fatalf("expected %d rows (truncated), got %d", cursor.ECursorRecentMax, len(list))
	}
	// Verify descending Modified order and interleaving across roots.
	for i := 1; i < len(list); i++ {
		if list[i].UpdatedAt.After(list[i-1].UpdatedAt) {
			t.Fatalf("rows not sorted descending at %d: %v > %v", i, list[i].UpdatedAt, list[i-1].UpdatedAt)
		}
	}
	if list[0].SessionID != cursor.EGrokIDPrefix+"10000000-0000-4000-8000-000000000000" {
		t.Fatalf("newest row = %s, want grok-10000000-...-000000000000", list[0].SessionID)
	}
	if list[1].SessionID != cursor.ECursorIDPrefix+"20000000-0000-4000-8000-000000000000" {
		t.Fatalf("second newest row = %s, want cursor-cli-20000000-...-000000000000", list[1].SessionID)
	}
	for _, r := range list {
		if r.SessionID == cursor.EGrokIDPrefix+oldGrok {
			t.Fatal("session older than 7 days must be filtered out of live list")
		}
	}
}

