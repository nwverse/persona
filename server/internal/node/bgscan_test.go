package node

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeNamingMetadataIncremental(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	n := &Node{}
	padding := `{"type":"api-request-blob","data":"` + strings.Repeat("x", metadata.QuickTail+1) + `"}` + "\n"
	head := `{"type":"user","cwd":"/work/project","message":{"role":"user","content":"Fix the build"}}` + "\n" +
		`{"type":"custom-title","customTitle":"Claude Code"}` + "\n" +
		`{"type":"assistant","message":{"id":"a1","role":"assistant","content":[],"usage":{"input_tokens":1000,"output_tokens":20}}}` + "\n"
	writeFile(t, path, head+padding+`{"type":"ai-title","aiTitle":"Generated again"}`+"\n")
	read := func() metadata.Meta {
		t.Helper()
		m := n.transcriptMetaCache.Metas().Value(path)
		m = m.WithReadAt(time.Time{}) // advance the existing throttled refresh without waiting
		n.transcriptMetaCache.Metas().Put(path, m)
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return n.metadata().Read(path, st)
	}
	m := read()
	if m.Tail().Title != "Claude Code" || !m.Tail().TitleManual || m.Tail().TitleSource != "manual" || m.Tail().OutputTokens != 20 {
		t.Fatalf("historical metadata: title=%q manual=%v source=%q output=%d", m.Tail().Title, m.Tail().TitleManual, m.Tail().TitleSource, m.Tail().OutputTokens)
	}
	// An input/context change and repeated usage do not count as new generated output.
	appendLine(t, path, `{"type":"assistant","message":{"id":"a1","role":"assistant","content":[],"usage":{"input_tokens":8000,"output_tokens":20}}}`)
	if got := read().Tail().OutputTokens; got != 20 {
		t.Fatalf("repeated usage output=%d", got)
	}
	// Output counts even when a screenshot pushes the usage fields outside the scanner's first buffer.
	appendLine(t, path, `{"type":"assistant","message":{"id":"a2","role":"assistant","content":[{"type":"text","text":"`+
		strings.Repeat("x", 300<<10)+`"}],"usage":{"input_tokens":9000,"output_tokens":7}}}`)
	m = read()
	s := proto.Session{Title: m.Tail().Title}
	setContext(&s, m)
	if s.OutputTokensValue() != 27 || !s.TitleManual || s.TitleSource.String() != "manual" {
		t.Fatalf("session metadata: output=%d manual=%v source=%q", s.OutputTokensValue(), s.TitleManual, s.TitleSource)
	}
	before := listKey([]proto.Session{s})
	s.SetOutputTokens(int(s.OutputTokensValue()) + 1)
	if before == listKey([]proto.Session{s}) {
		t.Fatal("generated output did not change the published list key")
	}
	before = listKey([]proto.Session{s})
	s.TitleSource = proto.TitleSourceAuto
	if before == listKey([]proto.Session{s}) {
		t.Fatal("title provenance did not change the published list key")
	}
}

func TestNodeNamingMetadataSources(t *testing.T) {
	for _, tc := range []struct {
		name, rows, source string
		output             int
	}{
		{"automatic", `{"type":"ai-title","aiTitle":"Generated"}` + "\n", "auto", 0},
		{"prompt", `{"type":"user","cwd":"/work/project","message":{"role":"user","content":"Fix the build"}}` + "\n", "prompt", 0},
		{"codex", `{"type":"session_meta","payload":{"cwd":"/work/project"}}` + "\n" + `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":321},"last_token_usage":{"input_tokens":5000}}}}` + "\n", "", 321},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			writeFile(t, path, tc.rows)
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			n := &Node{}
			m := n.metadata().Read(path, st)
			s := proto.Session{Title: m.Tail().Title}
			metadata.Untitled(&s, m)
			setContext(&s, m)
			if s.TitleManual || s.TitleSource.String() != tc.source || int(s.OutputTokensValue()) != tc.output {
				t.Fatalf("source=%q manual=%v output=%d", s.TitleSource, s.TitleManual, s.OutputTokensValue())
			}
		})
	}
}

