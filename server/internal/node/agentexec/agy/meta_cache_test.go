package agy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
	"pgregory.net/rapid"
)

const metaTestID = "11111111-2222-4333-8444-555555555555"

const metaFirst = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Check"}` + "\n" +
	`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":100,"output_tokens":10,"content":"First"}` + "\n"
const metaSecond = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":200,"output_tokens":20,"content":"Second"}` + "\n"
const metaRewrite = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":300,"output_tokens":30,"content":"Second"}` + "\n"

func writeTestFile(tb testing.TB, file, contents string) {
	tb.Helper()
	if err := os.WriteFile(file, []byte(contents), 0o600); err != nil {
		tb.Fatal(err)
	}
}

func appendTestFile(tb testing.TB, file, contents string) {
	tb.Helper()
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		tb.Fatal(err)
	}
	_, err = f.WriteString(contents)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		tb.Fatal(err, closeErr)
	}
}

// writeExport writes a conversation's compact export under the data directory root.
func writeExport(tb testing.TB, root, id, contents string) string {
	tb.Helper()
	file := filepath.Join(root, "brain", id, agytranscript.TranscriptPath)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		tb.Fatal(err)
	}
	writeTestFile(tb, file, contents)
	return file
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-time.After(20 * time.Millisecond)
	}
}

func settledExport(t *testing.T, dir string) (string, time.Time) {
	t.Helper()
	file := writeExport(t, dir, metaTestID, metaFirst)
	now := time.Now()
	old := now.Add(-time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	return file, now
}

func TestAgyMetaCacheRechecksDirectoryReadPermissions(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the directory probe is only used on Linux and macOS")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read directories without the owner read bit")
	}
	l := &Local{}
	dir := t.TempDir()
	file, now := settledExport(t, dir)
	brain := filepath.Join(dir, "brain")
	conversation := filepath.Join(brain, metaTestID)
	logs := filepath.Dir(file)
	for _, level := range []struct{ name, path string }{
		{"data-root", dir},
		{"brain", brain},
		{"conversation", conversation},
		{"system-generated", filepath.Dir(logs)},
		{"logs", logs},
	} {
		t.Run(level.name, func(t *testing.T) {
			read := func() (SessionMeta, bool) {
				return l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath)
			}
			if meta, ok := read(); !ok || meta.OutputTokens() != 10 {
				t.Fatalf("warm-up returned (%d, %t), want (10, true)", meta.OutputTokens(), ok)
			}
			cached := l.cachedMeta(filepath.Join(dir, metaTestID))
			if cached == nil || cached.dirs[0] == nil {
				t.Fatal("warm-up did not capture the directory chain")
			}
			t.Cleanup(func() {
				if err := os.Chmod(level.path, 0o700); err != nil {
					t.Error(err)
				}
			})
			if err := os.Chmod(level.path, 0o300); err != nil {
				t.Fatal(err)
			}
			files := probeMetaFiles(dir, metaTestID, agytranscript.TranscriptPath, false)
			if !cached.reusable(files.path, files.file, now) {
				t.Fatal("the export must remain stat-able and match the cached file")
			}
			if _, ok := read(); ok {
				t.Fatal("returned cached metadata after the directory became unreadable")
			}
			if err := os.Chmod(level.path, 0o700); err != nil {
				t.Fatal(err)
			}
			if meta, ok := read(); !ok || meta.OutputTokens() != 10 {
				t.Fatalf("permission restore returned (%d, %t), want (10, true)", meta.OutputTokens(), ok)
			}
		})
	}
}

func TestAgyMetaCacheRevalidatesDirectoryChangeTime(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the directory probe is only used on Linux and macOS")
	}
	l := &Local{}
	dir := t.TempDir()
	_, now := settledExport(t, dir)
	brain := filepath.Join(dir, "brain")
	stamp := now.Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(brain, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, metaTestID)
	read := func() *metaEntry {
		t.Helper()
		meta, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath)
		if !ok || meta.OutputTokens() != 10 {
			t.Fatalf("metadata = (%d, %t), want (10, true)", meta.OutputTokens(), ok)
		}
		entry := l.cachedMeta(key)
		if entry == nil || entry.dirs[0] == nil {
			t.Fatal("lookup did not capture the directory chain")
		}
		return entry
	}
	before := read()
	sibling := filepath.Join(brain, "sibling")
	original := before.dirs[1]
	waitUntil(t, "the brain directory change time to advance", func() bool {
		writeTestFile(t, sibling, "")
		if err := os.Remove(sibling); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(brain, original.ModTime(), original.ModTime()); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(brain)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(original, info) || info.Mode() != original.Mode() || !info.ModTime().Equal(original.ModTime()) {
			t.Fatal("brain identity, mode or modification time changed")
		}
		return !diskindex.FileChangeTime(info).Equal(diskindex.FileChangeTime(original))
	})
	files := probeMetaFiles(dir, metaTestID, agytranscript.TranscriptPath, false)
	if !before.reusable(files.path, files.file, now) {
		t.Fatal("the export's file stamp changed")
	}
	after := read()
	if after == before || !diskindex.FileChangeTime(after.dirs[1]).Equal(diskindex.FileChangeTime(files.dirs[1])) {
		t.Fatal("the cache entry was not replaced with the new directory stamp")
	}
	if read() != after {
		t.Fatal("an unchanged directory missed the refreshed cache entry")
	}
}

