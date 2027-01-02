package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// Universal history helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func mustHistoryJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// historyRuntime answers sessions.history from rows the way the SDK's rt.history does (window by active_at, else
// updated_at; newest first, ties by id), with an offset cursor of its own.
func historyRuntime(rows []map[string]any) func(method string, params json.RawMessage) (any, error) {
	at := func(r map[string]any) time.Time {
		for _, k := range []string{"active_at", "updated_at"} {
			if s, ok := r[k].(string); ok {
				t, _ := time.Parse(time.RFC3339Nano, s)
				return t
			}
		}
		return time.Time{}
	}
	sorted := append([]map[string]any(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := at(sorted[i]).UnixMilli(), at(sorted[j]).UnixMilli()
		if a != b {
			return a > b
		}
		return sorted[i]["session_id"].(string) < sorted[j]["session_id"].(string)
	})
	return func(method string, params json.RawMessage) (any, error) {
		if method != "sessions.history" {
			return map[string]any{"ok": true, "items": []any{}}, nil
		}
		var p struct {
			Since, Until, Cursor string
			Limit                int
		}
		_ = json.Unmarshal(params, &p)
		since, _ := time.Parse(time.RFC3339Nano, p.Since)
		until, _ := time.Parse(time.RFC3339Nano, p.Until)
		var in []map[string]any
		for _, r := range sorted {
			if t := at(r).UnixMilli(); t >= since.UnixMilli() && t < until.UnixMilli() {
				in = append(in, r)
			}
		}
		from, _ := strconv.Atoi(p.Cursor)
		to := min(len(in), from+p.Limit)
		next := ""
		if to < len(in) {
			next = strconv.Itoa(to)
		}
		return map[string]any{"rows": in[from:to], "next_cursor": next, "complete": true}, nil
	}
}

func historyCall(t *testing.T, n *Node, params map[string]any) historywire.Answer {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.history", params)
	if err != nil {
		t.Fatal(err)
	}
	var ans historywire.Answer
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatal(err)
	}
	return ans
}

