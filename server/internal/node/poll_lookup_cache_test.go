package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

const pollAgyFirst = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Check"}` + "\n" +
	`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":100,"output_tokens":10,"content":"First"}` + "\n"
const pollAgySecond = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":200,"output_tokens":20,"content":"Second"}` + "\n"
const pollAgyRewrite = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":300,"output_tokens":30,"content":"Second"}` + "\n"

func TestSessionListMatchesColdAgyMetadata(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	first := agyTestFile(t, n.agyDataRoot(), agyTestID, pollAgyFirst)
	second := agyTestFile(t, n.agyDataRoot(), agyOtherTestID, pollAgyFirst+pollAgySecond)
	old := time.Now().Add(-time.Hour)
	for i, file := range []string{first, second} {
		at := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID), agyTestAgent("w1:p2", home, agyOtherTestID))
	n.mu.Lock()
	n.agyMetas = nil
	n.mu.Unlock()
	list := func() string {
		t.Helper()
		rows := n.sessionList(context.Background(), false)
		if len(rows) != 2 || rows[0].OutputTokensValue() != 30 || rows[1].OutputTokensValue() != 10 {
			t.Fatalf("expected both transcript-backed rows in newest-first order: %+v", rows)
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	cold := list()
	if warm := list(); warm != cold {
		t.Fatalf("session rows changed on a warm pass\n got %s\nwant %s", warm, cold)
	}
}

func TestAgyMetaCacheRevalidatesExportsAndDropsMissingConversation(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	compact := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	full := filepath.Join(dir, "brain", agyTestID, agyFullTranscriptPath)
	key := filepath.Join(dir, agyTestID)
	stamp := func(file string, age time.Duration) {
		t.Helper()
		at := now.Add(-age)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	check := func(output int, selected string) *agyMetaEntry {
		t.Helper()
		meta, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath)
		cached := n.cachedAgyMeta(key)
		if !ok || meta.outputTokens != output || cached == nil || cached.path != selected {
			t.Fatalf("metadata: output %d, readable %t, cache %+v; want %d from %q", meta.outputTokens, ok, cached, output, selected)
		}
		return cached
	}
	stamp(compact, 10*time.Minute)
	first := check(10, agyTranscriptPath)
	if got := check(10, agyTranscriptPath); (runtime.GOOS == "linux" || runtime.GOOS == "darwin") &&
		(first.dirs[0] == nil || got != first) {
		t.Fatal("an unchanged export missed the validated metadata cache")
	}

	agyTestAppend(t, compact, pollAgySecond)
	stamp(compact, 10*time.Minute) // Size alone invalidates an append.
	check(30, agyTranscriptPath)
	agyTestWrite(t, compact, pollAgyFirst+pollAgyRewrite)
	stamp(compact, 9*time.Minute) // This rewrite has the same size.
	check(40, agyTranscriptPath)

	if err := os.Rename(compact, full); err != nil {
		t.Fatal(err)
	}
	check(40, agyFullTranscriptPath)
	check(40, agyFullTranscriptPath)
	agyTestWrite(t, compact, pollAgyFirst)
	stamp(compact, 8*time.Minute)
	check(10, agyTranscriptPath)
	if err := os.RemoveAll(filepath.Join(dir, "brain", agyTestID)); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); ok || n.cachedAgyMeta(key) != nil {
		t.Fatal("a removed conversation is still readable or cached")
	}
}

func TestAgyMetaCacheRejectsEscapingLogsLink(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	file := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	now := time.Now()
	old := now.Add(-time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); !ok {
		t.Fatal("could not warm the cache")
	}
	logs, outside := filepath.Dir(file), filepath.Join(t.TempDir(), "logs")
	if err := os.Rename(logs, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, logs); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	// The link exposes the very same file and stamp at the original pathname.
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); ok {
		t.Fatal("cached metadata was available through an escaping directory link")
	}
}

// BenchmarkSessionPollLookups compares the affected stages of one round over shared Codex homes and warm exports.
func BenchmarkSessionPollLookups(b *testing.B) {
	b.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, conversations := agyScaleNode(b, 20, 6)
	n.codices = newCodexRegistry()
	home := n.codexHome()
	if err := os.Mkdir(home, 0o700); err != nil {
		b.Fatal(err)
	}
	n.codices.blockedDirs = []string{home}
	dir, now := n.agyDataRoot(), time.Now()
	for _, id := range conversations {
		if _, ok := n.agyTranscriptMetaIn(dir, id, now, agyTranscriptPath); !ok {
			b.Fatal("could not warm the cache")
		}
	}
	for _, name := range []string{"per-row", "cached"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var pass *codexListPass
				if name == "cached" {
					pass = newCodexListPass()
				}
				for range 400 {
					if n.codexDirBlockedIn(home, pass) {
						b.Fatal("default home was blocked")
					}
				}
				for _, id := range conversations {
					var ok bool
					if pass == nil {
						key := filepath.Join(dir, id)
						_, ok = n.readAgyTranscriptMeta(dir, id, now, agyTranscriptPath, key, n.cachedAgyMeta(key), agyMetaFiles{})
					} else {
						_, ok = n.agyTranscriptMetaIn(dir, id, now, agyTranscriptPath)
					}
					if !ok {
						b.Fatal("unreadable export")
					}
				}
			}
		})
	}
}
