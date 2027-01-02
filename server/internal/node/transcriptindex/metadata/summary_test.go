package metadata

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSnippetCollapsesWhitespaceAndTruncates(t *testing.T) {
	if got := Snippet("a\n\n  b\tc"); got != "a b c" {
		t.Fatalf("got %q", got)
	}
	long := strings.Repeat("汉", 250)
	got := Snippet(long)
	if len([]rune(got)) != 201 || !strings.HasSuffix(got, "…") {
		t.Fatalf("unexpected snippet length %d", len([]rune(got)))
	}
}

// An agent that said a line and then only ran tools, whose results pushed that line out of the tail: the list still
// has its words (they were gone, and the task card said "No activity yet" for 7 minutes, #1583), and its step.
func TestQuickMetaKeepsWordsOutOfTheTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		`{"type":"user","timestamp":"2026-11-04T11:44:55Z","message":{"role":"user","content":"hub 重启无感"}}`,
		`{"type":"assistant","timestamp":"2026-11-04T11:48:02Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"已建 issue 并认领"}]}}`,
	}
	step := func(i int) {
		lines = append(lines,
			fmt.Sprintf(`{"type":"assistant","timestamp":"2026-11-04T11:%02d:00Z","message":{"id":"t%d","role":"assistant","content":[{"type":"tool_use","id":"u%d","name":"Read","input":{"file_path":"/a/f%d.go"}}]}}`, 49+i/10, i, i, i),
			fmt.Sprintf(`{"type":"user","timestamp":"2026-11-04T11:%02d:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"u%d","content":"%s"}]}}`, 49+i/10, i, strings.Repeat("x", 60<<10)))
	}
	for i := range 10 { // 600 KB of tool results
		step(i)
	}
	write := func() os.FileInfo {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(path)
		return st
	}
	st := write()
	if st.Size() < QuickTail+200<<10 {
		t.Fatalf("the words have to be out of the tail: %d bytes", st.Size())
	}
	m := Read(path, st) // the first read: looks further back
	if m.Tail().LastText != "已建 issue 并认领" || m.Tail().Doing != "在读 f9.go" {
		t.Fatalf("first read: last text %q, doing %q", m.Tail().LastText, m.Tail().Doing)
	}
	step(10)
	if m = ReadSince(path, write(), m); m.Tail().LastText != "已建 issue 并认领" || m.Tail().Doing != "在读 f10.go" {
		t.Fatalf("grown: last text %q, doing %q", m.Tail().LastText, m.Tail().Doing)
	}
	// Kept from the last read, not looked for again: a read that knew no words keeps none.
	if k := ReadSince(path, st, FromTail(transcripttail.QuickMeta{Size: st.Size() - 10, LastText: "上一次读到的"})); k.Tail().LastText != "上一次读到的" {
		t.Fatalf("kept %q", k.Tail().LastText)
	}
	// A last read from before the tail could have missed words since: looked for again.
	if k := ReadSince(path, st, FromTail(transcripttail.QuickMeta{Size: 100, LastText: "很久以前"})); k.Tail().LastText != "已建 issue 并认领" {
		t.Fatalf("stale last read: %q", k.Tail().LastText)
	}
	lines = append(lines, `{"type":"assistant","timestamp":"2026-11-04T12:10:00Z","message":{"id":"m9","role":"assistant","content":[{"type":"text","text":"服务端改完了"}]}}`)
	if m = ReadSince(path, write(), m); m.Tail().LastText != "服务端改完了" || m.Tail().Doing != "" {
		t.Fatalf("new words: %q, doing %q", m.Tail().LastText, m.Tail().Doing)
	}
}

