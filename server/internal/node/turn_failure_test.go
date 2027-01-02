package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Claude Code's own record of a usage limit (2.1.282's lines, trimmed; #1710): the reply it writes for the refused
// request, with the account's quota, and its notice that it goes on by itself at the reset.
const (
	claudeLimitPrompt = `{"type":"user","uuid":"u1","parentUuid":null,"isSidechain":false,"timestamp":"2026-01-01T12:10:00Z","message":{"role":"user","content":"run the checks"}}`
	claudeLimitWork   = `{"type":"assistant","uuid":"a1","parentUuid":"u1","isSidechain":false,"timestamp":"2026-01-01T12:10:04Z","message":{"id":"m1","model":"claude-opus-5-5","role":"assistant","content":[{"type":"thinking","thinking":"first the checks"}]}}`
	claudeLimitLine   = `{"type":"assistant","uuid":"e1","parentUuid":"a1","isSidechain":false,"timestamp":"2026-01-01T12:14:24Z","message":{"id":"m2","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"You've hit your session limit · resets 4:20pm (UTC)"}]},` +
		`"quotaLimits":{"status":"rejected","resetsAt":1767284400,"rateLimitType":"five_hour"},"error":"rate_limit","isApiErrorMessage":true,"apiErrorStatus":429}`
	claudeLimitNotice = `{"type":"system","subtype":"informational","level":"notice","uuid":"n1","parentUuid":"e1","isSidechain":false,"timestamp":"2026-01-01T12:14:24Z","content":"Usage limit reached · continuing automatically at 4:20pm · esc or type to cancel"}`
	claudeLimitEnd    = `{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"n1","isSidechain":false,"timestamp":"2026-01-01T12:14:25Z","durationMs":265000}`
)

var claudeLimitReset = time.Date(2026, 1, 1, 16, 20, 0, 0, time.UTC)

func writeBody(t *testing.T, path, body string) os.FileInfo {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func writeLines(t *testing.T, path string, lines []string) os.FileInfo {
	t.Helper()
	return writeBody(t, path, strings.Join(lines, "\n")+"\n")
}

// The quick read carries Claude Code's limit with its reset and promise. A prompt line too big to parse (a long task
// notification, a long paste) still starts a turn: a wake keeps the promise, a message takes it back.
func TestQuickMetaClaudeUsageLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{claudeLimitPrompt, claudeLimitWork, claudeLimitLine, claudeLimitNotice, claudeLimitEnd}
	m := metadata.Read(path, writeLines(t, path, lines))
	want := metadata.Failure{Text: "You've hit your session limit · resets 4:20pm (UTC)", Kind: proto.TurnErrorUsageLimit,
		ResetsAt: claudeLimitReset, Resumes: true, AfterWork: true}
	if m.Failure() != want {
		t.Fatalf("the limit: %+v, want %+v", m.Failure(), want)
	}
	big := strings.Repeat("x", 9<<10)
	lines = append(lines, `{"type":"user","uuid":"w1","parentUuid":"d1","isSidechain":false,"timestamp":"2026-01-01T12:15:00Z","origin":{"kind":"task-notification"},`+
		`"message":{"role":"user","content":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n<result>`+big+`</result>\n</task-notification>"}}`)
	if m := metadata.Read(path, writeLines(t, path, lines)); m.Failure() != (metadata.Failure{Resumes: true}) {
		t.Fatalf("a big wake: %+v", m.Failure())
	}
	lines = append(lines, strings.Replace(claudeLimitLine, `"uuid":"e1","parentUuid":"a1"`, `"uuid":"e2","parentUuid":"w1"`, 1))
	again := want
	again.AfterWork = false
	if m := metadata.Read(path, writeLines(t, path, lines)); m.Failure() != again {
		t.Fatalf("refused again: %+v, want %+v", m.Failure(), again)
	}
	lines = append(lines, `{"type":"user","uuid":"u2","parentUuid":"e2","isSidechain":false,"timestamp":"2026-01-01T12:16:00Z","message":{"role":"user","content":"go on `+big+`"}}`)
	if m := metadata.Read(path, writeLines(t, path, lines)); m.Failure() != (metadata.Failure{}) {
		t.Fatalf("a long message: %+v", m.Failure())
	}
}