func listedSessions(t *testing.T, n *Node) []proto.Session {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Sessions []proto.Session `json:"sessions"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Sessions
}

// writeHistoryTranscript writes a Claude transcript last active at `at` (its lines' times and its file time).
func writeHistoryTranscript(t *testing.T, dir, id, prompt string, at time.Time) {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339Nano)
	body := fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"cwd":"/src/app","message":{"role":"user","content":[{"type":"text","text":%q}]}}`+"\n"+
		`{"type":"assistant","uuid":"a1","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n", ts, prompt, ts)
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(body+strings.Repeat(" ", 4096)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// writeThread writes Codex thread id's rollout in ~/.codex: its session_meta in cwd, and first as its first message
// when not empty.
func writeThread(t *testing.T, home, id, cwd, first string) {
	t.Helper()
	day := time.Now()
	dir := mkdir(t, filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	meta, _ := json.Marshal(map[string]any{"timestamp": now, "type": "session_meta", "payload": map[string]any{"id": id, "cwd": cwd,
		"originator": "codex-tui", "source": "cli"}})
	lines := string(meta) + "\n"
	if first != "" {
		user, _ := json.Marshal(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed",
			"item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": first}}}}})
		lines += string(user) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-11-12T10-00-00-"+id+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	clearRolloutCache(filepath.Join(home, ".codex")) // a look before the file is cached for 5 s (writeWaitRollout)
}

// switchedThread is the Codex thread a switch to Codex starts.
const switchedThread = "01a19a00-0000-7000-8000-000000005054"

func askCall(id, toolUse, input string) string {
	return `{"type":"assistant","uuid":"a-` + toolUse + `","timestamp":"2026-11-04T09:00:09Z","sessionId":"` + id + `","message":{"role":"assistant",` +
		`"content":[{"type":"tool_use","id":"` + toolUse + `","name":"AskUserQuestion","input":` + input + `}]}}`
}

// multiAsk is an AskUserQuestion of four questions, one of them multi-select, the shape Claude Code writes (made-up
// words, the keys in the order the desktop app's Claude Code writes them).
const multiAsk = `{"questions":[` +
	`{"header":"Source","multiSelect":false,"options":[{"description":"The app's own setting","label":"App"},{"description":"The account's","label":"Account"}],"question":"Which setting wins?"},` +
	`{"header":"Folding","multiSelect":false,"options":[{"description":"One line","label":"Fold"},{"description":"All of it","label":"Expand"}],"question":"How are long rows shown?"},` +
	`{"header":"Badges","multiSelect":true,"options":[{"label":"Unread"},{"label":"Mentions"},{"label":"Drafts"}],"question":"Which counts show?"},` +
	`{"header":"Alerts","multiSelect":false,"options":[{"label":"Always"},{"label":"Never"}],"question":"Alert on a mention?"}]}`

func writePruneFile(t *testing.T, lines []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), pruneID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func refusalTurnLines(text string) []string {
	return []string{
		prunePrompt("u-r-"+text, text),
		pruningLine("system", `"subtype":"model_refusal_no_fallback"`),
		pruneSynthetic("e-r-"+text, `"error":"invalid_request",`,
			pruneText("API Error: Opus 5.5 can't help with this. Start a new session to continue.")),
	}
}

// overflowFixtureText is the exact production gateway fixture (#24951), used verbatim as a positive.
const overflowFixtureText = "prompt length 1202961 exceeds max length 1040384"

// cachedSessions is the list built from the last look at herdr (what pushes carry), asking herdr nothing.
func cachedSessions(n *Node) []proto.Session { return n.listing().List(context.Background(), false) }

func decodeSessions(t *testing.T, v any) []proto.Session {
	t.Helper()
	b, _ := json.Marshal(v)
	var list []proto.Session
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	return list
}

// listSessions is sessions.list: a fresh look at herdr and the sessions it gives.
func listSessions(t *testing.T, n *Node) []proto.Session {
	t.Helper()
	res, err := request(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	return decodeSessions(t, res["sessions"])
}

// withFirstPromptWaits shortens how long a start waits for its first message to reach the transcript, and for the
// input box to come back before typing it again (firstprompt.go).
func withFirstPromptWaits(t *testing.T, wait, recover time.Duration) {
	oldWait, oldRecover, oldPoll := firstPromptWait, firstPromptRecover, firstPromptPoll
	firstPromptWait, firstPromptRecover, firstPromptPoll = wait, recover, 20*time.Millisecond
	t.Cleanup(func() { firstPromptWait, firstPromptRecover, firstPromptPoll = oldWait, oldRecover, oldPoll })
}

// bgTranscript writes a Claude transcript with a title and one exchange, padded past what the offline list skips.
func bgTranscript(t *testing.T, home, cwd, id, title string) string {
	t.Helper()
	return writeTranscript(t, home, cwd, id, time.Now(),
		`{"type":"ai-title","aiTitle":"`+title+`","sessionId":"`+id+`"}`,
		`{"type":"user","uuid":"u1","timestamp":"2026-11-04T09:00:00Z","cwd":"`+cwd+`","sessionId":"`+id+`","message":{"role":"user","content":"deploy it"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T09:00:05Z","sessionId":"`+id+`","message":{"role":"assistant","content":[{"type":"text","text":"on it"}]}}`,
		strings.Repeat(" ", 4096))
}

const pruneID = "11111111-2222-3333-4444-555555555555"

// modeTranscript is session sidA's transcript, its user line in permission mode mode, under cwd.
func modeTranscript(t *testing.T, home, cwd, mode string) string {
	t.Helper()
	c, _ := json.Marshal(cwd)
	return writeTranscript(t, home, cwd, sidA, time.Now(),
		`{"type":"user","uuid":"u1","timestamp":"2026-11-16T03:00:00Z","cwd":`+string(c)+`,"sessionId":"`+sidA+`","permissionMode":"`+mode+`","message":{"role":"user","content":"deploy it"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-16T03:00:05Z","sessionId":"`+sidA+`","message":{"role":"assistant","content":[{"type":"text","text":"on it"}]}}`,
		strings.Repeat(" ", 4096))
}

// writeTranscript writes ~/.claude/projects/<cwd as claude names it>/<id>.jsonl with lines, modified at mtime.
func writeTranscript(t *testing.T, home, cwd, id string, mtime time.Time, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", nonAlnum.ReplaceAllString(cwd, "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

func ids(list []proto.Session) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.SessionID)
	}
	sort.Strings(out)
	return out
}

func byID(list []proto.Session) map[string]proto.Session {
	m := map[string]proto.Session{}
	for _, s := range list {
		m[s.SessionID] = s
	}
	return m
}

const (
	sidA = "0d000000-0000-4000-8000-00000000000a"
	sidB = "0d000000-0000-4000-8000-00000000000b"
	sidC = "0d000000-0000-4000-8000-00000000000c"

	// a compatible CLI thread ids (placeholders).
	thread1 = "0f000000-0000-4000-8000-000000000001"
	thread2 = "0f000000-0000-4000-8000-000000000002"
	thread3 = "0f000000-0000-4000-8000-000000000003"
)