// An agent with background subagents: their transcripts are files of their own, so the main agent's words and step
// are its own, however much its subagents say.
func TestQuickMetaWithSubagentsIsTheMainAgents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	lines := []string{
		`{"type":"user","timestamp":"2026-11-04T11:44:55Z","message":{"role":"user","content":"调查重连"}}`,
		`{"type":"assistant","timestamp":"2026-11-04T11:46:00Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"两个子任务在调查"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-04T11:47:00Z","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"a1","name":"Agent","input":{"description":"Client reconnect survey","prompt":"…","run_in_background":true}}]}}`,
		`{"type":"user","timestamp":"2026-11-04T11:47:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"a1","content":"Async agent launched"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-04T11:48:00Z","message":{"id":"m3","role":"assistant","content":[{"type":"tool_use","id":"g1","name":"Grep","input":{"pattern":"Shutdown"}}]}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "s", "subagents")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	subLine := `{"type":"assistant","isSidechain":true,"timestamp":"2026-11-04T11:49:00Z","message":{"id":"x1","role":"assistant","content":[{"type":"text","text":"子任务的话"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(sub, "agent-a1.jsonl"), []byte(subLine), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if m := Read(path, st); m.Tail().LastText != "两个子任务在调查" || m.Tail().Doing != "在搜 Shutdown" {
		t.Fatalf("last text %q, doing %q", m.Tail().LastText, m.Tail().Doing)
	}
}

// The list's activity is the latest tool call no text came after, read off the transcript's tail.
func TestQuickMetaActivityWhileOnlyToolsRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		`{"type":"user","timestamp":"2026-11-04T01:19:57Z","message":{"role":"user","content":"修一下登录"}}`,
		`{"type":"assistant","timestamp":"2026-11-04T01:20:00Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"先看代码"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-04T01:20:01Z","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/a/tasks.go"}}]}}`,
		`{"type":"user","timestamp":"2026-11-04T01:20:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + strings.Repeat("x", 20<<10) + `"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-04T01:20:13Z","message":{"id":"m3","role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"go test ./..."}}]}}`,
	}
	write := func() os.FileInfo {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(path)
		return st
	}
	m := Read(path, write())
	if m.Tail().LastText != "先看代码" || m.Tail().Doing != "在跑测试" || !m.Tail().DoingAt.Equal(time.Date(2026, 11, 4, 1, 20, 13, 0, time.UTC)) {
		t.Fatalf("doing %q at %v, last text %q", m.Tail().Doing, m.Tail().DoingAt, m.Tail().LastText)
	}
	var s proto.Session
	if m.PutActivity(&s); s.Activity != "在跑测试" || s.ActivityAt == nil || !s.ActivityAt.Equal(m.Tail().DoingAt) || s.Hierarchy != nil {
		t.Fatalf("putActivity %q %v %+v", s.Activity, s.ActivityAt, s.Hierarchy)
	}
	lines = append(lines, `{"type":"assistant","timestamp":"2026-11-04T01:24:05Z","message":{"id":"m4","role":"assistant","content":[{"type":"text","text":"测试过了"}]}}`)
	m = Read(path, write())
	if m.PutActivity(&s); s.Activity != "" || s.ActivityAt != nil || m.Tail().LastText != "测试过了" {
		t.Fatalf("words come first again: %q %v %q", s.Activity, s.ActivityAt, m.Tail().LastText)
	}
	// A command the Agent described past the line's 40 characters: the row carries its words whole for the opened
	// part (#24758), and words written after it take them off again.
	desc := "Send the LSRBench group message with this week's summary and the three regressions"
	lines = append(lines, `{"type":"assistant","timestamp":"2026-11-04T01:25:00Z","message":{"id":"m5","role":"assistant","content":[{"type":"tool_use","id":"t3","name":"Bash","input":{"command":"./notify.sh","description":"`+desc+`"}}]}}`)
	m = Read(path, write())
	if m.PutActivity(&s); !strings.HasSuffix(s.Activity, "…") || s.ActivityOriginal() != desc {
		t.Fatalf("a long description: activity %q, original %q", s.Activity, s.ActivityOriginal())
	}
	lines = append(lines, `{"type":"assistant","timestamp":"2026-11-04T01:26:00Z","message":{"id":"m6","role":"assistant","content":[{"type":"text","text":"发好了"}]}}`)
	m = Read(path, write())
	if m.PutActivity(&s); s.Activity != "" || s.Hierarchy != nil {
		t.Fatalf("words after it: activity %q, hierarchy %+v", s.Activity, s.Hierarchy)
	}
}

// The summary is a push's body, shown on the lock screen: an argument named like a credential never shows in it,
// however deep it sits (#4734).