// A Claude pane's row says the limit, its reset and the promise; a read made stale by a write since says no error for
// the few seconds until the next (as for a Codex rollout, #2185), but keeps the promise: nothing types into it then.
func TestClaudePaneUsageLimitRow(t *testing.T) {
	const id = "0d000000-0000-4000-8000-000000001710"
	p := filepath.Join(t.TempDir(), id+".jsonl")
	lines := []string{claudeLimitPrompt, claudeLimitWork, claudeLimitLine, claudeLimitNotice, claudeLimitEnd}
	writeLines(t, p, lines)
	sim := newClaudeSim(simPrompt{"run the checks", noCode})
	n := rewindNode(t, sim, "claude", proto.StatusIdle)
	seedLiveAgents(n, map[string]host.Agent{id: n.panes.View().Agent("s1")})
	n.localTranscripts.Paths().Replace(map[string]string{id: p}, nil)
	n.transcriptMetaCache.ClearMetaAndScans()
	n.localTranscripts.Files().Replace(map[string]*transcript.File{})
	n.watchBook.ReplaceActive(map[string]*stream.Watch[watchCLI]{})
	row := func() proto.Session {
		t.Helper()
		for _, s := range n.listing().List(context.Background(), false) {
			if s.SessionID == id {
				return s
			}
		}
		t.Fatal("no row")
		return proto.Session{}
	}
	s := row()
	if s.TurnErrorKind != proto.TurnErrorUsageLimit || s.TurnErrorResetsAt == nil || !s.TurnErrorResetsAt.Equal(claudeLimitReset) ||
		!s.TurnErrorResumes || !s.TurnErrorAfterWork || !strings.HasPrefix(s.TurnError, "You've hit your session limit") {
		t.Fatalf("the limit: %q %q %v resumes %v after work %v", s.TurnError, s.TurnErrorKind, s.TurnErrorResetsAt, s.TurnErrorResumes, s.TurnErrorAfterWork)
	}
	lines = append(lines, `{"type":"system","subtype":"away_summary","uuid":"s1","parentUuid":"d1","timestamp":"2026-01-01T12:20:00Z","content":"recap"}`)
	writeLines(t, p, lines) // within metaMinInterval: the last read stands, without its error
	if s := row(); s.TurnError != "" || s.TurnErrorKind != "" || s.TurnErrorResetsAt != nil || !s.TurnErrorResumes || s.TurnErrorAfterWork {
		t.Fatalf("a stale read: %q %q %v resumes %v after work %v", s.TurnError, s.TurnErrorKind, s.TurnErrorResetsAt, s.TurnErrorResumes, s.TurnErrorAfterWork)
	}
}

// A Codex pane whose rollout's latest turn ran into the usage limit: the reset is when the full window of its rate
// limits resets, not the message's "try again at" (no time zone).
func TestCodexPaneUsageLimit(t *testing.T) {
	n, _, _, _ := daemonPane(t)
	limited := append(append([]string{}, turnAfterTurn[:3]...), event("task_started"),
		`{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a2","content":[{"type":"Text","text":"running the checks"}]}}}`,
		`{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex",`+
			`"primary":{"used_percent":100.0,"window_minutes":300,"resets_at":1767286800},"secondary":{"used_percent":40.0,"window_minutes":10080,"resets_at":1767690000}}}}`,
		`{"timestamp":"2026-01-01T00:00:04Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t2","last_agent_message":null,`+
			`"error":{"message":"You've hit your usage limit. Try again at 5:00 PM.","codex_error_info":"usage_limit_exceeded"}}}`)
	at := time.Now()
	writeRollout(t, n.home, remoteRaw, n.home, at, at, limited...)
	s := paneRow(t, n, remoteRaw)
	if s.TurnErrorKind != proto.TurnErrorUsageLimit || s.TurnErrorResetsAt == nil ||
		!s.TurnErrorResetsAt.Equal(time.Date(2026, 1, 1, 17, 0, 0, 0, time.UTC)) || !s.TurnErrorAfterWork || s.TurnErrorResumes {
		t.Fatalf("usage limit: %q %q %v after work %v resumes %v", s.TurnError, s.TurnErrorKind, s.TurnErrorResetsAt, s.TurnErrorAfterWork, s.TurnErrorResumes)
	}
}