func TestAgyMetaProbeReportsMissingConversation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the directory probe is only used on Linux and macOS")
	}
	for _, level := range []string{"brain", filepath.Join("brain", metaTestID)} {
		t.Run(filepath.Base(level), func(t *testing.T) {
			l := &Local{}
			dir := t.TempDir()
			_, now := settledExport(t, dir)
			key := filepath.Join(dir, metaTestID)
			if _, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath); !ok || l.cachedMeta(key) == nil {
				t.Fatal("could not warm the cache")
			}
			path := filepath.Join(dir, level)
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if files := probeMetaFiles(dir, metaTestID, agytranscript.TranscriptPath, false); !files.conversationMissing {
				t.Fatal("the probe did not report the missing conversation")
			}
			if _, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath); ok || l.cachedMeta(key) != nil {
				t.Fatal("a missing conversation is still readable or cached")
			}
			writeTestFile(t, path, "")
			if files := probeMetaFiles(dir, metaTestID, agytranscript.TranscriptPath, false); files.conversationMissing || files.file != nil {
				t.Fatal("the probe did not defer a non-directory to the rooted lookup")
			}
		})
	}
}

func TestAgyMetaCacheRevalidatesExportsAndDropsMissingConversation(t *testing.T) {
	l := &Local{}
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	compact := writeExport(t, dir, metaTestID, metaFirst)
	full := filepath.Join(dir, "brain", metaTestID, agytranscript.FullTranscriptPath)
	key := filepath.Join(dir, metaTestID)
	stamp := func(file string, age time.Duration) {
		t.Helper()
		at := now.Add(-age)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	check := func(output int, selected string) *metaEntry {
		t.Helper()
		meta, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath)
		cached := l.cachedMeta(key)
		if !ok || meta.OutputTokens() != output || cached == nil || cached.path != selected {
			t.Fatalf("metadata: output %d, readable %t, cache %+v; want %d from %q", meta.OutputTokens(), ok, cached, output, selected)
		}
		return cached
	}
	stamp(compact, 10*time.Minute)
	first := check(10, agytranscript.TranscriptPath)
	if got := check(10, agytranscript.TranscriptPath); (runtime.GOOS == "linux" || runtime.GOOS == "darwin") &&
		(first.dirs[0] == nil || got != first) {
		t.Fatal("an unchanged export missed the validated metadata cache")
	}

	appendTestFile(t, compact, metaSecond)
	stamp(compact, 10*time.Minute) // Size alone invalidates an append.
	check(30, agytranscript.TranscriptPath)
	writeTestFile(t, compact, metaFirst+metaRewrite)
	stamp(compact, 9*time.Minute) // This rewrite has the same size.
	check(40, agytranscript.TranscriptPath)

	if err := os.Rename(compact, full); err != nil {
		t.Fatal(err)
	}
	check(40, agytranscript.FullTranscriptPath)
	check(40, agytranscript.FullTranscriptPath)
	writeTestFile(t, compact, metaFirst)
	stamp(compact, 8*time.Minute)
	check(10, agytranscript.TranscriptPath)
	if err := os.RemoveAll(filepath.Join(dir, "brain", metaTestID)); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath); ok || l.cachedMeta(key) != nil {
		t.Fatal("a removed conversation is still readable or cached")
	}
}

