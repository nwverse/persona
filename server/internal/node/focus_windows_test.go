//go:build windows && focuslab

package node

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/focusbox"
	"github.com/nwverse/persona/server/internal/proto"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFocusLabGate(t *testing.T) {
	for _, kind := range []string{"loaded", "unloaded", "absent"} {
		t.Run(kind, func(t *testing.T) {
			id := newUUID()
			owner := "other"
			if kind == "loaded" {
				owner = id
			}
			home, bus := startFakeCodexBus(t, owner)
			if kind == "absent" {
				noFakeCodexBus(t)
			}
			openCodexThread = func(string) error { t.Fatal("unexpected wake"); return nil }
			old := codexDesktopQueueCLI
			defer func() { codexDesktopQueueCLI = old }()
			codexDesktopQueueCLI = func(string) string { t.Fatal("automatic queue fallback"); return "" }
			path := writeCodexAppRollout(t, home, id, codexAppClient, t.TempDir())
			n, _ := testNode(t)
			n.codices = newCodexRegistry()
			n.codices.threads[id] = codexSource{home, id, path}
			dir := t.TempDir()
			s := focusbox.Store(dir)
			if e := s.Init(focusbox.Target{Session: id, Home: home, Thread: id}); e != nil {
				t.Fatal(e)
			}
			t.Setenv("PERSONA_FOCUS_LAB_DIR", dir)
			other := newUUID()
			n.codices.threads[other] = codexSource{home, other, writeCodexAppRollout(t, home, other, codexAppClient, t.TempDir())}
			if r, err := request(t, n, "session.focus", map[string]any{"session_id": other, "action": "status"}); err != nil || r["bound"] != false {
				t.Fatal(r, err)
			}
			if _, err := request(t, n, "session.focus", map[string]any{"session_id": other, "action": "hold", "id": "x", "text": "wrong", "revision": "0"}); err == nil {
				t.Fatal("wrong chat")
			}
			p := map[string]any{"session_id": id, "client_msg_id": "m", "owner_input": true, "text": "private"}
			for i := 0; i < 2; i++ {
				r, e := request(t, n, "session.send", p)
				if e != nil || r["focus_state"] != "held" || r["queued"] != false || r["waits_on_computer"] != true {
					t.Fatal(r, e)
				}
			}
			for field, value := range map[string]any{
				"content_taint":       map[string]any{"source_class": "web"},
				"clear_content_taint": true,
			} {
				p[field] = value
				if _, e := request(t, n, "session.send", p); e == nil {
					t.Fatal("unsupported provenance", field)
				}
				delete(p, field)
			}
			for _, field := range []string{"steer", "owner_input", "text", "client_msg_id"} {
				v := p[field]
				p[field] = map[string]any{"steer": true, "owner_input": false, "text": "different", "client_msg_id": ""}[field]
				if _, e := request(t, n, "session.send", p); e == nil {
					t.Fatal(field)
				}
				if v == nil {
					delete(p, field)
				} else {
					p[field] = v
				}
			}
			b, e := s.Read()
			if e != nil || len(b.Rows) != 1 || len(bus.turns) != 0 || len(bus.stops) != 0 || len(bus.asked) != 0 {
				t.Fatal("privacy leak", e)
			}
			if st, e := FocusManual(dir, "m", "cancel"); e != nil || st != "cancelled" {
				t.Fatal(st, e)
			}
			if _, e := request(t, n, "session.send", p); e == nil {
				t.Fatal("cancelled ID reused")
			}
			p["client_msg_id"] = "new"
			p["OWNER_INPUT"] = true
			if _, e := request(t, n, "session.send", p); e == nil {
				t.Fatal("ambiguous owner")
			}
			n.applySessionContentTaint(id, &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}, false)
			if !n.hasSessionContentTaint(id) {
				t.Fatal("missing session provenance fixture")
			}
			b, e = s.Read()
			if e != nil {
				t.Fatal(e)
			}
			_, e = request(t, n, "session.focus", map[string]any{"session_id": id, "action": "hold", "text": "private", "id": "next", "revision": fmt.Sprint(b.Revision)})
			if e == nil {
				t.Fatal("marked session accepted a private hold")
			}
			after, e := s.Read()
			if e != nil || b.Revision != after.Revision || !n.hasSessionContentTaint(id) {
				t.Fatal("provenance or state changed")
			}

		})
	}
}
func TestFocusLabDefaultPipe(t *testing.T) {
	t.Setenv("PERSONA_FOCUS_LAB_DIR", "")
	id := newUUID()
	home, bus := startFakeCodexBus(t, id)
	openCodexThread = func(string) error { t.Fatal("unneeded wake"); return nil }
	n := &Node{dir: t.TempDir()}
	if _, h, _ := n.focusHold("session.send", id, "ok", sendOpts{}, false, nil); h {
		t.Fatal("normal mode intercepted")
	}
	ctx := context.WithValue(t.Context(), sendTraceKey{}, "stable")
	if e := n.sendCodexDesktop(ctx, codexSource{home: home, thread: id}, "ok", nil); e != nil {
		t.Fatal(e)
	}
	r := (<-bus.turns)["turnStart"].(map[string]any)["request"].(map[string]any)
	if r["clientUserMessageId"] != "stable" || r["threadId"] != id {
		t.Fatal("identity changed")
	}
}
func TestFocusLabNative(t *testing.T) {
	cli := os.Getenv("FOCUS_TEST_EXE")
	if cli == "" {
		t.Skip("explicit bundled test CLI required")
	}
	base := t.TempDir()
	home := filepath.Join(base, ".codex")
	if e := os.Mkdir(home, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("USERPROFILE", base)
	t.Setenv("HOME", base)
	t.Setenv("CODEX_HOME", home)
	noFakeCodexBus(t)
	openCodexThread = func(string) error { t.Fatal("URI invoked"); return nil }
	old := codexDesktopQueueCLI
	defer func() { codexDesktopQueueCLI = old }()
	codexDesktopQueueCLI = func(h string) string {
		if h == home {
			return cli
		}
		return ""
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	s, e := startCodexStdio(ctx, cli, home, base)
	if e != nil {
		t.Fatal(e)
	}
	var seed struct{ Thread struct{ ID string } }
	if e = s.call(ctx, "thread/start", map[string]any{"cwd": base}, &seed); e != nil {
		s.close()
		t.Fatal(e)
	}
	id := seed.Thread.ID
	e = s.call(ctx, "thread/name/set", map[string]any{"threadId": id, "name": "Isolated focus test"}, nil)
	s.close()
	if e != nil || !rolloutUUID(id) {
		t.Fatal("seed", e)
	}
	if e = os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	st := focusbox.Store(dir)
	target := focusbox.Target{Session: id, Home: home, Thread: id}
	if e = st.Init(target); e != nil {
		t.Fatal(e)
	}
	mid := newUUID()
	t.Setenv("PERSONA_FOCUS_LAB_DIR", dir)
	n, _ := testNode(t)
	n.codices = newCodexRegistry()
	n.codices.threads[id] = codexSource{home, id, rolloutPath(home, id)}
	p := map[string]any{"session_id": id, "client_msg_id": mid, "owner_input": true, "text": "lab only"}
	if r, err := request(t, n, "session.send", p); err != nil || r["focus_state"] != "held" {
		t.Fatal("hold", r, err)
	}
	var counts []struct{ N int }
	if err := querySQLite(ctx, filepath.Join(home, "queue_1.sqlite"), "SELECT count(*) AS n FROM queued_items", &counts); err != nil || len(counts) != 1 || counts[0].N != 0 {
		t.Fatal("premature submission", err)
	}
	control := func(action string) map[string]any {
		b, err := st.Read()
		if err != nil {
			t.Fatal(err)
		}
		r, err := request(t, n, "session.focus", map[string]any{"session_id": id, "action": action, "revision": fmt.Sprint(b.Revision), "id": mid})
		if err != nil || r["session"] != id {
			t.Fatal(action, r, err)
		}
		return r
	}
	for _, action := range []string{"status", "release-once", "check"} {
		r := control(action)
		expected := "queued"
		if action == "status" {
			expected = "held"
		}
		row := r["rows"].([]any)[0].(map[string]any)
		if row["state"] != expected || len(row) != 2 {
			t.Fatal(action, row)
		}
	}
	if _, e = FocusManual(dir, mid, "release-once"); e == nil {
		t.Fatal("duplicate release")
	}
	// No real consumer: remove the synthetic item, then supply synthetic history independently.
	s, e = startCodexStdio(ctx, cli, home, base)
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	var page struct {
		Data []struct{ ID, ClientUserMessageID string }
	}
	if e = s.call(ctx, "thread/queue/list", map[string]any{"threadId": id}, &page); e != nil || len(page.Data) != 1 || page.Data[0].ClientUserMessageID != mid {
		t.Fatal("queue count or identity", e)
	}
	if e = s.call(ctx, "thread/queue/delete", map[string]any{"threadId": id, "queuedSubmissionId": page.Data[0].ID}, nil); e != nil {
		t.Fatal(e)
	}
	tx := focusNative{ctx, s, home, id}
	if state, e := st.Act(mid, "check", tx); e != nil || state != "unknown" {
		t.Fatal(state, e)
	}
	if _, e = st.Act(mid, "release-once", tx); e == nil {
		t.Fatal("replayed unknown")
	}
	if _, e = request(t, n, "session.send", p); e == nil || !maybeDelivered(e) {
		t.Fatal("unknown replay not surfaced", e)
	}
	history := filepath.Join(base, "fixture")
	if e = os.Mkdir(history, 0700); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(history, "thread_history_1.sqlite")
	sqliteWrite(t, file, "create table thread_items(thread_id text,item_type text,item_json text);")
	tx.home = history
	target.Home = history
	m := focusbox.Message{ID: mid, Text: "lab only"}
	for i, key := range []string{newUUID(), mid, mid} {
		sqliteWrite(t, file, fmt.Sprintf("insert into thread_items values('%s','userMessage','{\"clientId\":\"%s\",\"content\":[{\"type\":\"text\",\"text\":\"lab only\"}]}');", id, key))
		status, e := tx.Probe(target, m)
		if i == 0 && (e != nil || status != "") || i == 1 && (e != nil || status != "consumed") || i == 2 && e == nil {
			t.Fatal(i, status, e)
		}
	}
}

func TestFocusLabReplyIdentity(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "thread_history_1.sqlite")
	id := newUUID()
	m := focusbox.Message{ID: "m", Digest: sha256.Sum256([]byte("hello"))}
	sqliteWrite(t, file, fmt.Sprintf(`
 CREATE TABLE thread_turns(thread_id,turn_id,status,completed_at,first_user_item_id,final_agent_item_id);
 CREATE TABLE thread_items(thread_id,turn_id,item_id,rollout_ordinal,item_type,item_json);
 INSERT INTO thread_turns VALUES('%[1]s','t','running',NULL,'u','a');
 INSERT INTO thread_items VALUES('%[1]s','t','u',1,'userMessage','{"clientId":"m","content":[{"type":"text","text":"hello"}]}'),
 ('%[1]s','t','a',2,'agentMessage','{"phase":"final_answer","text":"answer"}'),
 ('other','t','a',2,'agentMessage','{"phase":"final_answer","text":"wrong"}');
 `, id))
	check := func(ok bool, want string) {
		t.Helper()
		seen, reply := focusResult(context.Background(), home, id, m)
		if (seen == "hello") != ok || reply != want {
			t.Fatalf("seen=%v reply=%q", seen, reply)
		}
	}
	check(true, "")
	sqliteWrite(t, file, "UPDATE thread_turns SET status='completed',completed_at=5;")
	check(true, "answer")
	m.Digest = sha256.Sum256([]byte("changed"))
	check(false, "")
	m.Digest = sha256.Sum256([]byte("hello"))
	sqliteWrite(t, file, fmt.Sprintf(`INSERT INTO thread_items VALUES('%s','t','u2',3,'userMessage','{"clientId":"another"}');`, id))
	check(true, "")
	sqliteWrite(t, file, "INSERT INTO thread_items SELECT * FROM thread_items WHERE item_id='u';")
	check(false, "")
}
func TestFocusLabMulti(t *testing.T) {
	a, b := focusbox.Store(t.TempDir()), focusbox.Store(t.TempDir())
	home := t.TempDir()
	for _, st := range []focusbox.Store{a, b} {
		id := newUUID()
		if err := st.Init(focusbox.Target{Session: id, Home: home, Thread: id}); err != nil {
			t.Fatal(err)
		}
	}
	snap, _ := b.Read()
	id := snap.Target.Session
	dirs := string(a) + ";" + string(b)
	if st, _, err := focusBinding(dirs, id, id); err != nil || st != b {
		t.Fatal(st, err)
	}
	for _, bad := range []string{dirs + ";" + string(b), dirs + ";" + t.TempDir()} {
		if _, _, err := focusBinding(bad, id, id); err == nil {
			t.Fatal("unsafe binding")
		}
	}
}