// What an app-server says of a failed turn comes before the rollout read has it; the reset and the work come from the
// rollout when it already has that failure.
func TestReportedTurnFailure(t *testing.T) {
	rollout := metadata.Failure{Text: "You've hit your usage limit.", Kind: proto.TurnErrorUsageLimit, ResetsAt: claudeLimitReset, AfterWork: true}
	var s proto.Session
	metadata.Reported("You've hit your usage limit.", proto.TurnErrorUsageLimit, rollout).Set(&s)
	if s.TurnErrorKind != proto.TurnErrorUsageLimit || s.TurnErrorResetsAt == nil || !s.TurnErrorResetsAt.Equal(claudeLimitReset) || !s.TurnErrorAfterWork {
		t.Fatalf("with the rollout's: %+v", s)
	}
	metadata.Reported("unexpected status 503", proto.TurnErrorTransient, rollout).Set(&s)
	if s.TurnError != "unexpected status 503" || s.TurnErrorResetsAt != nil || s.TurnErrorAfterWork {
		t.Fatalf("another failure: %+v", s)
	}
	metadata.Reported("You've hit your usage limit.", proto.TurnErrorUsageLimit, metadata.Failure{}).Set(&s)
	if s.TurnErrorResetsAt != nil {
		t.Fatalf("the rollout has not got it yet: %+v", s.TurnErrorResetsAt)
	}
}

// Claude Code says once that it goes on by itself; the wait's wakes write request lines of hundreds of KB, and the
// tail soon starts after the notice. What the last read found stands until a line in the tail takes it back (#1710).
// A newer turn retires the old error preview only once its own closing record confirms success. Starting a turn,
// receiving a reply without its closing record, or exiting then leaves the old failure visible; a newer failure replaces it.
func TestQuickMetaSuccessfulTurnRetiresOldErrorPreview(t *testing.T) {
	const (
		firstError = "API Error: Connection lost mid-response"
		newError   = "API Error: 503 no eligible upstream"
	)
	path := filepath.Join(t.TempDir(), "s.jsonl")
	prompt := func(id, parent, at string) string {
		return `{"type":"user","uuid":"` + id + `","parentUuid":"` + parent + `","timestamp":"` + at + `","message":{"role":"user","content":"continue"}}`
	}
	failure := func(id, parent, at, text string) string {
		return `{"type":"assistant","uuid":"` + id + `","parentUuid":"` + parent + `","timestamp":"` + at + `","isApiErrorMessage":true,"error":"server_error","message":{"id":"m-` + id + `","model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}`
	}
	end := func(id, parent, at string) string {
		return `{"type":"system","subtype":"turn_duration","uuid":"` + id + `","parentUuid":"` + parent + `","timestamp":"` + at + `","durationMs":10}`
	}
	lines := []string{
		prompt("u1", "", "2026-01-01T12:00:00Z"),
		failure("e1", "u1", "2026-01-01T12:00:01Z", firstError),
		end("d1", "e1", "2026-01-01T12:00:02Z"),
	}
	row := func(m metadata.Meta) proto.Session {
		s := proto.Session{LastText: metadata.Snippet(m.Tail().LastText)}
		m.Failure().Set(&s)
		return s
	}
	m := metadata.Read(path, writeLines(t, path, lines))
	if got := row(m); got.TurnError != firstError || got.LastText != firstError {
		t.Fatalf("the current failure: %+v", got)
	}

	lines = append(lines,
		`{"type":"api-request-blob","content":"`+strings.Repeat("x", metadata.QuickTail)+`"}`,
		prompt("u2", "d1", "2026-01-01T12:01:00Z"))
	m = metadata.Read(path, writeLines(t, path, lines))
	if got := row(m); got.LastText != firstError || !m.Tail().ClaudeTurn || m.Tail().TurnClosed {
		t.Fatalf("a turn still running became a success: row %+v, meta %+v", got, m)
	}

	lines = append(lines, `{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"2026-01-01T12:01:01Z","message":{"id":"m-a2","model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"BOTMUX_NOTHING_TO_SEND"}]}}`)
	m = metadata.Read(path, writeLines(t, path, lines))
	if got := row(m); got.LastText != firstError || !m.Tail().ClaudeTurn || m.Tail().TurnClosed {
		t.Fatalf("an unclosed reply became a success: row %+v, meta %+v", got, m)
	}

	lines = append(lines,
		`{"type":"api-request-blob","content":"`+strings.Repeat("x", metadata.QuickTail)+`"}`,
		end("d2", "a2", "2026-01-01T12:01:02Z"))
	st := writeLines(t, path, lines)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m = metadata.Read(path, st)
	if got := row(m); got.TurnError != "" || got.LastText != "" || m.Tail().Answer != "" {
		t.Fatalf("the successful turn kept the old failure: row %+v, answer %q, meta %+v", got, m.Tail().Answer, m)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) || !strings.Contains(string(after), firstError) {
		t.Fatal("reading the successful turn rewrote the historical error")
	}

	lines = append(lines, `{"type":"api-request-blob","content":"`+strings.Repeat("x", metadata.QuickTail)+`"}`)
	m = metadata.Read(path, writeLines(t, path, lines))
	if got := row(m); got.TurnError != "" || got.LastText != "" {
		t.Fatalf("a later read recovered the retired failure beyond the tail: %+v", got)
	}

	lines = append(lines, `{"type":"user","uuid":"u-large","parentUuid":"d2","timestamp":"2026-01-01T12:01:30Z","message":{"role":"user","content":"`+strings.Repeat("p", 9<<10)+`"}}`)
	m = metadata.Read(path, writeLines(t, path, lines))
	if got := row(m); got.LastText != firstError || !m.Tail().ClaudeTurn || m.Tail().TurnClosed {
		t.Fatalf("a large unclosed prompt became a success: row %+v, meta %+v", got, m)
	}

	lines = append(lines,
		prompt("u3", "u-large", "2026-01-01T12:02:00Z"),
		failure("e3", "u3", "2026-01-01T12:02:01Z", newError),
		end("d3", "e3", "2026-01-01T12:02:02Z"))
	m = metadata.Read(path, writeLines(t, path, lines))
	if got := row(m); got.TurnError != newError || got.LastText != newError {
		t.Fatalf("the newer failure did not replace the old one: %+v", got)
	}
}