func TestAgyMetaCacheSeparatesCompactAndFullTranscripts(t *testing.T) {
	l := &Local{}
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	compact := writeExport(t, dir, metaTestID, metaFirst)
	full := filepath.Join(dir, "brain", metaTestID, agytranscript.FullTranscriptPath)
	writeTestFile(t, full, metaFirst+metaSecond)
	for _, f := range []string{compact, full} {
		at := now.Add(-10 * time.Minute)
		if err := os.Chtimes(f, at, at); err != nil {
			t.Fatal(err)
		}
	}
	compactKey := filepath.Join(dir, metaTestID)
	fullKey := filepath.Join(dir, metaTestID, agytranscript.FullTranscriptPath)

	metaCompact, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath)
	if !ok || metaCompact.OutputTokens() != 10 {
		t.Fatalf("compact read = (%d, %t), want (10, true)", metaCompact.OutputTokens(), ok)
	}
	pCompact := l.cachedMeta(compactKey)
	if pCompact == nil || pCompact.path != agytranscript.TranscriptPath {
		t.Fatalf("compact cache entry = %+v", pCompact)
	}

	metaFull, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.FullTranscriptPath)
	if !ok || metaFull.OutputTokens() != 30 {
		t.Fatalf("full read = (%d, %t), want (30, true)", metaFull.OutputTokens(), ok)
	}
	pFull := l.cachedMeta(fullKey)
	if pFull == nil || pFull.path != agytranscript.FullTranscriptPath {
		t.Fatalf("full cache entry = %+v", pFull)
	}
	if got := l.cachedMeta(compactKey); got != pCompact {
		t.Fatalf("full transcript read evicted or overwrote compact cache entry: got %p, want %p", got, pCompact)
	}

	// Alternating reads must hit both cache entries without re-parsing or replacing pointers.
	if meta, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath); !ok || meta.OutputTokens() != 10 {
		t.Fatalf("second compact read = (%d, %t), want (10, true)", meta.OutputTokens(), ok)
	}
	if got := l.cachedMeta(compactKey); got != pCompact {
		t.Fatalf("second compact read missed cache: got %p, want %p", got, pCompact)
	}
	if meta, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.FullTranscriptPath); !ok || meta.OutputTokens() != 30 {
		t.Fatalf("second full read = (%d, %t), want (30, true)", meta.OutputTokens(), ok)
	}
	if got := l.cachedMeta(fullKey); got != pFull {
		t.Fatalf("second full read missed cache: got %p, want %p", got, pFull)
	}

	// Removing transcript_full.jsonl falls back to transcript.jsonl cleanly under fullKey without disturbing compactKey.
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	if meta, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.FullTranscriptPath); !ok || meta.OutputTokens() != 10 {
		t.Fatalf("fallback full read = (%d, %t), want (10, true)", meta.OutputTokens(), ok)
	}
	pFallback := l.cachedMeta(fullKey)
	if pFallback == nil || pFallback.path != agytranscript.TranscriptPath {
		t.Fatalf("fallback cache entry = %+v", pFallback)
	}
	if meta, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.FullTranscriptPath); !ok || meta.OutputTokens() != 10 || l.cachedMeta(fullKey) != pFallback {
		t.Fatal("repeated fallback full read missed cache")
	}

	// Removing the conversation directory evicts both entries on lookup.
	if err := os.RemoveAll(filepath.Join(dir, "brain", metaTestID)); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath); ok || l.cachedMeta(compactKey) != nil {
		t.Fatal("removed conversation still cached under compact key")
	}
	if _, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.FullTranscriptPath); ok || l.cachedMeta(fullKey) != nil {
		t.Fatal("removed conversation still cached under full key")
	}
}

func TestAgyMetaCacheRejectsEscapingLogsLink(t *testing.T) {
	l := &Local{}
	dir := t.TempDir()
	file := writeExport(t, dir, metaTestID, metaFirst)
	now := time.Now()
	old := now.Add(-time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath); !ok {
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
	if _, ok := l.ReadMeta(dir, metaTestID, now, agytranscript.TranscriptPath); ok {
		t.Fatal("cached metadata was available through an escaping directory link")
	}
}

// A conversation ID that is a path reaches nothing outside the brain directory.
func TestRapidMetaProbeRejectsUnsafeConversation(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, ".system_generated", "logs")
	for _, d := range []string{filepath.Join(dir, "brain"), logs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(logs, "transcript.jsonl"), "{}\n") // where brain/.. would resolve to
	rapid.Check(t, func(rt *rapid.T) {
		conv := rapid.SampledFrom([]string{"", ".", "..", "../", "../logs", "a/b", `a\b`, "a/../b"}).Draw(rt, "conv")
		if got := probeMetaFiles(dir, conv, agytranscript.TranscriptPath, false); got.file != nil || got.conversationMissing {
			rt.Fatalf("unsafe conversation %q was probed: %+v", conv, got)
		}
	})
}