// W10-1e1: shared cluster fixtures/helpers referenced across shard boundaries or by untagged
// tests. Moved here (not copied) from the cluster test files; every shard compiles this file.

func pruneText(s string) string { return `[{"type":"text","text":` + quote(s) + `}]` }

func pruneSynthetic(uuid, extra, content string) string {
	return pruningLine("assistant", `"uuid":"`+uuid+`"`, extra,
		`"message":{"role":"assistant","model":"<synthetic>","content":`+content+`}`)
}

func prunePrompt(uuid, text string) string {
	return pruningLine("user", `"uuid":"`+uuid+`"`, `"message":{"role":"user","content":`+quote(text)+`}`)
}

func pruningLine(typ string, extra ...string) string {
	parts := []string{`"type":"` + typ + `"`}
	for _, e := range extra {
		if e = strings.TrimSuffix(e, ","); e != "" {
			parts = append(parts, e)
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// waitPolling waits until the node has the plugin's poll waiting.
func waitPolling(t *testing.T, n *Node, session string) {
	t.Helper()
	waitFor(t, "the plugin's poll", func() bool {
		n.ccPlugins.Mu.Lock()
		defer n.ccPlugins.Mu.Unlock()
		s := n.ccPlugins.Sessions[session]
		return s != nil && s.Poll != nil
	})
}

func findTranscript(t *testing.T, home, id string) string {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", id+".jsonl"))
	if len(found) != 1 {
		t.Fatalf("transcript of %s: %v", id, found)
	}
	return found[0]
}

func controlTranscript(t *testing.T, f *cliFixture, id string) {
	t.Helper()
	// The fake claude emits events without writing a transcript. Give session listing the same
	// transcript presence it has in production; saved settings must override even old transcript metadata.
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.n.mu.Lock()
	f.n.localTranscripts.Paths().SetNow(id, path)
	f.n.mu.Unlock()
}

// driftLines is a Claude transcript that starts in start and goes on in later after a `cd`, as Claude Code writes
// it, padded past the offline scan's smallest transcript.
func driftLines(start, later string) string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	return strings.Join([]string{
		`{"type":"user","uuid":"u1","timestamp":"2026-11-09T01:00:00Z","cwd":` + q(start) + `,"message":{"role":"user","content":"look at the skill"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"2026-11-09T01:00:02Z","cwd":` + q(start) + `,"message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cd ` + later + `"}}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a1","timestamp":"2026-11-09T01:00:03Z","cwd":` + q(later) + `,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":""}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"2026-11-09T01:00:05Z","cwd":` + q(later) + `,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
		strings.Repeat(" ", 4096),
	}, "\n") + "\n"
}

// writeDrift writes driftLines(start, later) as session id under the projects directory Claude Code keeps for start.
func writeDrift(t *testing.T, home, id, start, later string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", nonAlnum.ReplaceAllString(start, "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(driftLines(start, later)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// writeRefusalTranscript puts lines as conversation id's transcript on n.
func writeRefusalTranscript(t *testing.T, n *Node, id string, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.localTranscripts.Paths().SetNow(id, path)
	return path
}

// rowOf is session id's row in a fresh list.
func rowOf(t *testing.T, n *Node, id string) proto.Session {
	t.Helper()
	for _, s := range listSessions(t, n) {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("%s is not listed", id)
	return proto.Session{}
}

// finishedTurn is a transcript whose last turn ended an hour ago: an idle agent with nothing in the background.
func finishedTurn(cwd string) []string {
	return []string{`{"type":"user","cwd":"` + cwd + `","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]},"uuid":"a1","parentUuid":"u1"}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","durationMs":1000}`}
}

// longTurn is finishedTurn with a reply long enough for the transcript to be listed once nothing runs it (an offline
// row: a transcript under 2 KB is a probe's, scanOffline).
func longTurn(cwd string) []string {
	return []string{`{"type":"user","cwd":"` + cwd + `","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("hello ", 500) + `"}]},"uuid":"a1","parentUuid":"u1"}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","durationMs":1000}`}
}

func paneRow(t *testing.T, n *Node, id string) proto.Session {
	t.Helper()
	for _, s := range n.listing().List(context.Background(), false) {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("no row for %s", id)
	return proto.Session{}
}

// contentOf is a message's content as it goes into Claude Code.
func contentOf(blocks []map[string]any) agentexec.MessageContent {
	b, _ := json.Marshal(blocks)
	return agentexec.MessageContent(b)
}