func TestQuickMetaSuccessfulTurnKeepsOrdinaryReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T12:00:00Z","message":{"role":"user","content":"continue"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","message":{"id":"m-a1","model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"Recovered normally"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","timestamp":"2026-01-01T12:00:02Z","durationMs":10}`,
	}
	assertReply := func(t *testing.T, m metadata.Meta) {
		t.Helper()
		if m.Tail().LastText != "Recovered normally" || nodeassistant.AnswerText(m.Tail().Answer, m.Tail().LastText) != "Recovered normally" {
			t.Fatalf("the ordinary reply was not kept: last %q, answer %q", m.Tail().LastText, nodeassistant.AnswerText(m.Tail().Answer, m.Tail().LastText))
		}
	}
	m := metadata.Read(path, writeLines(t, path, lines))
	assertReply(t, m)

	lines = append(lines, `{"type":"api-request-blob","content":"`+strings.Repeat("x", metadata.QuickTail)+`"}`)
	m = metadata.Read(path, writeLines(t, path, lines))
	assertReply(t, m)
}

func TestQuickMetaSinceSuccessfulTurnRetiresKeptErrorPreview(t *testing.T) {
	const firstError = "API Error: Connection lost mid-response"
	prompt := func(id string) string {
		return `{"type":"user","uuid":"` + id + `","timestamp":"2026-01-01T12:00:00Z","message":{"role":"user","content":"continue"}}`
	}
	end := `{"type":"system","subtype":"turn_duration","uuid":"d2","parentUuid":"u2","timestamp":"2026-01-01T12:01:02Z","durationMs":10}`
	for _, c := range []struct {
		name    string
		reply   bool
		success bool
	}{
		{name: "the reply closed", reply: true, success: true},
		{name: "the turn closed without a model reply"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			lines := []string{
				prompt("u1"),
				`{"type":"assistant","uuid":"e1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","isApiErrorMessage":true,"error":"server_error","message":{"id":"m-e1","model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"` + firstError + `"}]}}`,
				`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"e1","timestamp":"2026-01-01T12:00:02Z","durationMs":10}`,
				`{"type":"api-request-blob","content":"` + strings.Repeat("x", metadata.QuickTail) + `"}`,
			}
			prev := metadata.ReadSince(path, writeLines(t, path, lines), metadata.Meta{})
			if prev.Tail().LastText != firstError {
				t.Fatalf("setup lost the failure preview: %q", prev.Tail().LastText)
			}

			lines = append(lines, prompt("u2"))
			if c.reply {
				lines = append(lines, `{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"2026-01-01T12:01:01Z","message":{"id":"m-a2","model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"BOTMUX_NOTHING_TO_SEND"}]}}`)
			}
			lines = append(lines, `{"type":"api-request-blob","content":"`+strings.Repeat("x", metadata.QuickTail)+`"}`)
			prev = metadata.ReadSince(path, writeLines(t, path, lines), prev)
			if prev.Tail().LastText != firstError || prev.Tail().TurnClosed {
				t.Fatalf("the unclosed turn changed the failure: last %q, closed %v", prev.Tail().LastText, prev.Tail().TurnClosed)
			}

			lines = append(lines, end)
			got := metadata.ReadSince(path, writeLines(t, path, lines), prev)
			if c.success && (got.Tail().LastText != "" || got.Tail().Answer != "") {
				t.Fatalf("the incremental close kept the old failure: last %q, answer %q", got.Tail().LastText, got.Tail().Answer)
			}
			if !c.success && got.Tail().LastText != firstError {
				t.Fatalf("a close without a model reply retired the failure: %q", got.Tail().LastText)
			}
		})
	}
}