func TestToolOnlyTitleKeepsKnownPromptProvenance(t *testing.T) {
	s := proto.Session{Title: "◐ Claude Code"}
	setContext(&s, metadata.FromTail(transcripttail.QuickMeta{TitleSource: "prompt", OutputTokens: 10}))
	if s.TitleSource != proto.TitleSourcePrompt || s.OutputTokensValue() != 10 {
		t.Fatal("tool fallback lost its proved transcript provenance")
	}
	unknown := proto.Session{Title: "◐ Claude Code"}
	setContext(&unknown, metadata.Meta{})
	if unknown.TitleSource != proto.TitleSourceUnknown || unknown.TitleManual {
		t.Fatal("missing metadata implied known title provenance")
	}
}

func TestBackgroundEndedRetention(t *testing.T) {
	now := time.Now()
	recent, old := now.Add(-time.Hour), now.Add(-subagentlife.WorkflowKeep-time.Hour)
	n := &Node{}
	n.transcriptMetaCache.Scans().Replace(map[string]*metadata.Scan{"s": metadata.WithOutcomes([]proto.BackgroundTask{
		{ID: "old", Kind: "shell", EndedAt: &old},
		{ID: "recent", Kind: "shell", Status: "completed", EndedAt: &recent},
	})})
	ended := n.metadata().Ended("s")
	if len(ended) != 1 || ended[0].ID != "recent" {
		t.Fatalf("retained outcomes: %+v", ended)
	}
	path := filepath.Join(t.TempDir(), "cached.jsonl")
	writeFile(t, path, "{}\n")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	n.transcriptMetaCache.Metas().Replace(map[string]metadata.Meta{path: metadata.FromTail(transcripttail.QuickMeta{Size: st.Size(), Mtime: st.ModTime()}).WithReadAt(now).WithEnded([]proto.BackgroundTask{{ID: "old", EndedAt: &old}, {ID: "recent", EndedAt: &recent}})})
	if cached := n.metadata().Read(path, st).Ended(); len(cached) != 1 || cached[0].ID != "recent" {
		t.Fatalf("cached meta kept expired outcomes: %+v", cached)
	}
	var s proto.Session
	n.setBackground(&s, metadata.Meta{}.WithEnded(ended))
	if got := s.BackgroundEnded(); len(got) != 1 || got[0].ID != "recent" {
		t.Fatalf("session outcomes: %+v", got)
	}
	n.transcriptMetaCache.Scans().Put("s", metadata.PendingScan())
	if got := n.metadata().Ended("s"); got != nil {
		t.Fatalf("pending scan published outcomes: %+v", got)
	}
}

func TestUltracodeBackgroundScanRetainsEarlyState(t *testing.T) {
	n, home := testNode(t)
	n.transcriptMetaCache.ClearMetaAndScans()
	path := filepath.Join(home, "session.jsonl")
	on := []byte(`{"type":"attachment","timestamp":"2026-01-01T08:00:00Z","attachment":{"type":"ultra_effort_enter","reminderType":"full"}}` + "\n")
	filler := bytes.Repeat([]byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working"}]}}`+"\n"), metadata.QuickTail/64)
	if err := os.WriteFile(path, append(on, filler...), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() <= metadata.QuickTail {
		t.Fatal("fixture must place the toggle before the quick tail")
	}
	if tail := metadata.Read(path, st); tail.Tail().Ultracode != nil {
		t.Fatal("fixture accidentally left evidence in the head/tail read")
	}
	m := n.metadata().Read(path, st)
	if m.Tail().Ultracode == nil || !*m.Tail().Ultracode || m.Tail().UltracodeAt.Format(time.RFC3339) != "2026-01-01T08:00:00Z" {
		t.Fatalf("cold read lost early evidence: %+v", m)
	}
	appendLine := func(line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(line + "\n")
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		n.metadata().BackgroundTasks(path)
	}
	appendLine(`{"type":"attachment","timestamp":"2026-01-01T09:00:00Z","attachment":{"type":"ultra_effort_exit"}}`)
	if value, at := n.metadata().Ultracode(path); value == nil || *value || at.Hour() != 9 {
		t.Fatalf("appended off was not observed: %v at %v", value, at)
	}
	appendLine(`{"type":"attachment","timestamp":"2026-01-01T10:00:00Z","isSidechain":true,"attachment":{"type":"ultra_effort_enter","reminderType":"full"}}`)
	appendLine(`{"type":"attachment","timestamp":"2026-01-01T08:30:00Z","attachment":{"type":"ultra_effort_enter","reminderType":"sparse"}}`)
	if value, at := n.metadata().Ultracode(path); value == nil || *value || at.Hour() != 9 {
		t.Fatalf("sidechain or older evidence replaced off: %v at %v", value, at)
	}
}
