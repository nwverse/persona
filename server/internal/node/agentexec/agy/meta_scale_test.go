package agy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

// A node with many Antigravity conversations (hundreds on a long-lived computer) sweeps every one of them on each
// one-second list rebuild. These fixtures reproduce that scale.

const scaleConversations = 463

// scaleTranscript is a plausible native export: planner turns with usage and tool calls, tool output, and
// system messages, steps of them.
func scaleTranscript(steps int, marker string) string {
	var b strings.Builder
	body := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 40)
	for i := 0; i < steps; i++ {
		switch i % 3 {
		case 0:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"PLANNER_RESPONSE","created_at":"2026-06-01T10:00:%02dZ","model":"gemini-3-pro","input_tokens":%d,"output_tokens":%d,"cache_read_tokens":100,"content":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la"}}]}`+"\n",
				i, i%60, 1000+i, 10+i, marker+body)
		case 1:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"GENERIC","created_at":"2026-06-01T10:00:%02dZ","content":%q}`+"\n", i, i%60, body)
		default:
			fmt.Fprintf(&b, `{"step_index":%d,"type":"SYSTEM_MESSAGE","created_at":"2026-06-01T10:00:%02dZ","content":%q}`+"\n", i, i%60, body+body)
		}
	}
	return b.String()
}

// scaleExports writes conversations exports of steps each, all last written an hour ago.
func scaleExports(tb testing.TB, conversations, steps int) (l *Local, dir string, ids []string) {
	tb.Helper()
	dir = tb.TempDir()
	old := time.Now().Add(-time.Hour)
	raw := scaleTranscript(steps, "A")
	for i := range conversations {
		id := fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i)
		ids = append(ids, id)
		if err := os.Chtimes(writeExport(tb, dir, id, raw), old, old); err != nil {
			tb.Fatal(err)
		}
	}
	return &Local{}, dir, ids
}

// TestAgyTranscriptMetaSweepStaysCached pins that a list rebuild over more conversations than the old cache held
// reads each unchanged transcript once, not on every rebuild: the second sweep must answer from the cache. The files
// are rewritten in place with the same size and time, so only a re-read could see the new content.
func TestAgyTranscriptMetaSweepStaysCached(t *testing.T) {
	l, dir, ids := scaleExports(t, scaleConversations, 6)
	first := make([]int, len(ids))
	for i, id := range ids {
		meta, ok := l.ReadMeta(dir, id, time.Now().UTC(), agytranscript.TranscriptPath)
		if !ok || meta.OutputTokens() == 0 {
			t.Fatalf("conversation %d unread: %+v", i, meta)
		}
		first[i] = int(meta.ContextTokens())
	}
	// Same size, same modification time, different token counts.
	replaced := strings.ReplaceAll(scaleTranscript(6, "A"), `"cache_read_tokens":100,`, `"cache_read_tokens":900,`)
	for _, id := range ids {
		file := filepath.Join(dir, "brain", id, agytranscript.TranscriptPath)
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(replaced), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range ids {
		meta, ok := l.ReadMeta(dir, id, time.Now().UTC(), agytranscript.TranscriptPath)
		if !ok || int(meta.ContextTokens()) != first[i] {
			t.Fatalf("conversation %d of %d was read again on the second sweep (context %d, was %d)", i, len(ids), meta.ContextTokens(), first[i])
		}
	}
}

// BenchmarkAgyTranscriptMetaSweep is one list rebuild's metadata pass over a computer's Antigravity conversations,
// after the first rebuild warmed the cache.
func BenchmarkAgyTranscriptMetaSweep(b *testing.B) {
	l, dir, ids := scaleExports(b, scaleConversations, 300)
	for _, id := range ids {
		l.ReadMeta(dir, id, time.Now().UTC(), agytranscript.TranscriptPath)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, id := range ids {
			if _, ok := l.ReadMeta(dir, id, time.Now().UTC(), agytranscript.TranscriptPath); !ok {
				b.Fatal("unread")
			}
		}
	}
}

// BenchmarkAgyMetaRootedRead is the same pass without the quick stat of the directory chain: each conversation is opened
// through its data directory before the cache answers.
func BenchmarkAgyMetaRootedRead(b *testing.B) {
	l, dir, ids := scaleExports(b, 20, 6)
	now := time.Now().UTC()
	for _, id := range ids {
		if _, ok := l.ReadMeta(dir, id, now, agytranscript.TranscriptPath); !ok {
			b.Fatal("could not warm the cache")
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, id := range ids {
			key := metaKey(dir, id, agytranscript.TranscriptPath)
			if _, ok := l.readMeta(dir, id, now, agytranscript.TranscriptPath, key, l.cachedMeta(key), metaFiles{}); !ok {
				b.Fatal("unreadable export")
			}
		}
	}
}