func TestQuickMetaKeepsTheResumeNoticeOutOfTheTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{claudeLimitPrompt, claudeLimitWork, claudeLimitLine, claudeLimitNotice, claudeLimitEnd}
	m := metadata.ReadSince(path, writeLines(t, path, lines), metadata.Meta{})
	if !m.Failure().Resumes {
		t.Fatalf("the notice: %+v", m.Failure())
	}
	blob := `{"type":"api-request-blob","content":"` + strings.Repeat("x", metadata.QuickTail) + `"}`
	wake := `{"type":"user","uuid":"w1","parentUuid":"d1","isSidechain":false,"timestamp":"2026-01-01T12:15:00Z","origin":{"kind":"task-notification"},` +
		`"message":{"role":"user","content":"<task-notification>\n<task-id>b1</task-id>\n<tool-use-id>toolu_1</tool-use-id>\n<status>completed</status>\n` +
		`<summary>Background command \"make check\" completed (exit code 0)</summary>\n</task-notification>"}}`
	refused := strings.Replace(claudeLimitLine, `"uuid":"e1","parentUuid":"a1"`, `"uuid":"e2","parentUuid":"w1"`, 1)
	lines = append(lines, blob, wake, refused)
	if m = metadata.ReadSince(path, writeLines(t, path, lines), m); m.Failure().Kind != proto.TurnErrorUsageLimit || !m.Failure().Resumes {
		t.Fatalf("the notice out of the tail: %+v", m.Failure())
	}
	if fresh := metadata.ReadSince(path, writeLines(t, path, lines), metadata.Meta{}); fresh.Failure().Resumes {
		t.Fatalf("no earlier read, yet resumes: %+v", fresh.Failure()) // nothing to go by: Persona may continue it
	}
	typed := `{"type":"user","uuid":"u2","parentUuid":"e2","isSidechain":false,"timestamp":"2026-01-01T12:16:00Z","message":{"role":"user","content":"go on"}}`
	again := strings.Replace(claudeLimitLine, `"uuid":"e1","parentUuid":"a1"`, `"uuid":"e3","parentUuid":"u2"`, 1)
	lines = append(lines, typed, again)
	if m = metadata.ReadSince(path, writeLines(t, path, lines), m); m.Failure().Kind != proto.TurnErrorUsageLimit || m.Failure().Resumes {
		t.Fatalf("a message typed cancels it: %+v", m.Failure())
	}
}

func TestUpstreamUnavailableStreakAndReported(t *testing.T) {
	// Single plain 503 via reported() must not double-count or set upstream_unavailable; explicit pool exhaustion sets it at once.
	var s proto.Session
	metadata.Reported("unexpected status 503 Service Unavailable", proto.TurnErrorTransient,
		metadata.Failure{Text: "unexpected status 503 Service Unavailable", Kind: proto.TurnErrorTransient}).Set(&s)
	if s.TurnErrorCode != "" {
		t.Fatalf("single reported 503 got code %q", s.TurnErrorCode)
	}
	metadata.Reported("unexpected status 503: no eligible upstream account", proto.TurnErrorTransient, metadata.Failure{}).Set(&s)
	if s.TurnErrorCode != proto.TurnErrorUpstreamUnavailable {
		t.Fatalf("reported pool exhaustion got code %q", s.TurnErrorCode)
	}

	// Incremental bgScan carries a two-turn 503 streak across a quickTail-sized request blob between the two failed turns.
	path := filepath.Join(t.TempDir(), "s.jsonl")
	n := &Node{}
	prompt := func(id string) string {
		return `{"type":"user","uuid":"` + id + `","timestamp":"2026-01-01T12:00:00Z","message":{"role":"user","content":"continue"}}`
	}
	fail503 := func(id string) string {
		return `{"type":"assistant","uuid":"` + id + `","timestamp":"2026-01-01T12:00:01Z","isApiErrorMessage":true,"error":"server_error","apiErrorStatus":503,"message":{"id":"m-` + id + `","model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: 503 Service Unavailable"}]}}`
	}
	end := func(id, parent string) string {
		return `{"type":"system","subtype":"turn_duration","uuid":"` + id + `","parentUuid":"` + parent + `","timestamp":"2026-01-01T12:00:02Z","durationMs":10}`
	}
	lines := []string{prompt("u1"), fail503("e1"), end("d1", "e1")}
	st := writeLines(t, path, lines)
	if m := n.metadata().Fresh(path, st); m.Failure().Code != "" {
		t.Fatalf("turn 1 code = %q, want empty", m.Failure().Code)
	}
	lines = append(lines,
		`{"type":"api-request-blob","content":"`+strings.Repeat("x", metadata.QuickTail)+`"}`,
		prompt("u2"), fail503("e2"), end("d2", "e2"))
	st = writeLines(t, path, lines)
	if m := n.metadata().Fresh(path, st); m.Failure().Code != proto.TurnErrorUpstreamUnavailable {
		t.Fatalf("turn 2 across large blob: code = %q, want %q", m.Failure().Code, proto.TurnErrorUpstreamUnavailable)
	}

	// Appending trailing lines on a >quickTail Codex rollout or legacy cut-off transcript must not re-count the same single 503 turn.
	cxPath := filepath.Join(t.TempDir(), "rollout.jsonl")
	cxLines := []string{
		`{"timestamp":"2026-01-01T12:00:00Z","type":"session_meta","payload":{"id":"cx1","cwd":"/work"}}`,
		`{"timestamp":"2026-01-01T12:00:00Z","type":"padding","blob":"` + strings.Repeat("p", metadata.QuickTail) + `"}`,
		`{"timestamp":"2026-01-01T12:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"timestamp":"2026-01-01T12:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","error":{"message":"unexpected status 503 Service Unavailable","codex_error_info":"other"}}}`,
	}
	m1 := metadata.ReadSince(cxPath, writeLines(t, cxPath, cxLines), metadata.Meta{})
	if m1.Failure().Streak != 1 || m1.Failure().Code != "" {
		t.Fatalf("codex single 503 read 1: %+v", m1.Failure())
	}
	cxLines = append(cxLines, `{"timestamp":"2026-01-01T12:00:03Z","type":"event_msg","payload":{"type":"token_count","info":null}}`)
	m2 := metadata.ReadSince(cxPath, writeLines(t, cxPath, cxLines), m1)
	if m2.Failure().Streak != 1 || m2.Failure().Code != "" {
		t.Fatalf("codex single 503 after token_count append: %+v", m2.Failure())
	}

	legPath := filepath.Join(t.TempDir(), "legacy.jsonl")
	legLines := []string{
		`{"type":"api-request-blob","content":"` + strings.Repeat("q", metadata.QuickTail) + `"}`,
		prompt("ul1"),
		`{"type":"assistant","uuid":"le1","timestamp":"2026-01-01T12:00:01Z","message":{"id":"m-le1","model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"API Error: 503 Service Unavailable"}]}}`,
		end("ld1", "le1"),
	}
	lm1 := metadata.ReadSince(legPath, writeLines(t, legPath, legLines), metadata.Meta{})
	if lm1.Failure().Streak != 1 || lm1.Failure().Code != "" {
		t.Fatalf("legacy cut-off read 1: %+v", lm1.Failure())
	}
	legLines = append(legLines, `{"type":"custom-title","customTitle":"renamed"}`)
	lm2 := metadata.ReadSince(legPath, writeLines(t, legPath, legLines), lm1)
	if lm2.Failure().Streak != 1 || lm2.Failure().Code != "" {
		t.Fatalf("legacy cut-off after metadata append: %+v", lm2.Failure())
	}
}
